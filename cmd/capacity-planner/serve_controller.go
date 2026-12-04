package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/steadystate"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// ReplayController is the controller replayed over req's recording with the
// switch set asked (whatifapi.ControllerReplayer), the controller's
// constructor defaults or the planner's switches on it, at slo: the page's
// SLO, put in place of each cycle's policy's own as someone setting the SLO
// analyzer's targets would (steadystate.ControllerReplayOptions.SLO). X and
// Y are summed over the variants req prices, as the recorded ones are
// (learnreplay.SeriesVariants).
func (s *servedSources) ReplayController(_ context.Context, req whatifapi.InputsRequest, set string, slo whatifapi.ControllerSLO) (whatifapi.ControllerStepper, error) {
	if req.Source == nil || req.Source.Kind != whatifapi.SourceRecording {
		return nil, whatifapi.InputErrorf("the controller is replayed over a recording source")
	}
	path, release, err := s.recordingPath(*req.Source)
	if err != nil {
		return nil, err
	}
	done := func() {
		if release != nil {
			release()
		}
	}
	src, err := openRecording(path, true)
	if err != nil {
		done()
		return nil, err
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
	c := &controllerStepper{in: in, src: src, release: done, r: r,
		v: learnreplay.SeriesVariants{Prefill: req.PrefillVariant, Decode: req.DecodeVariant}}
	if r.SizesOnPlannerFit() {
		// The controller sizes on the planner's fit of its own trailing
		// cycles: the fitter reads the recording's events as the controller
		// wrote them, up to each cycle replayed.
		if err := c.withFitter(s.sloTTFT, s.sloTPOT); err != nil {
			_ = c.Close()
			return nil, err
		}
	}
	return c, nil
}

// withFitter sets the replay's planner fitter (windowFitter), on day-plan's
// flags at the targets the replay is configured with where the recording's
// policy sets none, and the recording's events it reads.
func (c *controllerStepper) withFitter(ttft, tpot *whatifapi.PolicyObjective) error {
	var args []string
	if ttft != nil && ttft.Seconds > 0 {
		args = append(args, "--ttft", fmt.Sprintf("%gs@%s", ttft.Seconds, ttft.Statistic))
	}
	if tpot != nil && tpot.Seconds > 0 && tpot.Statistic == backtestMean {
		args = append(args, "--tpot", fmt.Sprintf("%gs", tpot.Seconds))
	}
	fit, err := newWindowFitter(append(args, "--no-self-check"))
	if err != nil {
		return err
	}
	raw, err := c.src.open()
	if err != nil {
		return err
	}
	c.fit, c.raw, c.events = fit, raw, learnrec.NewScanner(raw)
	// A replay steps faster than the cycles came: each job is published
	// when a goroutine started at its cycle would have been done.
	fit.jobs = &replayJobs{ctx: context.Background()}
	c.r.SetPlannerFitter(fit)
	return nil
}

// feed gives the fitter the recording's events written up to at.
func (c *controllerStepper) feed(at time.Time) {
	if c.fit == nil {
		return
	}
	if c.pending != nil {
		if c.pending.Now.After(at) {
			return
		}
		c.fit.Add(*c.pending)
		c.pending = nil
	}
	for c.events.Scan() {
		ev := c.events.Event()
		if ev.Now.After(at) {
			c.pending = &ev
			return
		}
		c.fit.Add(ev)
		if c.fed++; c.fed%fitTrimEvery == 0 {
			c.fit.w.Trim(ev.Now.Add(-c.fit.windowLen()))
		}
	}
}

// fitTrimEvery is how many events the fitter is fed between trims of its
// window to the fit's length: its memory stays bounded between fits.
const fitTrimEvery = 2000

// controllerStepper steps one replayed controller over one recording.
type controllerStepper struct {
	in      *learnreplay.ControllerInputs
	src     *recordingSource
	release func()
	r       *steadystate.ControllerReplay
	v       learnreplay.SeriesVariants
	// fit is the planner fitter under slo.SwitchSizesOnPlannerFit, nil
	// otherwise; raw and events read the recording's events it is fed,
	// pending the first one past the cycle, and fed counts them.
	fit     *windowFitter
	raw     io.ReadCloser
	events  *learnrec.Scanner
	pending *learnrec.RawEvent
	fed     int
}

// Next replays the recording's next cycle.
func (c *controllerStepper) Next(ctx context.Context) (whatifapi.ReplayedCycle, bool, error) {
	in, ok, err := c.in.Next()
	if err != nil || !ok {
		return whatifapi.ReplayedCycle{}, false, err
	}
	c.feed(in.At)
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
	if c.raw != nil {
		_ = c.raw.Close()
	}
	_ = c.src.Close()
	c.release()
	return err
}
