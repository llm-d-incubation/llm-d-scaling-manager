package slo

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The controller prices the TTFT target on the planner's shared rule: a
// target over the prefill floor, but under the top of the floor's band
// over V_P and f, is at the prefill TTFT floor for the prompt. It publishes
// target-near-floor and reads the target as missed at any rate, never a
// rate the floor's error decides.
func TestTTFT_TargetAtThePrefillFloorIsNearFloor(t *testing.T) {
	in := ttftInputsAt(1, 0)
	in.decode = testDecode()
	fl, _ := ttftFleet(in, in.pods)
	q := ttftTarget.Percentile
	floor := whatif.TTFTAt(fl, 1e-9, q).(whatif.TTFT).Seconds
	top := floor
	for _, c := range whatif.SensitivityFleets(fl) {
		top = math.Max(top, whatif.TTFTAt(c, 1e-9, q).(whatif.TTFT).Seconds)
	}
	require.Greater(t, top, floor, "the floor has a band above it")

	near := priceTTFT(in, 1e-3, whatif.TTFTTarget{Seconds: floor + 0.5*(top-floor), Percentile: q})
	assert.Equal(t, constants.SLOTTFTReasonTargetNearFloor, near.reason)
	assert.Nil(t, near.rate, "no rate inside the floor's error")
	assert.True(t, near.unmet, "missed at any rate")

	clear := priceTTFT(in, 1e-3, whatif.TTFTTarget{Seconds: top + 2*(top-floor), Percentile: q})
	assert.NotEqual(t, constants.SLOTTFTReasonTargetNearFloor, clear.reason)
	assert.NotNil(t, clear.rate, "a target clear of the band is priced")
}
