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
		assert.NotEqual(t, []Bound{BoundMeasuredSequences}, k.Basis.BoundBy, "%d replicas: the knee is the slots' own", n)
		r, ok := RateForTPOT(eveningDecode(n), RateQuery{Target: TPOTTarget{Seconds: 0.011}, Headroom: 1}).(Answer)
		require.True(t, ok)
		assert.Equal(t, []Bound{BoundMeasuredSequences}, r.Basis.BoundBy, "%d replicas", n)
		assert.Less(t, r.Value, eveningRate, "%d replicas", n)
	}

	none := func(n int) Decode {
		d := eveningDecode(n)
		d.Measured = MeasuredSequences{}
		return d
	}
	assert.Equal(t, 1, fewestMeeting(none, eveningRate, 0.011), "the control: no ceiling, one replica")
}

// The ceiling is the most measured times the band, in whole sequences
// where that is not under the most, the band's own figure otherwise, at
// least one; nothing without a measured most. A band under 1 reads as 1,
// so the ceiling is the most itself.
func TestMeasuredSequences_Ceiling(t *testing.T) {
	for _, c := range []struct {
		m    MeasuredSequences
		want float64
	}{
		{MeasuredSequences{Most: 8.8066, Band: 1.152}, 10},
		{MeasuredSequences{Most: 8.8066}, 8.8066},
		{MeasuredSequences{Most: 8.8066, Band: 0.5}, 8.8066},
		{MeasuredSequences{Most: 8, Band: 1.1}, 8.8},
		{MeasuredSequences{Most: 0.3, Band: 1.1}, 1},
		{MeasuredSequences{}, 0},
		{MeasuredSequences{Most: math.NaN(), Band: 2}, 0},
		{MeasuredSequences{Most: math.Inf(1), Band: 2}, 0},
	} {
		assert.Equal(t, c.want, c.m.Ceiling(), "%+v", c.m)
	}
}

// A band that is not a finite factor above 1 is read as missing in the
// class's edge band: NaN, zero or 0.9 from a bad table never wins as the
// narrowest. With every band missing the edge is the data itself.
func TestMeasuredSequencesBand_ABadBandIsMissing(t *testing.T) {
	tables := func(fallback, prior float64) {
		ob, op := DecodeFallbackBands, DecodeClassPriors
		DecodeFallbackBands = []FallbackBand{{Cell: "", Factor: fallback}}
		DecodeClassPriors = []DecodePrior{{Cell: "", Ratio: 3, Rate: FallbackBand{Factor: prior}}}
		t.Cleanup(func() { DecodeFallbackBands, DecodeClassPriors = ob, op })
	}
	for _, bad := range []float64{0, 0.9, 1, math.NaN(), math.Inf(1), -2} {
		tables(1.42, bad)
		assert.InDelta(t, 1.42, MeasuredSequencesBand("dense", nil).Factor, 0, "prior %v", bad)
		line := FallbackBand{Factor: bad}
		assert.InDelta(t, 1.42, MeasuredSequencesBand("dense", &line).Factor, 0, "line %v", bad)
		tables(bad, 1.91)
		assert.InDelta(t, 1.91, MeasuredSequencesBand("dense", nil).Factor, 0, "fallback %v", bad)
	}
	tables(math.NaN(), 0)
	line := FallbackBand{Factor: 0.5}
	b := MeasuredSequencesBand("dense", &line)
	assert.InDelta(t, 1.0, b.Factor, 0, "nothing calibrated: the edge at the data")
	assert.InDelta(t, 8.0, MeasuredSequences{Most: 8, Band: b.Factor}.Ceiling(), 0)
}

// The ceiling is never below what the fleet ran. A busiest cycle of 2.5
// sequences a replica on average; at the moe-ep prior's band,
// floor(2.5 x 1.152) = 2 would refuse that load past the edge. The edge
// stops at 2.88, the band's, not at 2.
func TestMeasuredSequences_TheCeilingIsNeverBelowWhatRan(t *testing.T) {
	m := MeasuredSequences{Most: 2.5, Band: 1.152}
	assert.InDelta(t, 2.88, m.Ceiling(), 1e-12, "2.5 x 1.152, not floor(2.88) = 2")
	for _, most := range []float64{1.2, 2.5, 3.3, 4.1, 5.05, 6.01, 8.807} {
		c := MeasuredSequences{Most: most, Band: 1.152}.Ceiling()
		assert.GreaterOrEqual(t, c, most, "most %.3g: ceiling %g under what ran", most, c)
	}
}

// The ceiling is never past the band. Most is a Little's-law mean, not a
// count a replica held: at 1.05 sequences a replica, ceil(1.05) = 2 read
// the line 1.9 times past what ran, where the moe-ep band allows 1.152,
// and no figure there was flagged PastMeasuredSequences. The edge is
// 1.05 x 1.152 = 1.21. Where the band reaches a whole count past Most, the
// whole count stands (10 at 8.807).
func TestMeasuredSequences_TheCeilingIsNeverPastTheBand(t *testing.T) {
	assert.InDelta(t, 1.05*1.152, MeasuredSequences{Most: 1.05, Band: 1.152}.Ceiling(), 1e-12, "not ceil(1.05) = 2")
	for _, most := range []float64{1.05, 1.2, 2.5, 3.3, 4.1, 5.05, 6.01, 8.807, 12.3} {
		for _, band := range []float64{1.152, 1.418, 1.91} {
			c := MeasuredSequences{Most: most, Band: band}.Ceiling()
			assert.LessOrEqual(t, c, most*band, "most %.3g band %g: ceiling %g past the band", most, band, c)
			assert.GreaterOrEqual(t, c, most, "most %.3g band %g: ceiling %g under what ran", most, band, c)
		}
	}
	assert.Equal(t, 10.0, MeasuredSequences{Most: 8.807, Band: 1.152}.Ceiling(), "the whole count where the band reaches it")
}

// A count whose sequences stay under the ceiling reads the same TPOT, to
// the bit: ten replicas at the evening rate run 2.4 sequences each. The knee
// does not move either, 1071 r/s, where the batch cap holds 256 sequences a
// replica: the ceiling is an edge of the data, not a knee. Only the rate a
// target allows stops at 63 r/s, where the ceiling holds 10.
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
	assert.InDelta(t, 1071.46, a.Basis.KneeRate, 0.01)
	r, ok := RateForTPOT(with, RateQuery{Target: TPOTTarget{Seconds: 0.011}, Headroom: 1}).(Answer)
	require.True(t, ok)
	assert.InDelta(t, 62.80, r.Value, 0.01)
	assert.Equal(t, []Bound{BoundMeasuredSequences}, r.Basis.BoundBy)
}

// eveningCeiling is the evening fleet's rate at the ceiling, ten replicas
// running ten sequences each (TestMeasuredSequences_UnderTheCeilingTheTPOTDoesNotMove).
const eveningCeiling = 62.80

// The ceiling is an edge of the data, not a knee: the operating-point
// headroom is not applied to it. At ten replicas and a headroom of 0.85 the
// rate a mean TPOT of 11 ms allows is the ceiling's own, 62.8 r/s, not
// 0.85 x 62.8 = 53.4; question 2's operating point is held there too, and
// priced. Scaled, the plan would sit under the busiest cycle measured
// (0.85 x 1.152 < 1), and the ceiling, read from the fleet's own cycles,
// would never rise.
func TestMeasuredSequences_TheCeilingIsNotScaledByHeadroom(t *testing.T) {
	d := eveningDecode(10)
	r, ok := RateForTPOT(d, RateQuery{Target: TPOTTarget{Seconds: 0.011}, Headroom: 0.85}).(Answer)
	require.True(t, ok)
	assert.InDelta(t, eveningCeiling, r.Value, 0.01)
	assert.Equal(t, []Bound{BoundMeasuredSequences}, r.Basis.BoundBy)

	slo := SLOAtReplicas(d, ReplicasQuery{Headroom: 0.85})
	op, ok := slo.Rate.(Answer)
	require.True(t, ok, "the operating point at the ceiling is carried: %+v", slo.Rate)
	assert.InDelta(t, eveningCeiling, op.Value, 0.01)
	assert.Equal(t, []Bound{BoundMeasuredSequences}, op.Basis.BoundBy)
	m, ok := slo.MeanTPOT.(Answer)
	require.True(t, ok)
	assert.NotContains(t, m.Flags, RefusedReason(Saturated))

	// The control: with no ceiling the headroom scales the slots' knee.
	d.Measured = MeasuredSequences{}
	r, ok = RateForTPOT(d, RateQuery{Target: TPOTTarget{Seconds: 0.011}, Headroom: 0.85}).(Answer)
	require.True(t, ok)
	assert.Greater(t, r.Value, eveningCeiling)
}

// fewestAtHeadroom is the fewest decode replicas, up to 20, whose rate at a
// mean TPOT of 11 ms and the default headroom, 0.85, reaches rate, and that
// carry it: the count a sizer reads off RateForTPOT.
func fewestAtHeadroom(build func(int) Decode, rate float64) int {
	const t, h = 0.011, 0.85
	for n := 1; n <= 20; n++ {
		d := build(n)
		r, ok := RateForTPOT(d, RateQuery{Target: TPOTTarget{Seconds: t}, Headroom: h}).(Answer)
		if ok && r.Value >= rate && !PastKnee(SLOAtReplicas(d, ReplicasQuery{Rate: rate}).Rate) {
			return n
		}
	}
	return 0
}

// A load at or under the most measured times the band per replica, on the
// fleet that ran it, is not sized past that fleet: the guard asks no more
// than the line does where the line is read inside the data. On the
// evening's 17:25 bucket ten replicas ran a mean TPOT of 9.6 ms against 11,
// and the planner asked eleven: 0.85 x the ceiling, 8.5 sequences a
// replica, sat under the 8.8 the busiest cycle ran. Here 58 r/s on ten
// replicas is 9.2 sequences each, under the ceiling's 10 and over 8.5.
func TestMeasuredSequences_AtTheMeasuredLoadTheGuardAsksNoMore(t *testing.T) {
	const rate = 58.0
	require.Greater(t, rate, 0.85*eveningCeiling)
	require.Less(t, rate, eveningCeiling)
	line := func(n int) Decode {
		d := eveningDecode(n)
		d.Measured = MeasuredSequences{}
		return d
	}
	assert.Equal(t, 10, fewestAtHeadroom(eveningDecode, rate), "the fleet that ran it")
	assert.LessOrEqual(t, fewestAtHeadroom(line, rate), 10, "the line alone meets the target there too")
}

// The short-prompt evening point stays guarded: at 15.68 r/s and a mean
// TPOT of 11 ms the sizer still needs at least three decode replicas, as
// before the headroom came off the ceiling; with no ceiling it reads one.
func TestMeasuredSequences_TheShortPromptPointStaysGuarded(t *testing.T) {
	assert.GreaterOrEqual(t, fewestAtHeadroom(eveningDecode, eveningRate), 3)
	none := func(n int) Decode {
		d := eveningDecode(n)
		d.Measured = MeasuredSequences{}
		return d
	}
	assert.Equal(t, 1, fewestAtHeadroom(none, eveningRate), "the control")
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
