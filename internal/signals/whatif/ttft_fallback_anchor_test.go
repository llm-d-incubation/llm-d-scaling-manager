package whatif

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// anchoredFallbackFleet is the never-queued test fleet with its fallback,
// and the fallback's own p90 at rate, the operating point.
func anchoredFallbackFleet(t *testing.T, rate float64) (TTFTFleet, TTFT) {
	t.Helper()
	est := servedOnlyEstimate()
	est.VPServedPeak = 0 // no widening past the served peak in these tests
	p, _ := PrefillFromEstimate(est)
	fl := fallbackTestFleet(p)
	fb, ok := FallbackFromEstimate(est, nil)
	require.True(t, ok)
	fl.Fallback = &fb
	return fl, mustTTFT(t, TTFTAt(fl, rate, 0.9))
}

// A fleet measured at its operating point to meet the target is not limited
// below that point: anchored on the measurement, the rate answer, the
// figure and its band read one model. Without the anchor the rate is sized
// on the band's upper factor, 1.57 times the figure, and falls short of a
// rate the fleet was measured to serve within the target.
func TestRateForTTFT_FallbackAnchoredAtTheMeasuredPoint(t *testing.T) {
	fl, _ := anchoredFallbackFleet(t, 0)
	// The operating point near the fallback's knee, where the TTFT climbs.
	top, ok := RateForTTFT(fl.fallbackFleet(), TTFTTarget{Seconds: 1000, Percentile: 0.9}).(Answer)
	require.True(t, ok)
	rate := 0.9 * top.Value
	fl, at := anchoredFallbackFleet(t, rate)
	require.NotNil(t, at.Fallback)
	// Measured where the fallback priced it; the target a quarter above.
	tg := TTFTTarget{Seconds: 1.25 * at.Seconds, Percentile: 0.9}
	plain, ok := RateForTTFT(fl, tg).(Answer)
	require.True(t, ok)
	assert.Less(t, plain.Value, rate, "unanchored, the band's factor sizes under the measured point")

	a, ok := AnchorAt(fl.Prefill, rate, at, at.Seconds)
	require.True(t, ok)
	assert.InDelta(t, 1, a.Ratio, 1e-12)
	anchored := fl
	c := *fl.Fallback
	c.Anchor = &a
	anchored.Fallback = &c
	got, ok := RateForTTFT(anchored, tg).(Answer)
	require.True(t, ok)
	assert.True(t, got.HasFlag(FallbackAnchored), "%v", got.Flags)
	assert.True(t, got.HasFlag(TTFTFallback))
	assert.GreaterOrEqual(t, got.Value, rate, "the measured point meets the target")
	// The answer is where the figure times its upper side meets the target,
	// and the figure's own band says so at the rate.
	fig := mustTTFT(t, TTFTAt(anchored, got.Value, 0.9))
	assert.InDelta(t, tg.Seconds, fig.Fallback.Hi, 1e-6*tg.Seconds)
	require.NotNil(t, fig.Fallback.Anchor)
	// At the measured point the upper side is the measurement's.
	there := mustTTFT(t, TTFTAt(anchored, rate, 0.9))
	assert.InDelta(t, 1, there.Fallback.HiFactor, 1e-12)
	assert.Contains(t, there.Fallback.FallbackWords(), "held at x1.00 against the TTFT measured at the operating point")
	// Never above what the figure alone meets.
	central, ok := RateForTTFT(anchored.fallbackFleet(), tg).(Answer)
	require.True(t, ok)
	assert.LessOrEqual(t, got.Value, central.Value*(1+1e-9))
}

// The anchor's upper side, as a factor of the unheld figure: the
// measurement's ratio up to the measured work, back to the band's factor at
// twice the work; a measurement over the figure raises it, one under it
// lowers it (the figure is held down, figureScale).
func TestFallbackAnchor_UpperFactor(t *testing.T) {
	const rate = 0.5
	fl, at := anchoredFallbackFleet(t, rate)
	f := TTFTFallbackBand.Factor
	for _, c := range []struct {
		name           string
		ratio, x, want float64
	}{
		{"model reads high, at the point", 0.8, 1, 0.8},
		{"model reads high, under the point", 0.8, 0.5, 0.8},
		{"model reads high, halfway out", 0.8, 1.5, 0.8 + (f-0.8)/2},
		{"halfway out", 1, 1.5, 1 + (f-1)/2},
		{"twice the work", 1, 2, f},
		{"past twice", 1, 3, f},
		{"model reads low", 1.3, 1, 1.3},
		{"model reads lower than the band", 2, 3, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, ok := AnchorAt(fl.Prefill, rate, at, c.ratio*at.Seconds)
			require.True(t, ok)
			fb := *fl.Fallback
			fb.Anchor = &a
			assert.InDelta(t, c.want, fb.upperFactor(fl.Prefill, c.x*rate), 1e-9)
		})
	}
	// No anchor: the band's factor.
	assert.InDelta(t, f, fl.Fallback.upperFactor(fl.Prefill, rate), 1e-12)
	// An anchor needs a fallback figure and a positive measurement.
	_, ok := AnchorAt(fl.Prefill, rate, TTFT{Seconds: 1}, 1)
	assert.False(t, ok)
	_, ok = AnchorAt(fl.Prefill, rate, at, 0)
	assert.False(t, ok)
}

// A figure that reads high at the measured point is held to the
// measurement there: at the fleet's operating point the figure is what was
// measured, its upper side the figure; at twice the work it is its own
// again. A target at the measurement is met at the measured rate, where
// the unheld figure meets it only at a lower one (the fixed point: a plan
// at the SLO the running fleet measured asks for that fleet).
func TestRateForTTFT_AFigureThatReadsHighIsHeldToTheMeasurement(t *testing.T) {
	fl, _ := anchoredFallbackFleet(t, 0)
	top, ok := RateForTTFT(fl.fallbackFleet(), TTFTTarget{Seconds: 1000, Percentile: 0.9}).(Answer)
	require.True(t, ok)
	rate := 0.4 * top.Value
	fl, at := anchoredFallbackFleet(t, rate)
	measured := 0.7 * at.Seconds
	a, ok := AnchorAt(fl.Prefill, rate, at, measured)
	require.True(t, ok)
	anchored := fl
	c := *fl.Fallback
	c.Anchor = &a
	anchored.Fallback = &c

	there := mustTTFT(t, TTFTAt(anchored, rate, 0.9))
	assert.InDelta(t, measured, there.Seconds, 1e-9*measured, "held to the measurement at the point")
	assert.InDelta(t, 1, there.Fallback.HiFactor, 1e-9)
	assert.Contains(t, there.Flags, FallbackAnchored)
	far := mustTTFT(t, TTFTAt(anchored, 2*rate, 0.9))
	unheld := mustTTFT(t, TTFTAt(fl, 2*rate, 0.9))
	assert.InDelta(t, unheld.Seconds, far.Seconds, 1e-9*unheld.Seconds, "its own figure at twice the work")

	tg := TTFTTarget{Seconds: measured * (1 + 1e-9), Percentile: 0.9}
	got, ok := RateForTTFT(anchored, tg).(Answer)
	require.True(t, ok, "%v", RateForTTFT(anchored, tg))
	assert.True(t, got.HasFlag(FallbackAnchored), "%v", got.Flags)
	assert.InDelta(t, rate, got.Value, 1e-6*rate, "the measured rate meets the measured TTFT")
	// The unheld figure meets it only at a lower rate, or, where its floor
	// already reads over the measurement, at none.
	switch plain := RateForTTFT(fl.fallbackFleet(), tg).(type) {
	case Answer:
		assert.Less(t, plain.Value, 0.95*rate, "the unheld figure meets it only lower")
	case Unanswerable:
		assert.Equal(t, TargetBelowFloor, plain.Reason, "the unheld figure meets it at no rate: %s", plain.Detail)
	default:
		t.Fatalf("the unheld figure: %#v", plain)
	}
}
