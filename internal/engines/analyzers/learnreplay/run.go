package learnreplay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	clocktesting "k8s.io/utils/clock/testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/throughput"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// Mismatch is one place a replay diverged from its recording.
type Mismatch struct {
	// Seq and Kind are the recorded event the divergence is at (Seq 0 for a
	// recording-wide one, such as a count of events).
	Seq  uint64
	Kind string
	// What says what diverged: "store" for the check before an Analyze,
	// "line" for an event the replay recorded differently, "evict" for a
	// store eviction that removed another count, "router" for a router asked
	// when the run did not ask it, or the reverse, "settle-no-cycles" for
	// settle events the replay cannot retain by (settleNoCycles, reported
	// only).
	What string
	// Detail is a readable account: the differing fields, or the two lines
	// around their first difference.
	Detail string
	// Fatal is whether the mismatch fails the replay in its mode. An evict
	// count is a check only a Fidelity replay is held to (2.4): elsewhere
	// LearnedAt follows the replay's own writes, and it is reported only.
	Fatal bool
}

// String is the mismatch on one line: where, what, and the detail.
func (m Mismatch) String() string {
	return fmt.Sprintf("seq %d %s: %s: %s", m.Seq, m.Kind, m.What, m.Detail)
}

// Report is what a replay did.
type Report struct {
	// Events is how many recorded events were read, the start included, and
	// Applied how many the replay called (check events are not applied).
	Events, Applied int
	// Analyzes counts the Analyze calls replayed, per kind.
	Analyzes map[string]int
	// Ignored counts, per kind, the events of owners this replay does not
	// drive (the engine-level layer ev-shindin/llm-scaling-manager#345 adds to the same recording, say):
	// skipped, and left out of the line comparison.
	Ignored map[string]int
	// TrimmedChecks is how many check events at the recording's end were
	// left out: a cap or a crash cut off the Analyze they belonged to.
	TrimmedChecks int
	// TornTail is a last line cut off mid-write, dropped (learnrec.Read).
	TornTail string
	// StoreChecks is how many store checks ran (one per recorded variant
	// record, before each Analyze that reads the store).
	StoreChecks int
	// Recording is the replay's own recording.
	Recording []byte
	// Mismatches is every divergence found, in sequence order.
	Mismatches []Mismatch
	// Paths is how often each learner path ran in the replay, by
	// saturation.PathNames, the settle tracker's verdicts, slo.PathNames
	// when the run built the slo analyzer, throughput.PathNames when it
	// built the throughput analyzer, and the engine's paths
	// (analyzer-learner.md, 2.5).
	Paths map[string]int64
}

// Failed is the mismatches that fail the replay in its mode.
func (r *Report) Failed() []Mismatch {
	var out []Mismatch
	for _, m := range r.Mismatches {
		if m.Fatal {
			out = append(out, m)
		}
	}
	return out
}

// replayer holds one replay's analyzers and their shared clock.
type replayer struct {
	opts   Options
	clock  *clocktesting.FakePassiveClock
	store  *capacity.Store
	sat    *saturation.SaturationAnalyzer
	slo    *slo.Analyzer
	router *recordedRouter
	tp     *throughput.ThroughputAnalyzer
	rep    *Report
	// engine replays the engine events, nil when the replay has none; and
	// results is each analyzer's last replayed result per model, for it.
	engine  EngineReplayer
	results map[string]*domain.AnalyzerResult
	// policies is each model's last saturation Analyze's policy, for it.
	policies map[string]*config.ScalingPolicy
	// rec is the replay's own recorder.
	rec *learnrec.Recorder
	// settle is the replay's settle tracker (settle.go).
	settle *settleReplay
	// analyzed is the saturation Analyze event read last, decoded once for
	// every reader of it (analyzedOf).
	analyzed analyzedEvent
}

// seriesPast reads ev, an event past the one the replay stopped after, for
// the series beside the replay (opts.series): a saturation Analyze is decoded
// and read, anything else skipped. It is false once an input does not
// decode: the series' read ends there, with the error SeriesFrom's own pass
// would meet.
func (r *replayer) seriesPast(ev learnrec.RawEvent) bool {
	if r.opts.series == nil {
		return true
	}
	if ev.Kind == capacity.KindFileScaleTarget {
		var d capacity.FileScaleTargetEvent
		if err := decodeData(ev, &d); err != nil {
			r.opts.series.fail(fmt.Errorf("learnreplay: seq %d %s: %w", ev.Seq, ev.Kind, err))
			return false
		}
		r.opts.series.file(d)
		return true
	}
	if ev.Kind != saturation.KindAnalyze {
		return true
	}
	_, in, err := r.analyzedOf(ev)
	if err != nil {
		r.opts.series.fail(fmt.Errorf("learnreplay: seq %d %s: %w", ev.Seq, ev.Kind, err))
		return false
	}
	r.opts.series.observe(in, ev.Now)
	return true
}

// analyzedEvent is one saturation Analyze event decoded: its data, its
// input, and the error decoding them met.
type analyzedEvent struct {
	seq  uint64
	read bool
	d    saturation.AnalyzeEvent
	in   domain.AnalyzerInput
	err  error
}

// analyzedOf is the saturation Analyze event ev decoded, once however many
// read it: the replay applying it, a state read at it (opts.stop) and the
// series beside the replay (opts.series). The analyzers take the input by
// value and do not write into it; a reader that changes a field changes its
// own copy.
func (r *replayer) analyzedOf(ev learnrec.RawEvent) (saturation.AnalyzeEvent, domain.AnalyzerInput, error) {
	if a := &r.analyzed; a.read && a.seq == ev.Seq {
		return a.d, a.in, a.err
	}
	a := analyzedEvent{seq: ev.Seq, read: true}
	if a.err = decodeData(ev, &a.d); a.err == nil {
		a.in, a.err = decodeInput(a.d.Input)
	}
	r.analyzed = a
	return a.d, a.in, a.err
}

// owners is the kinds' owners a replay drives, by the prefix of their kind.
var owners = []string{"saturation.", "slo.", "throughput.", "store.", "settle."}

// driven reports whether a replay applies, or checks, events of kind.
func (r *replayer) driven(kind string) bool {
	if kind == learnrec.KindStart || r.engine != nil && r.engine.Owns(kind) {
		return true
	}
	for _, o := range owners {
		if strings.HasPrefix(kind, o) {
			return true
		}
	}
	return false
}

// Replay replays recording. An error is a recording that cannot be replayed
// at all (no start, an unknown event of an owner it drives, an event for an
// analyzer the run did not have, a cancelled ctx); a divergence is a
// Mismatch in the report. In Fidelity mode the replay's own recording is
// compared with the original event by event.
//
// In Generate mode recording is a capture instead (generate.go), and the
// report's Recording is the run generated from it.
func Replay(ctx context.Context, recording []byte, opts Options) (*Report, error) {
	if opts.Mode == Generate {
		return generate(ctx, recording, opts)
	}
	src := BytesSource(recording)
	// A recording that does not read fails before any event is applied.
	if err := check(src); err != nil {
		return nil, err
	}
	return replayFrom(ctx, src, opts)
}

// replayFrom is Replay of a recording that reads (check), streamed from src:
// only the events a Fidelity replay compares are held. With opts.stop the
// replay ends at the event it stops after, and the report counts only the
// events read until then.
func replayFrom(ctx context.Context, src Source, opts Options) (*Report, error) {
	rc, err := src()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	s := learnrec.NewScanner(rc)
	if !s.Scan() || s.Event().Kind != learnrec.KindStart {
		if err := s.Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("learnreplay: the recording has no start line; a replay cannot build its analyzers without one")
	}
	f, err := startFeed(s.Event(), opts)
	if err != nil {
		return nil, err
	}
	for !f.stopped && s.Scan() {
		if err := f.push(ctx, s.Event()); err != nil {
			return nil, err
		}
	}
	r := f.r
	if !f.stopped {
		if err := s.Err(); err != nil {
			return nil, err
		}
		r.rep.TrimmedChecks = len(f.pending)
		if f.fidelity {
			f.kept = f.kept[:len(f.kept)-len(f.pending)]
		}
	}
	r.rep.TornTail = s.TornTail()
	if f.stopped && opts.series != nil {
		for s.Scan() && r.seriesPast(s.Event()) {
		}
		if err := s.Err(); err != nil {
			opts.series.fail(err)
		}
	}
	if err := f.rec.Err(); err != nil {
		return nil, fmt.Errorf("learnreplay: the replay's own recording failed: %w", err)
	}
	if !opts.discardRecording {
		r.rep.Recording = f.buf.Bytes()
	}
	r.rep.Paths = r.sat.PathCounts()
	maps.Copy(r.rep.Paths, r.settle.pathCounts())
	if r.slo != nil {
		maps.Copy(r.rep.Paths, r.slo.PathCounts())
	}
	if r.tp != nil {
		maps.Copy(r.rep.Paths, r.tp.PathCounts())
	}
	if r.engine != nil {
		maps.Copy(r.rep.Paths, r.engine.PathCounts())
	}
	if f.fidelity {
		r.rep.Mismatches = append(r.rep.Mismatches, compareEvents(f.kept, r.rep.Recording)...)
	}
	return r.rep, nil
}

// feed is a replay under way, given its events one at a time (push): the
// analyzers the start line built, and what the replay holds between events.
type feed struct {
	opts Options
	r    *replayer
	rec  *learnrec.Recorder
	buf  *bytes.Buffer
	// kept is the driven events, for a Fidelity replay's comparison.
	fidelity bool
	kept     []learnrec.RawEvent
	// Check events are written inside the Analyze they belong to, before it.
	// At the end of a recording, with no Analyze after them, a cap or a crash
	// cut that Analyze off; the replay cannot make them, so they go: pending
	// holds them until an event that is no check follows.
	pending []learnrec.RawEvent
	// stopped is set once opts.stop ended the replay.
	stopped bool
}

// startFeed builds the replay the start line first describes.
func startFeed(first learnrec.RawEvent, opts Options) (*feed, error) {
	var start learnrec.Start
	if opts.start != nil {
		start = *opts.start
	} else if err := decodeData(first, &start); err != nil {
		return nil, fmt.Errorf("learnreplay: start: %w", err)
	}
	// A replay read for its state writes no recording of its own: with no
	// recorder, the analyzers do not encode each input, records and result
	// only to discard them (a fifth of a production day's replay). Nothing
	// the replay reads depends on its recorder.
	f := &feed{opts: opts, buf: &bytes.Buffer{}, fidelity: opts.Mode == Fidelity}
	if !opts.discardRecording {
		f.rec = learnrec.New(f.buf, 0)
	}
	r, err := build(start, first.Now, opts, f.rec)
	if err != nil {
		return nil, err
	}
	f.r = r
	f.rec.Record(learnrec.KindStart, first.Now, start)
	r.rep.Events = 1
	if f.fidelity {
		f.kept = append(f.kept, first)
	}
	return f, nil
}

// push gives the replay the recording's next event. Once opts.stop ends
// the replay (stopped), the series read what is left (seriesPast).
func (f *feed) push(ctx context.Context, ev learnrec.RawEvent) error {
	r, opts := f.r, f.opts
	r.rep.Events++
	if !r.driven(ev.Kind) {
		r.rep.Ignored[ev.Kind]++
		return nil
	}
	if f.fidelity {
		f.kept = append(f.kept, ev)
	}
	f.pending = append(f.pending, ev)
	if checkKinds[ev.Kind] {
		return nil
	}
	for i, p := range f.pending {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("learnreplay: %w", err)
		}
		if opts.series != nil && p.Kind == saturation.KindAnalyze {
			// The series read the input as recorded, before the replay
			// applies it; an input that does not decode is the apply's error.
			if _, in, err := r.analyzedOf(p); err == nil {
				opts.series.observe(in, p.Now)
			}
		}
		if err := r.apply(ctx, p); err != nil {
			return fmt.Errorf("learnreplay: seq %d %s: %w", p.Seq, p.Kind, err)
		}
		f.stopped = opts.stop != nil && opts.stop(r, p)
		if f.stopped {
			// The series read what the replay leaves (seriesPast).
			for _, q := range f.pending[i+1:] {
				if !r.seriesPast(q) {
					break
				}
			}
			break
		}
	}
	f.pending = f.pending[:0]
	return nil
}
