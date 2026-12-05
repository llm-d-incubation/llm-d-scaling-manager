package whatif

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// safeSideFleet is the served-only fleet of TestRateForTTFT_FallbackSizesOnTheSafeSide
// with its fallback, and the fallback's zero-load floor at q.
func safeSideFleet(t *testing.T, q float64) (TTFTFleet, float64) {
	t.Helper()
	est := servedOnlyEstimate()
	est.VPServedPeak = 0 // no extrapolation widening in this test
	p, _ := PrefillFromEstimate(est)
	fl := fallbackTestFleet(p)
	fb, ok := FallbackFromEstimate(est, nil)
	require.True(t, ok)
	fl.Fallback = &fb
	floor := mustTTFT(t, TTFTAt(fl.fallbackFleet(), 1e-6, q)).Seconds
	require.Greater(t, floor, 0.0)
	return fl, floor
}

// The fallback tests its floor against the target, not against the target
// over the band's factor: a target above the floor but under the floor
// times the factor is answered at the rate that meets the target itself,
// flagged FallbackSafeSideUnmet, its band from 0 to it. A target under the
// floor stays refused.
func TestRateForTTFT_FallbackTestsTheFloorAgainstTheTarget(t *testing.T) {
	const q = 0.9
	fl, floor := safeSideFleet(t, q)
	f := TTFTFallbackBand.Factor
	require.Greater(t, f, 1.3)

	tg := TTFTTarget{Seconds: 1.3 * floor, Percentile: q}
	require.Less(t, tg.Seconds/f, floor, "the band's upper side is under the floor: no safe-side rate")
	a, ok := RateForTTFT(fl, tg).(Answer)
	require.True(t, ok, "%+v", RateForTTFT(fl, tg))
	assert.Greater(t, a.Value, 0.0)
	assert.True(t, a.HasFlag(FallbackSafeSideUnmet))
	assert.True(t, a.HasFlag(TTFTFallback))
	assert.True(t, a.HasFlag(FallbackForNoPrefillCapacity))
	require.NotNil(t, a.Band)
	assert.Zero(t, a.Band.Lo, "the band runs down to 0")
	assert.InDelta(t, a.Value, a.Band.Hi, 1e-12)
	point, ok := RateForTTFT(fl.fallbackFleet(), tg).(Answer)
	require.True(t, ok)
	assert.InDelta(t, point.Value, a.Value, 1e-12, "the rate that meets the target itself")

	// Where the safe side is reachable nothing changes: no flag, no band.
	wide := TTFTTarget{Seconds: 2 * f * floor, Percentile: q}
	safe, ok := RateForTTFT(fl, wide).(Answer)
	require.True(t, ok)
	assert.False(t, safe.HasFlag(FallbackSafeSideUnmet))

	under := TTFTTarget{Seconds: 0.9 * floor, Percentile: q}
	u, ok := RateForTTFT(fl, under).(Unanswerable)
	require.True(t, ok, "a target under the floor itself stays refused")
	assert.Equal(t, TargetBelowFloor, u.Reason)
	assert.Contains(t, u.Detail, "the TTFT fallback, in place of NoPrefillCapacity", "never silent")
}

// The law's a holds the pod's overhead: the fallback carries it as the
// fleet's FixedOverhead, so the front law takes it out of a once, whatever
// overhead the fleet's own prefill held. A law whose s0 is 0 (an intercept
// held at its bound) is all overhead, and carries it too.
func TestFallbackEstimate_CarriesTheLawsOverheadOnce(t *testing.T) {
	law := fallbackLaw()
	est := prefill.Estimate{VP: 16000, VPSource: prefill.SourcePeakUnderQueue, ARefused: prefill.TooFewLowLoadMinutes, Law: law}
	got, _, ok := FallbackEstimate(est)
	require.True(t, ok)
	assert.InDelta(t, law.S0+law.Overhead, got.A, 1e-12)
	assert.True(t, got.AOverheadKnown)
	assert.InDelta(t, law.Overhead, got.AOverhead, 1e-12)

	fb, ok := FallbackFromEstimate(est, nil)
	require.True(t, ok)
	assert.InDelta(t, law.Overhead, fb.From.FixedOverhead, 1e-12)
	own := Prefill{VP: 16000, FixedLatency: 0.9}
	assert.Zero(t, own.FixedOverhead)
	assert.InDelta(t, law.Overhead, own.withFallback(fb.From).FixedOverhead, 1e-12,
		"the fleet takes the fallback's overhead with its a, not its own")

	zero := *law
	zero.S0 = 0
	zero.VP = float64(zero.Ranks) * zero.Prompt / (zero.Slope * zero.Prompt)
	est.Law = &zero
	fb, ok = FallbackFromEstimate(est, nil)
	require.True(t, ok)
	assert.InDelta(t, zero.Overhead, fb.From.FixedLatency, 1e-12, "a is the overhead alone")
	assert.InDelta(t, zero.Overhead, fb.From.FixedOverhead, 1e-12, "and all of it is overhead")
}

// belowFloorEstimate is a fleet whose V_P is a peak under a queue, a lower
// bound far under its law's: its floor at a 3000-token prompt is priced
// above 2 s.
func belowFloorEstimate() prefill.Estimate {
	return prefill.Estimate{VP: 2000, VPSource: prefill.SourcePeakUnderQueue, VPLowerBound: true, VPPromptTokens: 3000,
		A: 0.9, ASource: prefill.ASourceEngineTiming, Law: fallbackLaw()}
}

// With BelowFloor, the fallback stands in for TargetBelowFloor where V_P
// is a lower bound, flagged FallbackForTargetBelowFloor; off, or on a V_P
// that is not a bound, the refusal stands.
func TestRateForTTFT_FallbackStandsInBelowALowerBoundFloor(t *testing.T) {
	est := belowFloorEstimate()
	p, u := PrefillFromEstimate(est)
	require.Nil(t, u)
	fl := fallbackTestFleet(p)
	tg := TTFTTarget{Seconds: 2, Percentile: 0.9}
	ref, ok := RateForTTFT(fl, tg).(Unanswerable)
	require.True(t, ok)
	require.Equal(t, TargetBelowFloor, ref.Reason)

	fb, ok := FallbackFromEstimate(est, nil)
	require.True(t, ok)
	off := fl
	off.Fallback = &fb
	assert.Equal(t, RateForTTFT(fl, tg), RateForTTFT(off, tg), "off: the refusal stands")

	fb.BelowFloor = true
	on := fl
	on.Fallback = &fb
	a, ok := RateForTTFT(on, tg).(Answer)
	require.True(t, ok, "%+v", RateForTTFT(on, tg))
	assert.Greater(t, a.Value, 0.0)
	assert.True(t, a.HasFlag(TTFTFallback))
	assert.True(t, a.HasFlag(FallbackForTargetBelowFloor))

	exact := on
	exact.Prefill.VPLowerBound = false
	r, ok := RateForTTFT(exact, tg).(Unanswerable)
	require.True(t, ok, "a V_P that is no bound: the floor is a measurement, and stands")
	assert.Equal(t, TargetBelowFloor, r.Reason)
}

// A law short of its minute gate widens the band by sqrt(gate/minutes) in
// the log, and is flagged; a law at the gate keeps the band.
func TestFallbackFromEstimate_WidensAShortLawsBand(t *testing.T) {
	short := *fallbackLaw()
	short.Minutes, short.ShortOf = 10, prefill.MinTimingMinutes
	est := servedOnlyEstimate()
	est.Law = &short
	fb, ok := FallbackFromEstimate(est, nil)
	require.True(t, ok)
	want := math.Pow(TTFTFallbackBand.Factor, math.Sqrt(float64(prefill.MinTimingMinutes)/10))
	assert.InDelta(t, want, fb.band().Factor, 1e-12)
	assert.Contains(t, fb.Flags, FallbackLawShort)

	full, ok := FallbackFromEstimate(servedOnlyEstimate(), nil)
	require.True(t, ok)
	assert.InDelta(t, TTFTFallbackBand.Factor, full.band().Factor, 1e-12)
	assert.NotContains(t, full.Flags, FallbackLawShort)

	single := short
	single.SinglePrompt, single.S0Clamped = true, true
	est.Law = &single
	_, flags, ok := FallbackEstimate(est)
	require.True(t, ok)
	assert.Contains(t, flags, FallbackSinglePrompt)
	assert.Contains(t, flags, FallbackInterceptClamped)
}
