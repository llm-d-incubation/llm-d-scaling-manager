package whatifapi

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// stubDayNoTPOT is stubDay with no TPOT asked: decode, alone where prefill
// is not priced, is sized on its knee times headroom.
func stubDayNoTPOT(t *testing.T, r *stubResolver, rate float64) *DayPlanResponse {
	t.Helper()
	res, err := r.Resolve(t.Context(), InputsRequest{})
	require.NoError(t, err)
	t0 := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	for i := range 20 {
		res.Series = append(res.Series, SeriesSample{At: t0.Add(time.Duration(i) * 15 * time.Second), Rate: rate, RateKnown: true,
			Prefill: 1, Decode: 1})
	}
	p, err := DayPlan(t.Context(), res, DayPlanRequest{SLO: &SLORequest{TPOT: &Objective{Statistic: statisticNone}}}, "schema-v3")
	require.NoError(t, err)
	require.Len(t, p.Buckets, 1)
	return p
}

// Decode alone with no TPOT is sized on its knee as the planner's fleet
// limit and the plan's cap hold it (Fleet.DecodeHold), times headroom: at
// the band's safe edge, never at the point. Here a replica's knee is 12 r/s
// at its point and 8 r/s at its band's lower edge; at headroom 0.85 one
// replica holds 6.8 r/s, short of 9, and two hold 13.6 (16 times 0.85). Read
// at the point, one replica held 10.2 r/s: one pod under the safe edge's 2.
func TestDayPlanDecodeAloneIsSizedAtTheKneesSafeEdge(t *testing.T) {
	r := &stubResolver{refusePrefill: true, decodeBand: &whatif.Interval{Lo: 8, Hi: 16}, decodeBandPerReplica: true}
	p := stubDayNoTPOT(t, r, 9)
	b := p.Buckets[0]
	require.Equal(t, BucketSized, b.Status)
	assert.Equal(t, ScopeDecodeOnly, b.Scope)
	require.NotNil(t, b.Needed)
	assert.Equal(t, 2, b.Needed.Decode, "6.8 r/s at 1 replica is short of 9; 13.6 r/s at 2 is not")
	require.NotNil(t, b.Limit)
	require.NotNil(t, b.Limit.Value)
	assert.InDelta(t, 13.6, *b.Limit.Value, 1e-9, "two replicas' safe edge, 16 r/s, times 0.85")
}

// A knee whose safe edge is not known (its band reaches 0) is held as the
// planner's fleet limit holds it: as a refused knee answered at the rate
// served, at that answer's safe edge, the rate served over the factor
// squared; with nothing served and always answer off, refused. Read at its
// point (12 r/s), one replica was sized in both cases.
func TestDayPlanDecodeAloneHoldsAKneeWithNoKnownEdge(t *testing.T) {
	unknownEdge := whatif.Answer{Value: 12, Band: &whatif.Interval{Lo: 0, Hi: 20}}
	f2 := whatif.AlwaysAnswerFactor * whatif.AlwaysAnswerFactor

	t.Run("held at the rate served", func(t *testing.T) {
		// Held at 10 r/s, 8.5 at headroom 0.85: short of 9 at every count
		// (the stub's hold does not grow with the replicas).
		r := &stubResolver{refusePrefill: true, decodeKneeAs: unknownEdge, decodeServed: 10 * f2}
		b := stubDayNoTPOT(t, r, 9).Buckets[0]
		assert.Equal(t, BucketUnmet, b.Status, "no count holds 9 r/s")
		assert.Nil(t, b.Needed)
		require.NotNil(t, b.Unmet)
		assert.Equal(t, ReasonReplicaBound, b.Unmet.Reason)
	})

	t.Run("refused with nothing served", func(t *testing.T) {
		r := &stubResolver{refusePrefill: true, decodeKneeAs: unknownEdge}
		p := stubDayNoTPOT(t, r, 9)
		b := p.Buckets[0]
		require.NotNil(t, b.Needed)
		assert.Equal(t, defaultSizeBound, b.Needed.Decode, "nothing bounds the pods: the largest count searched")
		assert.Contains(t, b.Flags, string(whatif.NothingKnown))
		var got []string
		for _, x := range p.Refused {
			if x.Term == termDecodeKnee {
				got = append(got, x.Reason)
			}
		}
		assert.Equal(t, []string{string(whatif.NoCapacity)}, got, "the knee's refusal, as the planner's fleet limit refuses it")
	})
}
