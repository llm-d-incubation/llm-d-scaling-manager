package whatifapi

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A price point judges its rate against decode's knee as the plan sizes
// decode by it (underHeldKnee): its safe edge, never the point it shows.
// One replica's knee is 12 r/s at its point and 8 r/s at its band's lower
// edge; at 9 r/s, past the edge and under the point, no TPOT is met (no
// steady state), and the point is still shown as the knee. Read at the
// point, 9 r/s met it: the plan was judged against a knee less
// conservative than the one it was sized at.
func TestPricePointJudgesTheKneeAtItsSafeEdge(t *testing.T) {
	r := &stubResolver{refusePrefill: true, decodeBand: &whatif.Interval{Lo: 8, Hi: 16}, decodeBandPerReplica: true}
	res, err := r.Resolve(t.Context(), InputsRequest{})
	require.NoError(t, err)
	t0 := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	for i := range 20 {
		res.Series = append(res.Series, SeriesSample{At: t0.Add(time.Duration(i) * 15 * time.Second), Rate: 9, RateKnown: true,
			Prefill: 1, Decode: 1})
	}
	p, err := DayPlan(t.Context(), res, DayPlanRequest{SLO: &SLORequest{TPOT: &Objective{Statistic: statisticNone}}, KeepSizing: true}, "schema-v3")
	require.NoError(t, err)
	require.Len(t, p.Buckets, 1)
	for _, c := range []struct {
		decode int
		meets  bool
	}{{1, false}, {2, true}} {
		pt, ok, err := p.PriceAt(t.Context(), p.Buckets[0].Start, FleetCounts{Decode: c.decode}, PriceAtSized)
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, c.meets, pt.MeetsTPOT, "%d decode at 9 r/s: safe edge %d r/s", c.decode, 8*c.decode)
		assert.Equal(t, c.meets, pt.MeetsTPOTBand, "%d decode", c.decode)
		require.NotNil(t, pt.DecodeKnee.Value)
		assert.InDelta(t, 12*float64(c.decode), *pt.DecodeKnee.Value, 1e-9, "the knee shown is its point")
	}
}

// The aggregated price point judges the planner's knee as aggLimitOf sizes
// on it: at its safe edge (underHeldKnee). One pod's knee is 12 r/s at its
// point and 8 at its band's lower edge: at 9 r/s it is past it.
func TestAggregatedPricePointJudgesTheKneeAtItsSafeEdge(t *testing.T) {
	r := &stubResolver{noPrefillRole: true, decodeBand: &whatif.Interval{Lo: 8, Hi: 16}, decodeBandPerReplica: true}
	q, g := aggKneeOnly(r)
	s := &daySizing{q: q}
	for _, c := range []struct {
		pods  int
		meets bool
	}{{1, false}, {2, true}} {
		pt, err := s.priceAgg(t.Context(), g.agg, BucketPoint{Fleet: FleetCounts{Decode: c.pods}, Rate: 9}, 9)
		require.NoError(t, err)
		assert.Equal(t, c.meets, pt.MeetsTPOT, "%d pods at 9 r/s: safe edge %d r/s", c.pods, 8*c.pods)
		require.NotNil(t, pt.DecodeKnee.Value)
		assert.InDelta(t, 12*float64(c.pods), *pt.DecodeKnee.Value, 1e-9, "the knee shown is its point")
	}
}
