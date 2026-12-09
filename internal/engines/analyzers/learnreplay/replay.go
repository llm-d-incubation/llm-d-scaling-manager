// Package learnreplay replays a learner recording (internal/signals/learnrec)
// through a fresh set of analyzers and a capacity store of their own: the
// test half of docs/proposals/analyzer-learner.md, 2.4 and 2.5.
//
// A replay builds the analyzers from the recording's start line and applies
// every event in sequence order, all analyzers together: the slo analyzer
// reads the store the saturation analyzer's Update just wrote. Router latency
// is served from the recording, never queried. The rows are recorded raw, so
// the P/D decode rewrite runs again inside the replayed Analyze.
//
// The replay records itself with a recorder of its own. At the recording's
// own commit (Fidelity) that recording must equal the original byte for
// byte: every result, every store record read before an Analyze, every check
// event. Nothing in the controller imports it: the tests, cmd/learnergolden,
// cmd/capacity-planner (Generate, generate.go; StateAt, state.go, for the answer
// commands) and internal/whatifsource, which writes the capture Generate
// reads (CaptureWindow, CaptureCycle), do.
package learnreplay

import (
	"context"
	"errors"
	"fmt"
	"time"

	clocktesting "k8s.io/utils/clock/testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/throughput"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// Mode is how strictly a replay holds its store to the recording.
type Mode int

const (
	// Fidelity is a replay at the recording's own commit: before each
	// Analyze the replay's store must hold exactly the records the run's
	// did, and the replay's own recording must equal the original byte for
	// byte.
	Fidelity Mode = iota
	// Normal is every other replay (all switches off, each alone, all on):
	// the store is held only to the fields the engine supplied, by the
	// store's own rules, where the two records share a writer
	// (capacity.EngineSuppliedDiff). Outputs may move; they are the goldens'
	// business, not the replay's.
	Normal
	// Generate makes a recording from a capture (generate.go): the cycle
	// inputs capacity-planner capture built from Prometheus, played through the
	// analyzers in the engine's order. There is no recording to hold it to,
	// so it reports no mismatch; Report.Recording is the generated run.
	Generate
)

// The packages a replay sets switches in (Options.Switches).
const (
	PackageSaturation = "saturation"
	PackageSLO        = "slo"
	PackageThroughput = "throughput"
	PackageCapacity   = "capacity"
	PackageSettle     = "settle"
)

// Options configure a replay.
type Options struct {
	Mode Mode
	// Switches is, per package, the replay switches to set
	// (SetSwitchesForReplay). Nil leaves every switch at its constructor
	// default.
	Switches map[string]map[string]bool
	// Engine replays the recording's engine events; nil takes the one
	// RegisterEngine set, and with none the engine events are skipped
	// (Report.Ignored).
	Engine EngineReplayer
	// stop, when set, is asked after each applied event; true ends the
	// replay there (StateAt).
	stop func(r *replayer, ev learnrec.RawEvent) bool
	// discardRecording, when set, writes the replay's own recording nowhere
	// (Report.Recording is nil): a replay read for its state (StateAt) would
	// otherwise hold a second copy of the recording it reads.
	discardRecording bool
	// sloOptional, when set, sets no slo switch on a recording that ran no
	// slo analyzer, where otherwise that is an error: the planner's replay
	// (StateAt) reads its slo switches for its own windows too
	// (PlannerSwitches), on any recording.
	sloOptional bool
	// series, when set, is given every saturation Analyze input of the
	// recording, as decoded once for the replay (replayer.analyzedOf): those
	// the replay applies, before it applies each, and, past the event the
	// replay stops after, every one to the end (StatesRead).
	series *SeriesSet
	// start, when set, is the recording's start line as the caller decoded
	// it (ReadOptions.Start): the replay builds from it, and does not decode
	// the line's data again.
	start *learnrec.Start
}

// build makes the analyzers and the store a recording's start describes.
func build(start learnrec.Start, now time.Time, opts Options, rec *learnrec.Recorder) (*replayer, error) {
	if err := start.CheckSchema(); err != nil {
		return nil, err
	}
	if start.StoreRecords != 0 {
		return nil, fmt.Errorf("learnreplay: the recording started with %d capacity records; a recording starts at a controller start, with an empty store", start.StoreRecords)
	}
	r := &replayer{
		opts:   opts,
		clock:  clocktesting.NewFakePassiveClock(now),
		store:  capacity.NewStore().WithRecorder(rec),
		rep:    &Report{Analyzes: map[string]int{}, Ignored: map[string]int{}},
		rec:    rec,
		settle: newSettleReplay(),
	}
	if r.engine = opts.Engine; r.engine == nil {
		r.engine = registeredEngine()
	}
	h := capacity.Horizons{EpisodeGap: start.Saturation.EpisodeGap, VariantTimeout: start.Saturation.VariantTimeout,
		BucketRetention: start.Saturation.BucketRetention}
	sat, replaced := saturation.NewSaturationAnalyzer(r.store).WithClock(r.clock).WithHorizons(h)
	if len(replaced) > 0 {
		return nil, fmt.Errorf("learnreplay: the recorded horizons are unusable: %v", replaced)
	}
	// BorrowTickGap is max(BorrowedK2TickGap, 3 x interval): a third of it
	// sets it back exactly.
	// k2 reads the replay's settle tracker, as it read the engine's
	// (settle.go).
	r.sat = sat.WithOptimizationInterval(start.Saturation.BorrowTickGap / 3).WithRecorder(rec).
		WithSettleView(r.settle.tracker)
	if got := r.sat.BorrowTickGap(); got != start.Saturation.BorrowTickGap {
		return nil, fmt.Errorf("learnreplay: borrow tick gap %v, the recording has %v", got, start.Saturation.BorrowTickGap)
	}
	if s := start.SLO; s != nil {
		var src slo.RouterLatencySource
		if s.Judging {
			r.router = &recordedRouter{}
			src = r.router
		}
		// The slo line reads the replay's settle tracker too, as it read
		// the engine's.
		r.slo = slo.New(src, r.store).WithClock(r.clock).WithStateTimeout(s.StateTimeout).
			WithSlopeHoldFor(s.SlopeHoldFor).WithRecorder(rec).WithSettleView(r.settle.tracker).
			WithOptimizationInterval(start.Saturation.BorrowTickGap/3).
			// P1's prefill estimates from the replay's saturation analyzer,
			// on the replay's clock, as the engine hands it its own.
			WithPrefillEstimates(r.sat).
			// The decode eps the saturation analyzer pools (C38).
			WithStepShares(r.sat).
			// The v2 learners refit at the controller's cadence, in the
			// foreground: a background refit would land on whichever cycle
			// it finished by, and a foreground one is not timed against
			// slo.ModelFitBudget, so a replay's refits fall on the
			// recording's clock alone.
			WithModelRefits(slo.ModelRefitEvery, false)
	}
	if start.Throughput {
		r.tp = throughput.NewThroughputAnalyzer().WithClock(r.clock).WithRecorder(rec)
		// Built as the run built it: the replay's own settle tracker and
		// store exactly where the run handed it the engine's. A recording
		// from before the analyzer had builders carries none, and it is
		// built with none, as it ran.
		if c := start.ThroughputConfig; c != nil {
			r.tp = r.tp.WithSlopeHoldFor(c.SlopeHoldFor).WithOptimizationInterval(c.OptimizationInterval)
			if c.SettleView {
				r.tp = r.tp.WithSettleView(r.settle.tracker)
			}
			if c.CapacityStore {
				r.tp = r.tp.WithCapacityStore(r.store)
			}
		}
	}
	if err := r.setSwitches(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *replayer) setSwitches() error {
	for pkg, sw := range r.opts.Switches {
		var err error
		switch pkg {
		case PackageSaturation:
			err = r.sat.SetSwitchesForReplay(sw)
		case PackageSLO:
			if r.slo == nil && r.opts.sloOptional {
				// No analyzer to set them on, but the names are still
				// checked: a misspelled one is an error here too.
				if err := slo.New(nil, nil).SetSwitchesForReplay(sw); err != nil {
					return fmt.Errorf("learnreplay: %w", err)
				}
				continue
			}
			if r.slo == nil {
				return errors.New("learnreplay: switches for the slo analyzer, which the run did not have")
			}
			err = r.slo.SetSwitchesForReplay(sw)
		case PackageThroughput:
			if r.tp == nil {
				return errors.New("learnreplay: switches for the throughput analyzer, which the run did not have")
			}
			err = r.tp.SetSwitchesForReplay(sw)
		case PackageCapacity:
			err = r.store.SetSwitchesForReplay(sw)
		case PackageSettle:
			err = r.settle.tracker.SetSwitchesForReplay(sw)
		default:
			return fmt.Errorf("learnreplay: no package %q has replay switches", pkg)
		}
		if err != nil {
			return fmt.Errorf("learnreplay: %w", err)
		}
	}
	return nil
}

// recordedRouter serves the slo analyzer the latency the run read.
type recordedRouter struct {
	// latency is the next answer; called whether it was asked for it.
	latency *domain.RouterLatency
	called  bool
}

// CollectRouterLatency implements slo.RouterLatencySource from the recording.
func (r *recordedRouter) CollectRouterLatency(context.Context, string, string) *domain.RouterLatency {
	r.called = true
	return r.latency
}
