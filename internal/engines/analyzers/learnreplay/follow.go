package learnreplay

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A Follower is StatesRead kept going: a replay read for its states that
// stays open between reads of a recording that grows (a live window whose
// end moves on, a recording still being written). Each Feed applies only
// the events past the ones applied before, on the same analyzers, so the
// state it gives at the recording's last cycle is the one a replay of the
// whole recording from its first line gives (StatesRead at cycle 0, its
// series with ReadOptions.Series): the same events, applied in the same
// order to analyzers built the same way. The follower holds that the
// recording only grew: the lines it applied must come back first, byte for
// byte (their SHA-256), but for the start line's Caveats, which say what
// the capture could not see over its whole window and which no analyzer
// reads; a recording that changed under them is ErrNotExtended, and its
// caller replays it from its first line.

// ErrNotExtended is a recording fed to a Follower that does not begin with
// the lines it applied: rewritten, cut, or another recording. The follower
// is spent; a new one reads the recording from its first line.
var ErrNotExtended = errors.New("learnreplay: the recording does not extend the one followed")

// Follower follows one model of a growing recording (NewFollower).
type Follower struct {
	q    StateQuery
	opts Options
	want *SeriesWant
	// ns and model are the model q named in the first feed; a later feed
	// that names another is not an extension.
	ns, model string
	feed      *feed
	reader    *statesReader
	set       *SeriesSet
	// lines is how many of the recording's lines were read, the start line
	// included, and sum their SHA-256.
	lines int
	sum   hash.Hash
	// cycles is the model's cycles read, and state the state at the last.
	cycles int
	state  *State
	// spent is set once a feed failed: the analyzers may hold part of it.
	spent bool
	// target is the cycle whose state the reader keeps (early).
	target int
	// also picks the earlier cycles the first feed that reads a cycle of
	// the model reads the state at (Also); at is those cycles while that
	// feed runs, and early the states read there.
	also  func(cycle int) []int
	at    map[int]bool
	early map[int]*State
}

// Also has the first feed that reads a cycle of the model read, beside the
// state at its last cycle, the state at each earlier cycle also picks given
// that cycle, as StatesRead's also does (Early). A later feed reads none:
// the follower's analyzers have passed them. Call it before that feed.
func (f *Follower) Also(also func(cycle int) []int) { f.also = also }

// Early is the states Also picked, read in the first feed that read a cycle
// of the model, by cycle; nil without Also or before that feed.
func (f *Follower) Early() map[int]*State { return f.early }

// NewFollower is a follower of the model q names (q.Cycle is not read: a
// follower answers at the recording's last cycle), with opts as StatesRead
// takes them, collecting the series want names (nil for none).
func NewFollower(opts Options, q StateQuery, want *SeriesWant) *Follower {
	return &Follower{q: StateQuery{Namespace: q.Namespace, ModelID: q.ModelID}, opts: opts, want: want, sum: sha256.New()}
}

// Feed reads the recording src opens, which must begin with every line the
// follower read before (else ErrNotExtended), and applies the lines past
// them. models, when set, is the model q names counted in a pass the
// caller made over the same recording (ModelCounter), nil to count it in a
// pass of Feed's own. A recording whose model has no more cycles than
// before is read and keeps the state; its series still take any line
// past them. Any error leaves the follower spent.
func (f *Follower) Feed(ctx context.Context, src Source, models *ModelCounter) (err error) {
	if f.spent {
		return errors.New("learnreplay: the follower failed before; start a new one")
	}
	defer func() {
		if err != nil {
			f.spent = true
		}
	}()
	if models == nil {
		models = NewModelCounter(f.q)
		if err := scan(src, models.observe); err != nil {
			return err
		}
	}
	ns, model, total, err := models.Model()
	if err != nil {
		return err
	}
	if f.feed != nil && (ns != f.ns || model != f.model) {
		return fmt.Errorf("%w: it answers for %s/%s, not %s/%s", ErrNotExtended, ns, model, f.ns, f.model)
	}
	if total < f.cycles {
		return fmt.Errorf("%w: %d cycles of %s/%s, fewer than the %d read", ErrNotExtended, total, ns, model, f.cycles)
	}
	f.target = total
	if f.also != nil && f.cycles == 0 && total > 0 {
		// No cycle of the model was applied before: every one also picks
		// is still ahead.
		f.at = map[int]bool{}
		for _, c := range f.also(total) {
			if c >= 1 && c < total {
				f.at[c] = true
			}
		}
	}
	rc, err := src()
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	s := learnrec.NewScanner(rc)
	if f.feed == nil {
		if !s.Scan() || s.Event().Kind != learnrec.KindStart {
			if err := s.Err(); err != nil {
				return err
			}
			return errors.New("learnreplay: the recording has no start line; a replay cannot build its analyzers without one")
		}
		if err := f.begin(s.Event(), ns, model); err != nil {
			return err
		}
	} else {
		// The lines read before come back first, unchanged.
		again := sha256.New()
		for i := 0; i < f.lines; i++ {
			if !s.Scan() {
				if err := s.Err(); err != nil {
					return err
				}
				return fmt.Errorf("%w: it has %d lines, fewer than the %d read", ErrNotExtended, i, f.lines)
			}
			writeLine(again, s.Event())
		}
		if !slices.Equal(again.Sum(nil), f.sum.Sum(nil)) {
			return fmt.Errorf("%w: its first %d lines changed", ErrNotExtended, f.lines)
		}
	}
	for s.Scan() {
		ev := s.Event()
		if err := f.feed.push(ctx, ev); err != nil {
			return err
		}
		f.lines++
		writeLine(f.sum, ev)
		if f.feed.stopped {
			// Only a state read that failed stops a follower's replay.
			break
		}
	}
	if err := s.Err(); err != nil {
		return err
	}
	if err := f.reader.err(); err != nil {
		return fmt.Errorf("learnreplay: %w", err)
	}
	if total > f.cycles {
		st, ok := f.reader.snapshot(total, total)
		if !ok {
			return fmt.Errorf("learnreplay: the replay read %d cycles of %s/%s, not the %d counted", f.cycles, ns, model, total)
		}
		f.state, f.cycles = st, total
	}
	if f.at != nil {
		f.early = make(map[int]*State, len(f.at))
		for c := range f.at {
			if st, ok := f.reader.snapshot(c, total); ok {
				f.early[c] = st
			}
		}
		f.at, f.also = nil, nil
	}
	return nil
}

// begin builds the replay from the recording's start line.
func (f *Follower) begin(first learnrec.RawEvent, ns, model string) error {
	opts := f.opts
	stateOptions(&opts, nil)
	if f.want != nil {
		f.set = newSeriesSet(ns, model, *f.want)
		opts.series = f.set
	}
	f.reader = newStatesReader(&opts, ns, model, 0, func(n int) bool { return n == f.target || f.at[n] })
	fd, err := startFeed(first, opts)
	if err != nil {
		return err
	}
	f.feed, f.ns, f.model = fd, ns, model
	f.lines = 1
	writeLine(f.sum, first)
	return nil
}

// writeLine adds an event's line to a sum of lines: the line as written, and
// a start line without its Caveats (followedStart).
func writeLine(h hash.Hash, ev learnrec.RawEvent) {
	if ev.Kind == learnrec.KindStart {
		h.Write(followedStart(ev))
	} else {
		h.Write([]byte(ev.Line))
	}
	h.Write([]byte{'\n'})
}

// followedStart is what a follower holds of a start line: the line with its
// Caveats left out. A capture names its whole window in them ("at 60 of 60
// steps"), so the start of a window that grew reads another caveat while
// every analyzer reads the same start. A line that does not decode is held
// as written.
func followedStart(ev learnrec.RawEvent) []byte {
	var start learnrec.Start
	if err := decodeData(ev, &start); err != nil {
		return []byte(ev.Line)
	}
	start.Caveats = nil
	b, err := json.Marshal(struct {
		Seq   uint64
		Now   time.Time
		Kind  string
		Start learnrec.Start
	}{ev.Seq, ev.Now, ev.Kind, start})
	if err != nil {
		return []byte(ev.Line)
	}
	return b
}

// State is the state at the last cycle fed, and the series collected over
// every line fed (nil without a want): what StatesRead reads of the
// recording fed last, at its last cycle. Neither changes with later feeds.
// It is nil before a feed that read a cycle of the model.
func (f *Follower) State() (*State, *SeriesSet) {
	if f.state == nil {
		return nil, nil
	}
	return f.state, f.set.snapshot()
}

// Cycles is how many cycles of the model the follower has read.
func (f *Follower) Cycles() int { return f.cycles }

// Lines is how many lines of the recording the follower has read.
func (f *Follower) Lines() int { return f.lines }

// snapshot is the set as it stands, which later cycles do not change: the
// series are appended to, never rewritten, so each is cut at its length.
func (s *SeriesSet) snapshot() *SeriesSet {
	if s == nil {
		return nil
	}
	out := *s
	out.pairs = make(map[SeriesVariants]*pairSeries, len(s.pairs))
	for k, p := range s.pairs {
		out.pairs[k] = &pairSeries{samples: p.samples[:len(p.samples):len(p.samples)],
			latency: p.latency[:len(p.latency):len(p.latency)], mixture: p.mixture[:len(p.mixture):len(p.mixture)]}
	}
	out.decodes = make(map[string][]whatif.DecodeCycle, len(s.decodes))
	for k, d := range s.decodes {
		out.decodes[k] = d[:len(d):len(d)]
	}
	out.drafts = maps.Clone(s.drafts)
	return &out
}

// Span is the set's cycles from the first read at or after from (zero for
// the first), up to its n-th cycle (0 for its last): what the set of a
// recording of those cycles holds, but that each cycle was read by
// analyzers that saw the cycles before it. Every series of the set holds
// one entry per cycle of the model, so one cut serves them all. The set is
// not changed.
func (s *SeriesSet) Span(from time.Time, n int) *SeriesSet {
	if s == nil {
		return nil
	}
	out := s.snapshot()
	total := 0
	var at func(i int) time.Time
	for _, p := range out.pairs {
		total, at = len(p.samples), func(i int) time.Time { return p.samples[i].At }
		break
	}
	if at == nil {
		for _, d := range out.decodes {
			total, at = len(d), func(i int) time.Time { return d[i].At }
			break
		}
	}
	if at == nil {
		return out
	}
	hi := total
	if n > 0 && n < total {
		hi = n
	}
	lo := 0
	if !from.IsZero() {
		lo = sort.Search(hi, func(i int) bool { return !at(i).Before(from) })
	}
	cut := func(n int) (int, int) { return min(lo, n), min(hi, n) }
	for k, p := range out.pairs {
		q := &pairSeries{}
		a, b := cut(len(p.samples))
		q.samples = p.samples[a:b:b]
		if a, b := cut(len(p.latency)); b > a {
			q.latency = p.latency[a:b:b]
		}
		if a, b := cut(len(p.mixture)); b > a {
			q.mixture = p.mixture[a:b:b]
		}
		out.pairs[k] = q
	}
	for k, d := range out.decodes {
		a, b := cut(len(d))
		out.decodes[k] = d[a:b:b]
	}
	return out
}
