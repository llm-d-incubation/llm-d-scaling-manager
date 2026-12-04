package whatif

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// fallbackLaw is a law as a P/D prefill row of 4 ranks reads it: 0.25 s a
// request and 55 us a computed token on a rank, at a 3000-token prompt.
func fallbackLaw() *prefill.Law {
	l := prefill.Law{S0: 0.25, Slope: 55e-6, Prompt: 3000, PromptLow: 1500, PromptHigh: 6000, Ranks: 4, Minutes: 900,
		Overhead: 0.6, OverheadKnown: true}
	l.VP = float64(l.Ranks) * l.Prompt / (l.S0 + l.Slope*l.Prompt)
	return &l
}

// servedOnlyEstimate is a fleet that never queued for capacity: V_P is the
// served peak, a lower bound, with a read from the engine's timing.
func servedOnlyEstimate() prefill.Estimate {
	return prefill.Estimate{VP: 20000, VPSource: prefill.SourceServedPeak, VPLowerBound: true,
		VPLowerBoundReason: prefill.NeverQueued, VPServedPeak: 20000, VPPromptTokens: 3000,
		A: 0.9, ASource: prefill.ASourceEngineTiming, Law: fallbackLaw()}
}

// fallbackFleet is fl priced on 2 pods at 3000-token prompts.
func fallbackTestFleet(p Prefill) TTFTFleet {
	p.Replicas, p.PromptTokens, p.PromptCV, p.Imbalance = 2, 3000, 1, 1.2
	return TTFTFleet{Prefill: p, FlowControl: FlowControl{State: FlowControlNoSeries}, LowerBoundKneeUnpriced: true}
}

// The fallback's estimate takes V_P and a from the law exactly where the
// estimate refuses them or holds V_P to a lower bound, and nowhere else.
func TestFallbackEstimate_TakesOnlyWhatIsMissing(t *testing.T) {
	law := fallbackLaw()

	got, flags, ok := FallbackEstimate(servedOnlyEstimate())
	require.True(t, ok, "the served peak alone")
	assert.InDelta(t, law.VP, got.VP, 1e-9, "the law's capacity, above the served peak")
	assert.Equal(t, prefill.SourceFallbackLaw, got.VPSource)
	assert.True(t, got.VPLowerBound, "the law counts one request a rank at a time: a lower bound")
	assert.InDelta(t, 0.9, got.A, 1e-12, "a learned stands")
	assert.InDelta(t, law.S0/4, got.VPRequestSeconds, 1e-12, "s0 a request on a rank, a quarter of it on the row")
	assert.Empty(t, flags)
	assert.Zero(t, got.VPPromptLow, "no prompt range where the estimate reads none (coverage off)")
	assert.Zero(t, got.VPPromptHigh)
	covered := servedOnlyEstimate()
	covered.VPPromptLow, covered.VPPromptHigh = 2800, 3200
	got, _, _ = FallbackEstimate(covered)
	assert.InDelta(t, law.PromptLow, got.VPPromptLow, 1e-9, "with coverage read, the law's range")
	assert.InDelta(t, law.PromptHigh, got.VPPromptHigh, 1e-9)

	noA := prefill.Estimate{VP: 16000, VPSource: prefill.SourcePeakUnderQueue, A: 0, ARefused: prefill.TooFewLowLoadMinutes, Law: law}
	got, _, ok = FallbackEstimate(noA)
	require.True(t, ok, "a refused")
	assert.InDelta(t, 16000.0, got.VP, 1e-9, "a V_P read under a queue stands")
	assert.InDelta(t, 0.85, got.A, 1e-12, "s0 plus the overhead")
	assert.Empty(t, string(got.ARefused))

	fine := prefill.Estimate{VP: 16000, VPSource: prefill.SourcePeakUnderQueue, A: 0.9, Law: law}
	_, _, ok = FallbackEstimate(fine)
	assert.False(t, ok, "nothing missing: no fallback")

	none := servedOnlyEstimate()
	none.Law = nil
	_, _, ok = FallbackEstimate(none)
	assert.False(t, ok, "no law: no fallback")
	refused := servedOnlyEstimate()
	refused.Law = &prefill.Law{Refused: prefill.NoPromptSpread}
	_, _, ok = FallbackEstimate(refused)
	assert.False(t, ok, "a refused law: no fallback")

	high := servedOnlyEstimate()
	high.VP = 2 * law.VP
	got, flags, ok = FallbackEstimate(high)
	require.True(t, ok)
	assert.InDelta(t, 2*law.VP, got.VP, 1e-9, "the pods served more than the law says: the served peak stands")
	assert.True(t, got.VPLowerBound)
	assert.Contains(t, flags, FallbackVPAtServedPeak)

	held := servedOnlyEstimate()
	h := *law
	h.Held, h.HeldBecause, h.SlopeUncertain = true, prefill.NoPromptSpread, true
	held.Law = &h
	_, flags, ok = FallbackEstimate(held)
	require.True(t, ok)
	assert.Contains(t, flags, FallbackLawHeld)
	assert.Contains(t, flags, FallbackSlopeUncertain)

	before := servedOnlyEstimate()
	_, _, _ = FallbackEstimate(before)
	assert.Equal(t, servedOnlyEstimate(), before, "the estimate is not changed")
}

// Where the model refuses the served peak, the fallback answers, flagged
// with the refusal it stands in for, with its band; with no fallback the
// refusal stands.
func TestTTFTAt_FallbackAnswersWhereTheModelRefuses(t *testing.T) {
	est := servedOnlyEstimate()
	p, u := PrefillFromEstimate(est)
	require.Nil(t, u)
	fl := fallbackTestFleet(p)

	off := TTFTAt(fl, 2, 0.9)
	ref, ok := off.(Unanswerable)
	require.True(t, ok, "served only: refused")
	assert.Equal(t, NoPrefillCapacity, ref.Reason)

	fb, ok := FallbackFromEstimate(est, nil)
	require.True(t, ok)
	fl.Fallback = &fb
	got := mustTTFT(t, TTFTAt(fl, 2, 0.9))
	assert.True(t, got.HasFlag(TTFTFallback))
	assert.True(t, got.HasFlag(FallbackForNoPrefillCapacity))
	require.NotNil(t, got.Fallback)
	assert.Equal(t, NoPrefillCapacity, got.Fallback.Refused)
	b := TTFTFallbackBand
	assert.InDelta(t, got.Seconds/b.Factor, got.Fallback.Lo, 1e-12)
	assert.InDelta(t, got.Seconds*b.Factor, got.Fallback.Hi, 1e-12)
	assert.Contains(t, got.Fallback.FallbackWords(), "fallback: the TTFT model refused (NoPrefillCapacity")

	// The figure is the model's own on the fallback's inputs.
	direct := fl
	direct.Fallback = nil
	direct.Prefill = fl.Prefill.withFallback(fb.From)
	want := mustTTFT(t, TTFTAt(direct, 2, 0.9))
	assert.InDelta(t, want.Seconds, got.Seconds, 1e-12)
}

// Where the model answers, a fallback on the fleet changes nothing.
func TestTTFTAt_FallbackLeavesTheModelsAnswer(t *testing.T) {
	est := prefill.Estimate{VP: 16000, VPSource: prefill.SourcePeakUnderQueue, VPLowerBound: true, A: 0.9, Law: fallbackLaw()}
	p, u := PrefillFromEstimate(est)
	require.Nil(t, u)
	fl := fallbackTestFleet(p)
	fb, ok := FallbackFromEstimate(est, nil)
	require.True(t, ok, "a lower bound: the fallback stands by past its knee")
	with := fl
	with.Fallback = &fb
	for _, rate := range []float64{0.5, 2, 4} {
		for _, q := range []float64{0, 0.5, 0.9} {
			assert.Equal(t, TTFTAt(fl, rate, q), TTFTAt(with, rate, q), "rate %g q %g", rate, q)
		}
	}
	tg := TTFTTarget{Seconds: 3, Percentile: 0.9}
	assert.Equal(t, RateForTTFT(fl, tg), RateForTTFT(with, tg))

	// Past the lower bound's knee the model refuses and the fallback prices.
	knee := mustTTFT(t, TTFTAt(fl, 0.5, 0.9)).PrefillKnee
	r := knee * 1.05
	_, refused := TTFTAt(fl, r, 0.9).(Unanswerable)
	require.True(t, refused)
	switch v := TTFTAt(with, r, 0.9).(type) {
	case TTFT:
		assert.True(t, v.HasFlag(FallbackForPastLowerBoundKnee))
	case Unanswerable:
		assert.Contains(t, v.Detail, "the TTFT fallback, in place of PastLowerBoundKnee", "never silent")
	}
}

// Where the estimate itself is refused, every figure is the fallback's.
func TestTTFTAt_FallbackForARefusedEstimate(t *testing.T) {
	est := prefill.Estimate{VP: 16000, VPSource: prefill.SourcePeakUnderQueue, ARefused: prefill.TooFewLowLoadMinutes, Law: fallbackLaw()}
	_, refused := PrefillFromEstimate(est)
	require.NotNil(t, refused)
	assert.Equal(t, NoFixedLatency, refused.Reason)
	fbEst, _, ok := FallbackEstimate(est)
	require.True(t, ok)
	p, u := PrefillFromEstimate(fbEst)
	require.Nil(t, u)
	fl := fallbackTestFleet(p)
	fb, ok := FallbackFromEstimate(est, refused)
	require.True(t, ok)
	fl.Fallback = &fb
	got := mustTTFT(t, TTFTAt(fl, 1, 0.9))
	assert.True(t, got.HasFlag(FallbackForNoFixedLatency))
	assert.Equal(t, NoFixedLatency, got.Fallback.Refused)
}

// A rate answer on the fallback is sized on the band's upper side: the rate
// whose figure times the factor meets the target.
func TestRateForTTFT_FallbackSizesOnTheSafeSide(t *testing.T) {
	est := servedOnlyEstimate()
	est.VPServedPeak = 0 // no extrapolation widening in this test
	p, _ := PrefillFromEstimate(est)
	fl := fallbackTestFleet(p)
	fb, ok := FallbackFromEstimate(est, nil)
	require.True(t, ok)
	fl.Fallback = &fb
	tg := TTFTTarget{Seconds: 4, Percentile: 0.9}
	a, ok := RateForTTFT(fl, tg).(Answer)
	require.True(t, ok)
	assert.True(t, a.HasFlag(TTFTFallback))
	assert.True(t, a.HasFlag(FallbackForNoPrefillCapacity))
	at := mustTTFT(t, TTFTAt(fl, a.Value, tg.Percentile))
	assert.InDelta(t, tg.Seconds, at.Fallback.Hi, 0.01*tg.Seconds, "the upper edge meets the target at the rate")
	point, ok := RateForTTFT(fl.fallbackFleet(), tg).(Answer)
	require.True(t, ok)
	assert.Less(t, a.Value, point.Value, "the safe side admits less rate than the point")
}

// Past the served peak the upper side widens by the work's ratio to it.
func TestTTFTAt_FallbackWidensPastTheServedPeak(t *testing.T) {
	est := servedOnlyEstimate()
	p, _ := PrefillFromEstimate(est)
	fl := fallbackTestFleet(p)
	fb, ok := FallbackFromEstimate(est, nil)
	require.True(t, ok)
	fl.Fallback = &fb
	under := mustTTFT(t, TTFTAt(fl, 1, 0.9))
	assert.False(t, under.HasFlag(FallbackAboveServed))
	assert.InDelta(t, TTFTFallbackBand.Factor, under.Fallback.HiFactor, 1e-12)
	// 2 pods, f 1.2: the busiest pod computes 1.2 x 3000 / 2 tokens a request.
	rate := 1.1 * est.VPServedPeak * 2 / (3000 * 1.2)
	over := mustTTFT(t, TTFTAt(fl, rate, 0.9))
	assert.True(t, over.HasFlag(FallbackAboveServed))
	assert.InDelta(t, 1.1*TTFTFallbackBand.Factor, over.Fallback.HiFactor, 1e-9)
	assert.InDelta(t, over.Seconds*over.Fallback.HiFactor, over.Fallback.Hi, 1e-12)
}

// The sensitivity sweep's corners carry no fallback: the span is the model's
// own, so a corner the model refuses stays refused.
func TestSensitivityFleets_CornersCarryNoFallback(t *testing.T) {
	est := servedOnlyEstimate()
	p, _ := PrefillFromEstimate(est)
	fl := fallbackTestFleet(p)
	fb, ok := FallbackFromEstimate(est, nil)
	require.True(t, ok)
	fl.Fallback = &fb
	corners := SensitivityFleets(fl)
	require.NotEmpty(t, corners)
	for _, c := range corners {
		assert.Nil(t, c.Fallback)
		_, refused := TTFTAt(c, 2, 0.9).(Unanswerable)
		assert.True(t, refused, "served only, no fallback: the corner is the model's refusal")
	}
	require.NotNil(t, fl.Fallback, "the fleet itself keeps its fallback")
}

// A knee off a fleet the fallback priced whole carries the fallback's flags;
// one off a fleet the model prices does not.
func TestFallbackPrefill_MarksAKneeOffItsOwnPrefill(t *testing.T) {
	refused := refuse(NoFixedLatency, "no a")
	whole := FallbackPrefill{Refused: &refused, Flags: []Flag{FallbackLawHeld}}
	knee := Answer{Value: 10, Flags: []Flag{VPLowerBound}}
	got, ok := whole.Mark(knee).(Answer)
	require.True(t, ok)
	assert.True(t, got.HasFlag(TTFTFallback))
	assert.True(t, got.HasFlag(FallbackForNoFixedLatency))
	assert.True(t, got.HasFlag(FallbackLawHeld))
	assert.Equal(t, []Flag{VPLowerBound}, knee.Flags, "not changed in place")
	standing := FallbackPrefill{}
	assert.Equal(t, Result(knee), standing.Mark(knee))
}

// Past the fallback's own knee nothing is priced: its V_P is a lower bound,
// so the fallback never calls the fleet saturated on it, and the refusal
// names the one it stood in for.
func TestTTFTAt_FallbackNeverSaturatesOnABound(t *testing.T) {
	est := servedOnlyEstimate()
	p, _ := PrefillFromEstimate(est)
	fl := fallbackTestFleet(p)
	fb, ok := FallbackFromEstimate(est, nil)
	require.True(t, ok)
	fl.Fallback = &fb
	knee := mustTTFT(t, TTFTAt(fl, 1, 0.9)).PrefillKnee
	u, ok := TTFTAt(fl, 1.2*knee, 0.9).(Unanswerable)
	require.True(t, ok)
	assert.Equal(t, PastLowerBoundKnee, u.Reason, "not Saturated")
	assert.Contains(t, u.Detail, "the TTFT fallback, in place of NoPrefillCapacity")
	assert.Contains(t, u.Flags, TTFTFallback)
}

// The model's envelope never validates a figure the fallback priced.
func TestEnvelope_NeverValidatesAFallbackFigure(t *testing.T) {
	v := DefaultEnvelope().Judge(Figure{Kind: FigureTTFT, Percentile: 0.9, Flags: []Flag{TTFTFallback}})
	assert.False(t, v.Validated())
	assert.Contains(t, v.String(), "the TTFT fallback")
}
