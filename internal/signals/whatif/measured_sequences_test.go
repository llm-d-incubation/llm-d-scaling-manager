package whatif

import (
	"math"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// eveningDecode is the decode a GLM-5.3 P/D fleet's evening window priced,
// as the planner built it (2026-12-13, 17:13-18:31Z, ten replicas running):
// the moe-ep class prior through the floor read below the band, every
// reading below the band, a request holding 20.6k tokens of a replica's
// 31.6M at 202 output tokens. The busiest cycle ran 8.81 sequences a
// replica on average; the prior's rate band is 1.152.
func eveningDecode(replicas int) Decode {
	return Decode{
		Line: itl.Model{A: 0.025168866319817847, B: 0.0076385026767277235}, Band: FillBand{Lo: 0.15, Hi: 0.8},
		CapacityTokens: 3.1616736e7, KVPerRequest: 20557.687, OutputTokens: 202, ReplicaCap: 256,
		Replicas: replicas, Tier: TierFallback,
		BelowBand: BelowBand{Read: true, LeastITL: 0.007882400689080984, LeastSequences: 0.549, MostSequences: 4.008},
		Measured:  MeasuredSequences{Most: 8.8066, Band: 1.152},
	}
}

// eveningRate is the rate the live point was sized at, r/s over the fleet.
const eveningRate = 15.68

// meets reports whether d's replicas hold a mean TPOT target t at rate:
// the rate is carried (not past the knee), the mean TPOT there is at or
// under t, and the rate the target allows at headroom 1 reaches rate.
func meets(d Decode, rate, t float64) bool {
	slo := SLOAtReplicas(d, ReplicasQuery{Rate: rate})
	m, ok := slo.MeanTPOT.(Answer)
	if !ok || PastKnee(slo.Rate) || m.Value > t {
		return false
	}
	r, ok := RateForTPOT(d, RateQuery{Target: TPOTTarget{Seconds: t}, Headroom: 1}).(Answer)
	return ok && r.Value >= rate
}

// fewestMeeting is the fewest decode replicas, up to 20, that meet t at rate.
func fewestMeeting(build func(int) Decode, rate, t float64) int {
	for n := 1; n <= 20; n++ {
		if meets(build(n), rate, t) {
			return n
		}
	}
	return 0
}

// The evening mix at 15.68 r/s and a mean TPOT of 11 ms: one replica would
// run 25 sequences, three times the most measured, and two 12, past the
// most times the prior's band (10). The fewest that meet the target are 3.
// With no ceiling (the zero MeasuredSequences, as before the fix) one
// replica is priced as meeting it, at a TPOT 2% over the floor.
func TestMeasuredSequences_TheEveningMixNeedsThreeDecode(t *testing.T) {
	assert.Equal(t, 3, fewestMeeting(eveningDecode, eveningRate, 0.011))

	for _, n := range []int{1, 2} {
		slo := SLOAtReplicas(eveningDecode(n), ReplicasQuery{Rate: eveningRate})
		assert.True(t, PastKnee(slo.Rate), "%d replicas: past the measured sequences", n)
		k, ok := slo.KneeRate.(Answer)
		require.True(t, ok)
		assert.Equal(t, []Bound{BoundMeasuredSequences}, k.Basis.BoundBy, "%d replicas", n)
		assert.Contains(t, k.Flags, BelowFittedBand)
	}

	none := func(n int) Decode {
		d := eveningDecode(n)
		d.Measured = MeasuredSequences{}
		return d
	}
	assert.Equal(t, 1, fewestMeeting(none, eveningRate, 0.011), "the control: no ceiling, one replica")
}

// The ceiling is the most measured times the band, in whole sequences, at
// least one; nothing without a measured most. A band under 1 reads as 1.
func TestMeasuredSequences_Ceiling(t *testing.T) {
	for _, c := range []struct {
		m    MeasuredSequences
		want float64
	}{
		{MeasuredSequences{Most: 8.8066, Band: 1.152}, 10},
		{MeasuredSequences{Most: 8.8066}, 8},
		{MeasuredSequences{Most: 8.8066, Band: 0.5}, 8},
		{MeasuredSequences{Most: 0.3, Band: 1.1}, 1},
		{MeasuredSequences{}, 0},
		{MeasuredSequences{Most: math.NaN(), Band: 2}, 0},
		{MeasuredSequences{Most: math.Inf(1), Band: 2}, 0},
	} {
		assert.Equal(t, c.want, c.m.Ceiling(), "%+v", c.m)
	}
}

// A count whose sequences stay under the ceiling reads the same TPOT, to
// the bit: ten replicas at the evening rate run 2.4 sequences each. Only
// the knee moves, from 1071 r/s, where the batch cap holds 256 sequences a
// replica, to 63 r/s, where the ceiling holds 10.
func TestMeasuredSequences_UnderTheCeilingTheTPOTDoesNotMove(t *testing.T) {
	with, without := eveningDecode(10), eveningDecode(10)
	without.Measured = MeasuredSequences{}
	a, ok := SLOAtReplicas(with, ReplicasQuery{Rate: eveningRate}).MeanTPOT.(Answer)
	require.True(t, ok)
	b, ok := SLOAtReplicas(without, ReplicasQuery{Rate: eveningRate}).MeanTPOT.(Answer)
	require.True(t, ok)
	assert.Equal(t, b.Value, a.Value)
	assert.Equal(t, b.Flags, a.Flags)
	assert.Equal(t, b.Basis.Fill, a.Basis.Fill)
	assert.InDelta(t, 1071.46, b.Basis.KneeRate, 0.01)
	assert.InDelta(t, 62.80, a.Basis.KneeRate, 0.01)
}

// At fewer replicas than the fleet that read the floor (ten), the floor no
// longer holds the TPOT flat: each count reads its own figure, above the
// floor and rising as the count falls, not flagged AtTPOTFloor. At ten and
// more it is held to the floor, flagged, as before. With the fleet unknown
// (0) every count is held to the floor, as before the fix.
func TestFleetScale_TheFloorHoldsOnlyAtTheMeasuredFleet(t *testing.T) {
	at := func(n, fleet int) Answer {
		d := eveningDecode(n)
		d.Measured = MeasuredSequences{}
		d.BelowBand.Replicas = fleet
		a, ok := SLOAtReplicas(d, ReplicasQuery{Rate: eveningRate}).MeanTPOT.(Answer)
		require.True(t, ok, "%d replicas", n)
		return a
	}
	floor := at(10, 10)
	assert.InDelta(t, 0.007882400689080984, floor.Value, 1e-12, "ten replicas: the floor")
	assert.Contains(t, floor.Flags, AtTPOTFloor)
	assert.Equal(t, floor.Value, at(12, 10).Value, "more replicas: the floor")
	prev := floor.Value
	for n := 9; n >= 2; n-- {
		a := at(n, 10)
		assert.Greater(t, a.Value, prev, "%d replicas read above %d's", n, n+1)
		assert.NotContains(t, a.Flags, AtTPOTFloor, "%d replicas", n)
		prev = a.Value
		old := at(n, 0)
		assert.Equal(t, floor.Value, old.Value, "the control: fleet unknown, %d replicas held to the floor", n)
		assert.True(t, slices.Contains(old.Flags, AtTPOTFloor), "the control: %d replicas flagged", n)
	}
}

// The scale passes through the figure the measured fleet is held to: at
// the fleet's own fill it is the floor over the line there.
func TestFleetScale_ThroughTheMeasuredFigure(t *testing.T) {
	d := eveningDecode(5)
	d.BelowBand.Replicas = 10
	seen := 0.003
	s, ok := d.fleetScale(seen)
	require.True(t, ok)
	assert.InDelta(t, d.BelowBand.LeastITL/d.itlAt(seen/2), s, 1e-12)
	_, ok = eveningDecode(10).fleetScale(seen)
	assert.False(t, ok, "fleet unknown")
	d.Replicas = 10
	_, ok = d.fleetScale(seen)
	assert.False(t, ok, "at the fleet")
}
