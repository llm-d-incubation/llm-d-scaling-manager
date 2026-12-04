package main

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// --step-minute-mixture prices each step as the mixture of its minutes
// (issue llm-d-incubation/llm-d-scaling-manager#648): the replay switch
// slo.SwitchTTFTStepMinuteMixture, whose default is the planner's,
// whatif.DefaultStepMinuteMixture (learnreplay.PlannerSwitches). The replay
// keeps the prefill variant's fleet request rate a cycle
// (whatif.StepMinuteWindow), and the prefill side's processor-sharing stages
// or first-come wait are priced at each minute's rate and mixed by the
// minutes' requests (whatif.Prefill.StepMinutes). The measured sizes
// (--prefill-queue-tail) price their own per-pod load mixture and take none.

// stepMinuteMixtureFlag is the flag's name.
const stepMinuteMixtureFlag = "step-minute-mixture"

// stepMinuteMixtureUsage is the flag's help, on every command that takes it.
const stepMinuteMixtureUsage = "price each step's prefill wait and sharing as the mixture of its minutes' rates, read " +
	"from the recording's cycles, in place of the step's mean rate (issue #648); the default is the planner's"

// stepMinuteRequest is the request's StepMinuteMixture for the flag's
// value: nil at the planner's default, so a request at the default reads
// as before.
func stepMinuteRequest(on bool) *bool {
	if on == whatif.DefaultStepMinuteMixture {
		return nil
	}
	return &on
}

// stepMinuteOf is the flag's value a request's StepMinuteMixture asks; nil
// is the planner's default.
func stepMinuteOf(r *bool) bool {
	if r == nil {
		return whatif.DefaultStepMinuteMixture
	}
	return *r
}

// stepMinutes sets p's step-minute mixture where the replay kept the window
// (slo.SwitchTTFTStepMinuteMixture on), and says what it read.
func stepMinutes(pf *pricedFleet, ps *learnreplay.PrefillState, p *whatif.Prefill) {
	if ps.StepMinutes == nil {
		return
	}
	if p.QueueTail.Set() {
		pf.assume("no step-minute mixture: the measured prompt sizes price their own per-pod load mixture (--%s)",
			stepMinuteMixtureFlag)
		return
	}
	pts, n, blocks := ps.StepMinutes.Mixture()
	if n == 0 {
		pf.assume("no step-minute mixture: %d blocks of %s read (%d needed), or the rate never moved inside one past "+
			"its counting noise; each step priced at its mean rate (--%s)", blocks, whatif.StepMinuteStep,
			whatif.MinStepMinuteBlocks, stepMinuteMixtureFlag)
		return
	}
	p.StepMinutes, p.NStepMinutes = pts, n
	top := 0.0
	for _, m := range pts[:n] {
		top = max(top, m.Rate)
	}
	pf.assume("each step priced as the mixture of its minutes: %d points from %d blocks of %s, the busiest at %.3g "+
		"of the step's rate (--%s)", n, blocks, whatif.StepMinuteStep, top, stepMinuteMixtureFlag)
}
