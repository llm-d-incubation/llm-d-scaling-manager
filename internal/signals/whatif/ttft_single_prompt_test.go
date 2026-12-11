package whatif

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// singlePromptEstimate is a P/D prefill row of 4 ranks that ran one prompt
// size, 8000 computed tokens, all day and never queued or ran quiet: V_P and
// a refused, and the law read as the line through the origin and the
// minutes' mean, 0.65 s a request on a rank.
func singlePromptEstimate() prefill.Estimate {
	l := prefill.Law{Slope: 0.65 / 8000, Prompt: 8000, PromptLow: 7900, PromptHigh: 8100, Ranks: 4, Minutes: 136,
		Overhead: 0.05, OverheadKnown: true, SinglePrompt: true, SlopeUncertain: true}
	l.VP = float64(l.Ranks) * l.Prompt / (l.Slope * l.Prompt)
	return prefill.Estimate{VPRefused: prefill.NoPrefillCapacity, ARefused: prefill.TooFewLowLoadMinutes, Law: &l}
}

// singlePromptKnee is the prefill knee of the fallback's prefill from est on
// 2 pods at prompt i, in requests a second.
func singlePromptKnee(t *testing.T, est prefill.Estimate, i float64) Answer {
	t.Helper()
	fb, ok := FallbackFromEstimate(est, nil)
	require.True(t, ok)
	p := fb.From
	p.Replicas, p.PromptTokens, p.Imbalance = 2, i, 1
	a, ok := PrefillKnee(p).(Answer)
	require.True(t, ok, "%+v", PrefillKnee(p))
	return a
}

// A law of one prompt size measured what a request of that size costs, not
// its split into a fixed and a per-token part. At that prompt it is priced as
// measured; at a shorter one as if all of it were fixed (the request rate
// held), at a longer one as if all of it were per token (the token rate
// held): the split that costs more on each side, flagged SinglePromptBound.
// Before, a shorter prompt was priced at the one token rate, as if all of it
// were per token, and the knee read twice the rate at half the prompt.
func TestShapedVP_OnePromptSizePricesTheSplitThatCostsMore(t *testing.T) {
	est := singlePromptEstimate()
	at := singlePromptKnee(t, est, 8000)
	half := singlePromptKnee(t, est, 4000)
	twice := singlePromptKnee(t, est, 16000)
	require.Greater(t, at.Value, 0.0)
	assert.InDelta(t, 1, half.Value/at.Value, 1e-9, "shorter: the request's work held, all of it fixed")
	assert.InDelta(t, 0.5, twice.Value/at.Value, 1e-9, "longer: the token rate held, all of it per token")
	for _, a := range []Answer{at, half, twice} {
		assert.True(t, a.HasFlag(Flag("SinglePromptBound")), "%v", a.Flags)
	}
	assert.False(t, half.HasFlag(VPShapeMoved), "the shorter side is priced, not held")
	assert.True(t, twice.HasFlag(VPShapeMoved), "the longer side keeps the token rate's flag")

	// A law that told the parts apart prices along its own split, unflagged.
	spread := singlePromptEstimate()
	l := *spread.Law
	l.SinglePrompt, l.SlopeUncertain, l.S0, l.Slope = false, false, 0.25, 0.4/8000
	l.PromptLow, l.PromptHigh = 4000, 16000
	l.VP = float64(l.Ranks) * l.Prompt / (l.S0 + l.Slope*l.Prompt)
	spread.Law = &l
	s := singlePromptKnee(t, spread, 4000)
	assert.False(t, s.HasFlag(Flag("SinglePromptBound")))
	assert.Greater(t, s.Value/singlePromptKnee(t, spread, 8000).Value, 1.0, "with a measured split a shorter prompt costs less")
}

// The TTFT the fallback prices from a law of one prompt size is answered at
// that prompt: the own prefill is the measured request time, its band the
// fallback's, flagged SinglePromptBound.
func TestTTFTAt_OnePromptSizeIsAnswered(t *testing.T) {
	est := singlePromptEstimate()
	fb, ok := FallbackFromEstimate(est, nil)
	require.True(t, ok)
	p := fb.From
	p.Replicas, p.PromptTokens, p.PromptCV, p.Imbalance = 2, 8000, 0.1, 1
	fl := TTFTFleet{Prefill: p, FlowControl: FlowControl{State: FlowControlNoSeries}, LowerBoundKneeUnpriced: true}
	got := mustTTFT(t, TTFTAt(fl, 0.5, 0.95))
	assert.True(t, got.HasFlag(Flag("SinglePromptBound")), "%v", got.Flags)
	assert.GreaterOrEqual(t, got.Parts.OwnPrefill, 0.65/4+0.05-1e-9, "a request's measured time on the row, and the overhead")
}

// A law of one prompt size on a prefill curve holds the token rate at a
// longer prompt as the curve rescales it (tokenRateVP, VPScaledToPrompt),
// not the V_P read at I_vp: at twice I_vp the curve's per-token cost is
// s(2 I_vp)/s(I_vp) = 2.6/1.8 times I_vp's, and V_P read as it stands priced
// the longer prompt at I_vp's cost, a knee 1.44 times too high.
func TestShapedVP_OnePromptSizeOnACurveHoldsTheRescaledTokenRate(t *testing.T) {
	vp := singlePromptEstimate().Law.VP
	p := Prefill{VP: vp, VPPromptTokens: 8000, PromptTokens: 16000, VPSinglePrompt: true,
		CurveSlope: 1e-5, CurveCurvature: 1e-9}
	want := vp * (1e-5 + 1e-9*8000) / (1e-5 + 1e-9*16000)
	got, flag := p.shapedVP()
	assert.InDelta(t, want, got, 1e-9*want, "V_P %.6g at I_vp", vp)
	assert.Equal(t, VPScaledToPrompt, flag)
}
