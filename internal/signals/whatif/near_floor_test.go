package whatif

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// nearFloorDecode is one replica of a production P/D decode's nearly flat
// line, 14.8 ms + 7.9 ms x k, read below the band to its intercept, its
// own error lineError seconds.
func nearFloorDecode(lineError float64) Decode {
	return Decode{Line: itl.Model{A: 0.0079, B: 0.0148}, Band: FillBand{Lo: 0.15, Hi: 0.8}, Tier: TierPinnedB,
		CapacityTokens: 6e6, KVPerRequest: 20000, OutputTokens: 400, ReplicaCap: 256, Replicas: 1,
		BelowBand: BelowBand{Read: true, LeastITL: 0.0145}, FloorError: lineError}
}

// A target within the line's own error of its floor is refused: inverted
// there, the line answers a fill inside its error. Read with no error, the
// same target prices a replica at a small share of its cache, which is what
// sized a fleet that met 15 ms at 11 decode replicas at 86-93.
func TestRateForTPOT_RefusesATargetWithinTheLinesErrorOfTheFloor(t *testing.T) {
	q := RateQuery{Target: TPOTTarget{Seconds: 0.015}, Headroom: 1}
	a, ok := RateForTPOT(nearFloorDecode(0), q).(Answer)
	require.True(t, ok, "premise: with no error read, 15 ms is priced")
	assert.Less(t, a.Basis.Fill, 0.05, "premise: at a fill of a few percent")

	u, ok := RateForTPOT(nearFloorDecode(0.0012), q).(Unanswerable)
	require.True(t, ok, "15 ms clears the 14.8 ms floor by 0.2 ms, within the 1.2 ms error")
	assert.Equal(t, TargetNearFloor, u.Reason)
	assert.Contains(t, u.Detail, "within the line's own error")

	_, ok = RateForTPOT(nearFloorDecode(0.0012), RateQuery{Target: TPOTTarget{Seconds: 0.02}, Headroom: 1}).(Answer)
	assert.True(t, ok, "20 ms clears it by 5.2 ms: priced")
}

// The margin is the error times R_q at the floor: a percentile target's
// floor is the mean's times the ratio, and so is the error it must clear.
func TestRateForTPOT_TheNearFloorMarginScalesWithTheRatio(t *testing.T) {
	d := nearFloorDecode(0.001)
	r := TPOTTarget{Seconds: 0.0148*1.5 + 0.0012, Percentile: 0.9, Ratio: TPOTRatio{Value: 1.5, Assumed: true}}
	u, ok := RateForTPOT(d, RateQuery{Target: r, Headroom: 1}).(Unanswerable)
	require.True(t, ok, "1.2 ms over a floor of 22.2 ms, under the error of 1.5 ms at R_q 1.5")
	assert.Equal(t, TargetNearFloor, u.Reason)
	r.Seconds = 0.0148*1.5 + 0.002
	_, ok = RateForTPOT(d, RateQuery{Target: r, Headroom: 1}).(Answer)
	assert.True(t, ok, "2 ms over it clears 1.5 ms")
}

// TargetNearFloor is one of the package's reasons.
func TestReasons_ListTargetNearFloor(t *testing.T) {
	assert.Contains(t, Reasons(), TargetNearFloor)
}
