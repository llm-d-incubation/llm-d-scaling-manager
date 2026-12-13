package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// stepHitServed is the fit of hitRecording at a computed-token hit of
// 1 - 1/wholeScale: the evening's fit, read at 0.83, in miniature.
func stepHitServed(t *testing.T, wholeScale float64) (*servedState, learnreplay.VariantState, float64) {
	t.Helper()
	st, err := learnreplay.StateAt(context.Background(), hitRecording(t, wholeScale, 0.83), learnreplay.Options{}, learnreplay.StateQuery{})
	require.NoError(t, err)
	require.Len(t, st.Prefill, 1)
	// The served-work floor (prefill-vp-served-unqueued) raises a
	// lower-bound knee at a read prompt only; the knees compared here are
	// the ones V_P gives.
	st.Prefill[0].ServedComputed, st.Prefill[0].ServedComputedWindow = nil, nil
	var dec learnreplay.VariantState
	for _, v := range st.Variants {
		if domain.CanonicalRole(v.Role) == domain.RoleDecode {
			dec = v
		}
	}
	require.NotEmpty(t, dec.Variant)
	hit, ok := st.Prefill[0].PromptWindow.ComputedHit()
	require.True(t, ok)
	return &servedState{st: st, decodeVariant: dec.Variant, prefillVariant: st.Prefill[0].Variant}, dec, hit
}

// A backtest's step and a day plan's bucket are priced at the prompt their
// own prefill pods computed, not at their whole prompt netted by the fit's
// hit. The evening's fit, read at a 0.83 hit, priced the midday's
// 115k-token prompts, which hit 0.95, at 3.4 times the tokens their pods
// computed: past the knee at every step, a TTFT of 60 to 3,000 s against
// the 1.6 to 2.4 s measured. Here the fit reads a 0.83 hit and the step,
// seven times the fit's prompt as the morning's 122k is the evening's
// 18k, computed 4.5% of it: the step prices exactly as the same prompt
// asked at its own hit, stated, and its prefill knee is the stated one's,
// not 3.7 times under it.
func TestTTFT_AStepIsPricedAtTheHitItsPodsComputed(t *testing.T) {
	const wholeScale, stepHit = 6.0, 0.955
	s, dec, fitHit := stepHitServed(t, wholeScale)
	require.InDelta(t, 1-1/wholeScale, fitHit, 0.01, "premise: the fit reads a 0.83 computed-token hit")
	whole := 7 * dec.Shape.InputTokens
	computed := whole * (1 - stepHit)

	fleet := func(k whatifapi.Knobs) *servedFleet {
		t.Helper()
		k.Prefill, k.Headroom, k.OutputTokens = s.st.Prefill[0].Pods, 0.85, dec.Shape.OutputTokens
		f, err := s.fleetAt(k)
		require.NoError(t, err)
		return f
	}
	step := fleet(whatifapi.Knobs{PromptTokens: whole, PromptTokensRead: true, PrefillComputedTokens: computed})
	h := stepHit
	stated := fleet(whatifapi.Knobs{PromptTokens: whole, PrefixHit: &h})

	p := step.pf.fleet.Prefill
	t.Logf("fit hit %.4f; step whole %.0f, computed %.0f; priced %.0f (stated hit: %.0f); netted by the fit's hit it would be %.0f",
		fitHit, whole, computed, p.PromptTokens, stated.pf.fleet.Prefill.PromptTokens, whole*(1-fitHit))
	assert.InDelta(t, computed, p.PromptTokens, 1e-6*computed, "the step's own computed prompt, not the whole one netted by the fit's hit")
	assert.InDelta(t, stepHit, p.PromptHitRate, 1e-9)
	assert.InDelta(t, stated.pf.fleet.Prefill.PromptTokens, p.PromptTokens, 0.01*computed, "the step prices as the same prompt at its hit, stated")

	kStep, ok := step.PrefillKnee().(whatif.Answer)
	require.True(t, ok, "%#v", step.PrefillKnee())
	kStated, ok := stated.PrefillKnee().(whatif.Answer)
	require.True(t, ok, "%#v", stated.PrefillKnee())
	t.Logf("prefill knee: step %.3f r/s, stated hit %.3f r/s", kStep.Value, kStated.Value)
	assert.InDelta(t, kStated.Value, kStep.Value, 0.02*kStated.Value, "the knee is the stated hit's")

	// At half the stated knee the step's TTFT is the stated one's, and is
	// priced (not past the knee, as netting by the fit's hit priced it).
	rate := kStated.Value / 2
	tStep, ok := step.TTFTAt(rate).(whatif.TTFT)
	require.True(t, ok, "%#v", step.TTFTAt(rate))
	tStated, ok := stated.TTFTAt(rate).(whatif.TTFT)
	require.True(t, ok, "%#v", stated.TTFTAt(rate))
	assert.InDelta(t, tStated.Seconds, tStep.Seconds, 0.02*tStated.Seconds, "the TTFT at half the knee is the stated hit's")
}
