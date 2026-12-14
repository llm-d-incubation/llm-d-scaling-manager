package learnreplay

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The planner's own decode term windows read slo.SwitchTTFTDecodeSpeculatingHeld:
// with it, a fleet whose every decode row speculates holds the decode engine's
// measured TTFT for D, its ITL per accepted token as the planner's line is;
// without it, D is omitted and the old sum T_xfer + ITL stands for it. With
// it, the rows are the step law's (prefill.StepLawFit), held at the step they
// read, and never D's fit: at that step D is the measured TTFT.
func TestTerm_TheDecodeSpeculatingHeldSwitch(t *testing.T) {
	term := func(on, perToken bool) (whatif.DecodeTerm, prefill.DecodeTermEstimate) {
		s := newTTFTSamples(true)
		s.specHeld, s.itlPerToken = on, perToken
		args := func(string) string { return "" }
		for i := range 40 {
			pre := prefillRow("p0", 2600, 1)
			pre.AvgInputTokens, pre.AvgInputTokensRecent = 2600, 2600
			dec := decodeRow("d0", 0.35, 1.5)
			dec.AvgITL, dec.AvgITLKnown, dec.CapacityQueueKnown = 0.04, true, true
			dec.AvgInputTokens, dec.AvgInputTokensRecent = 40000, 40000
			dec.SpecAcceptedPerStep, dec.SpecAcceptedPerStepKnown = 1.5, true
			s.noteTerm(pdInput(pre, dec), time.Unix(int64(15*i), 0), args)
		}
		est := s.terms["dec"].Estimate()
		return whatif.TermFromEstimate(est), est
	}
	off, offEst := term(false, true)
	assert.True(t, off.EngineOmitted, "off, as before: the old sum stands for D")
	assert.Equal(t, prefill.TooFewDecodeMinutes, off.EngineRefused)
	assert.Equal(t, prefill.TooFewDecodeMinutes, offEst.StepLaw.Refused, "off, no row reaches the law either")

	// One step time and one prompt: k is the prior and x0 holds the rest.
	on, onEst := term(true, true)
	assert.False(t, on.EngineOmitted)
	assert.True(t, on.StepLaw)
	assert.True(t, on.StepCountPrior)
	assert.Equal(t, prefill.TooFewDecodeMinutes, onEst.Decode.Refused, "never in D's fit")
	assert.InDelta(t, 2.5, on.StepTokens, 1e-12)
	assert.InDelta(t, prefill.StepCountPrior*2.5, on.PerStep, 1e-9, "k steps of 2.5 tokens on a per-token line")
	assert.InDelta(t, 0.35, on.Engine.Base+on.PerStep*0.04/2.5, 1e-9, "the decode engine's measured TTFT, at the line it read")

	step, _ := term(true, false)
	assert.InDelta(t, prefill.StepCountPrior, step.PerStep, 1e-12, "a per-step line reads the step as it is")
	assert.InDelta(t, 0.35, step.Engine.Base+step.PerStep*0.04, 1e-9)
}

// The planner turns the switch on (StatesFrom reads it from PlannerSwitches).
func TestPlannerSwitches_TheDecodeSpeculatingHeldIsOn(t *testing.T) {
	assert.True(t, PlannerSwitches()[PackageSLO][slo.SwitchTTFTDecodeSpeculatingHeld])
}
