package main

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/steadystate"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// ReplayController is the controller replayed over req's recording with the
// switch set asked (whatifapi.ControllerReplayer), the controller's
// constructor defaults or the planner's switches on it, at slo: the page's
// SLO, put in place of each cycle's policy's own as someone setting the SLO
// analyzer's targets would (steadystate.ControllerReplayOptions.SLO). X and
// Y are summed over the variants req prices, as the recorded ones are
// (learnreplay.SeriesVariants). A Prometheus source is replayed over the
// window req names, as its inputs captured it (liveWindow).
func (s *servedSources) ReplayController(ctx context.Context, req whatifapi.InputsRequest, set string, slo whatifapi.ControllerSLO) (whatifapi.ControllerStepper, error) {
	if req.Source == nil || req.Source.Kind != whatifapi.SourceRecording && req.Source.Kind != whatifapi.SourcePrometheus {
		return nil, whatifapi.InputErrorf("the controller is replayed over a recording or a Prometheus window")
	}
	var src *recordingSource
	done := func() {}
	if req.Source.Kind == whatifapi.SourcePrometheus {
		var err error
		if src, err = s.liveWindow(ctx, *req.Source); err != nil {
			return nil, err
		}
	} else {
		path, release, err := s.recordingPath(*req.Source)
		if err != nil {
			return nil, err
		}
		if release != nil {
			done = release
		}
		if src, err = openRecording(path, true); err != nil {
			done()
			return nil, err
		}
	}
	in, err := learnreplay.OpenControllerInputs(src.open, learnreplay.StateQuery{ModelID: req.Model})
	if err != nil {
		_ = src.Close()
		done()
		return nil, err
	}
	var switches map[string]map[string]bool
	if set == whatifapi.ControllerPlannerRecipe {
		switches = learnreplay.PlannerSwitches()
	}
	// The page opens at the policy's SLO, else the server's (--ttft-target,
	// --tpot-target), so the replay it first asks for is at those; a page
	// SLO set by hand is the controller's SLO analyzer set to it.
	r, err := steadystate.NewControllerReplay(steadystate.ControllerReplayOptions{Switches: switches,
		Interval: in.Start().Saturation.BorrowTickGap / 3, SLO: controllerSLO(slo.TTFT, slo.TPOT)})
	if err != nil {
		_ = in.Close()
		_ = src.Close()
		done()
		return nil, err
	}
	return &controllerStepper{in: in, src: src, release: done, r: r,
		v: learnreplay.SeriesVariants{Prefill: req.PrefillVariant, Decode: req.DecodeVariant}}, nil
}

// liveWindow is the recording of the Prometheus window src names: the one
// its inputs captured, where the server still keeps it (windowCache), else
// the window captured again. src names the window by its ends, so that a
// later capture reads the same window, not a later last hour.
func (s *servedSources) liveWindow(ctx context.Context, src whatifapi.SourceRequest) (*recordingSource, error) {
	if src.From == "" || src.To == "" {
		return nil, whatifapi.InputErrorf("the controller is replayed over a Prometheus window with both ends")
	}
	f := answerFlags{question: "serve", warn: s.warn}
	if err := s.windowOf(ctx, &f, src); err != nil {
		return nil, err
	}
	from, ferr := time.Parse(time.RFC3339Nano, src.From)
	to, terr := time.Parse(time.RFC3339Nano, src.To)
	if ferr == nil && terr == nil {
		if data, ok := s.windows.get(f.window.namespace, from, to); ok {
			return memoryRecording(data), nil
		}
	}
	// On a warm window the inputs keep the span learned from the anchor
	// (windows), not this one: the window shown is captured from the
	// samples held (windowOf), generated once and kept beside them
	// (heldWindow.reusable), and what is held is left as the inputs read
	// it: neither pruned to this window nor written to disk again.
	f.heldReadOnly = true
	data, err := f.windowRecording(ctx)
	if err != nil {
		return nil, apiError(err)
	}
	return memoryRecording(data), nil
}

// windowsKept is the most Prometheus windows windowCache keeps: the page's
// window, and one the page moved off.
const windowsKept = 2

// windowCache keeps the recordings of the Prometheus windows last
// captured, by namespace and ends, so that the controller replayed over a
// live window reads what its inputs read and Prometheus is not queried
// for the window twice. It weighs at most whatifapi.DefaultInputsBytes,
// the newest kept whatever it weighs.
type windowCache struct {
	once sync.Once
	c    *whatifapi.Cache[[]byte]
}

// cache is the cache, made on first use.
func (w *windowCache) cache() *whatifapi.Cache[[]byte] {
	w.once.Do(func() {
		w.c = whatifapi.NewCache(windowsKept, whatifapi.DefaultInputsBytes, func(b []byte) int { return len(b) })
	})
	return w.c
}

// windowKey names a window by its namespace and ends.
func windowKey(namespace string, from, to time.Time) string {
	return namespace + "|" + from.UTC().Format(time.RFC3339Nano) + "|" + to.UTC().Format(time.RFC3339Nano)
}

// keep keeps the recording data of the window; nil keeps nothing.
func (w *windowCache) keep(namespace string, from, to time.Time, data []byte) {
	if data != nil {
		w.cache().Put(windowKey(namespace, from, to), data)
	}
}

// get is the recording of the window, where kept.
func (w *windowCache) get(namespace string, from, to time.Time) ([]byte, bool) {
	return w.cache().Get(windowKey(namespace, from, to))
}

// controllerStepper steps one replayed controller over one recording.
type controllerStepper struct {
	in      *learnreplay.ControllerInputs
	src     *recordingSource
	release func()
	r       *steadystate.ControllerReplay
	v       learnreplay.SeriesVariants
}

// Next replays the recording's next cycle.
func (c *controllerStepper) Next(ctx context.Context) (whatifapi.ReplayedCycle, bool, error) {
	in, ok, err := c.in.Next()
	if err != nil || !ok {
		return whatifapi.ReplayedCycle{}, false, err
	}
	for _, st := range in.Restored {
		c.r.Restore(st.At, st.State)
	}
	for _, d := range in.Filed {
		c.r.FileScaleTarget(in.At, d)
	}
	c.r.ServeRouter(in.Router)
	got, err := c.r.Step(ctx, in.At, in.Input)
	if err != nil {
		if ctx.Err() != nil {
			return whatifapi.ReplayedCycle{}, false, ctx.Err()
		}
		// As the controller: a model whose analysis fails decides
		// nothing this cycle, and the next cycle goes on.
		return whatifapi.ReplayedCycle{Cycle: in.Cycle, At: in.At, Unbounded: unbounded(in.Input), Failed: err.Error()}, true, nil
	}
	return whatifapi.ReplayedCycle{Cycle: in.Cycle, At: in.At, WarmUp: got.WarmUp, Unbounded: unbounded(in.Input),
		Controller: replayedSample(got, in.Input, c.v)}, true, nil
}

// unbounded says a variant of the cycle's model has no ScaledObject floor
// or ceiling: the recording carried none (a capture that saw no HPA of
// it), so the controller is replayed with none. A ceiling is always read
// where an HPA was (KEDA writes 100 for a ScaledObject that sets none),
// while a floor of 1 is not kept, so the ceiling alone says it.
func unbounded(in domain.AnalyzerInput) bool {
	for _, vs := range in.VariantStates {
		if vs.MaxReplicas == nil {
			return true
		}
	}
	return false
}

// replayedSample is a replayed cycle's X and Y over the variants v counts,
// counted as the recorded figures are (learnreplay.ControllerSampleOf): a
// figure is read only where the optimizer decided every counted variant,
// since a sum over the decided ones would read low.
func replayedSample(got steadystate.ControllerReplayCycle, in domain.AnalyzerInput, v learnreplay.SeriesVariants) whatifapi.SeriesController {
	if !got.Decided {
		return whatifapi.SeriesController{}
	}
	in.VariantStates = slices.Clone(in.VariantStates)
	for i := range in.VariantStates {
		vs := &in.VariantStates[i]
		vs.Controller = nil
		if x, ok := got.Variants[vs.VariantName]; ok {
			vs.Controller = &domain.ControllerReading{Suggested: x.Suggested, SuggestedSet: true,
				Provided: x.Provided, ProvidedSet: true, Short: x.Short}
		}
	}
	s := seriesControllerOf(learnreplay.ControllerSampleOf(in, v))
	if s == nil {
		return whatifapi.SeriesController{}
	}
	// What sized X: the composite's contributors and decision path, by the
	// role the variants are counted under.
	for role, r := range got.Roles {
		if len(r.SizedBy) > 0 {
			if s.SizedBy == nil {
				s.SizedBy = map[string][]string{}
			}
			s.SizedBy[role] = slices.Clone(r.SizedBy)
		}
		if len(r.Paths) > 0 {
			if s.Paths == nil {
				s.Paths = map[string][]string{}
			}
			s.Paths[role] = slices.Clone(r.Paths)
		}
	}
	return *s
}

// Close ends the pass and lets the recording go.
func (c *controllerStepper) Close() error {
	err := c.in.Close()
	_ = c.src.Close()
	c.release()
	return err
}
