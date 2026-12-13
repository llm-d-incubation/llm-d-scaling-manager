package whatif

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nearFloorFleet is four prefill pods on a long prompt, whose p95 TTFT at
// no load sits near half a second: the shape of a 4,852-token bucket whose
// floor read just under a 0.5 s p95 target.
func nearFloorFleet() TTFTFleet {
	return TTFTFleet{Prefill: Prefill{VP: 12000, FixedLatency: 0.05, Replicas: 4, Imbalance: 1.5, PromptTokens: 2844, PromptCV: 1},
		FlowControl: FlowControl{State: FlowControlOff}}
}

// zeroLoadTTFT is fl's p95 TTFT at a rate so small that it is the floor.
func zeroLoadTTFT(t *testing.T, fl TTFTFleet) float64 {
	t.Helper()
	r := TTFTAt(fl, 1e-9, 0.95)
	v, ok := r.(TTFT)
	require.True(t, ok, "%#v", r)
	return v.Seconds
}

// A TTFT target over the prefill floor, but under the top of the floor's
// own band over V_P and f, is refused TargetNearFloor: it is at the floor
// for this prompt, and the rate that meets it is inside the floor's error.
// Above the band it is answered; under the floor it stays TargetBelowFloor.
func TestRateForTTFT_TargetAtThePrefillFloorIsNamed(t *testing.T) {
	fl := nearFloorFleet()
	floor := zeroLoadTTFT(t, fl)
	top := floor
	for _, c := range SensitivityFleets(fl) {
		top = max(top, zeroLoadTTFT(t, c))
	}
	require.Greater(t, top, floor*1.05, "the floor has a band above it")

	near := RateForTargetTTFT(fl, TTFTTarget{Seconds: floor + 0.3*(top-floor), Percentile: 0.95})
	u, ok := near.(Unanswerable)
	require.True(t, ok, "a target inside the floor's band is not answered as a rate: %#v", near)
	assert.Equal(t, TargetNearFloor, u.Reason)
	assert.Contains(t, u.Detail, "at the prefill TTFT floor for this prompt")
	require.NotNil(t, u.Band, "the floor's band")
	assert.InDelta(t, top, u.Band.Hi, top*1e-3)

	// Over the band, with room: an answer, as before.
	clear := RateForTargetTTFT(fl, TTFTTarget{Seconds: top + 2*(top-floor), Percentile: 0.95})
	_, ok = clear.(Answer)
	assert.True(t, ok, "a target clear of the band is answered: %#v", clear)

	// Under the floor: TargetBelowFloor, unchanged.
	below := RateForTargetTTFT(fl, TTFTTarget{Seconds: floor * 0.98, Percentile: 0.95})
	u, ok = below.(Unanswerable)
	require.True(t, ok, "%#v", below)
	assert.Equal(t, TargetBelowFloor, u.Reason)
}
