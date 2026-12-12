package whatifapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// aggKneeOnly is an aggregated group on r's planner sized on the planner's
// decode knee alone (no TTFT, no TPOT priced), at headroom 0.85: the term
// the knee sets is the only one, so the count it sizes is the knee's.
func aggKneeOnly(r *stubResolver) (*dayQuestion, *dayGroup) {
	q := &dayQuestion{e: &inputsEntry{pricer: r}, sc: Scenario{Headroom: 0.85}, bound: FleetCounts{Decode: defaultSizeBound}, noTTFT: true}
	a := &aggGroup{pods: 1, kneeFrom: aggKneePlanner, fleets: map[int]Fleet{}, limits: map[aggLimitKey]whatif.Result{}}
	return q, &dayGroup{agg: a, limits: map[int]whatif.Result{}}
}

// The aggregated sizing holds the planner's decode knee as the planner's
// fleet limit and the plan's cap hold it (Fleet.DecodeHold, the rule the
// day plan's decode-alone sizing reads: heldDecodeLimit): at the band's safe
// edge, never at the point. A pod's knee is 12 r/s at its point and 8 r/s
// at its band's lower edge; at headroom 0.85 one pod holds 6.8 r/s, short
// of 9, and two hold 13.6. Read at the point, one pod held 10.2 r/s: one
// pod under the safe edge's 2.
func TestAggregatedSizingHoldsTheKneeAtItsSafeEdge(t *testing.T) {
	r := &stubResolver{noPrefillRole: true, decodeBand: &whatif.Interval{Lo: 8, Hi: 16}, decodeBandPerReplica: true}
	q, g := aggKneeOnly(r)
	db := &DayBucket{Actual: &FleetCounts{Decode: 1}}
	require.NoError(t, q.sizeAggBucket(t.Context(), g, db, 9))
	require.Equal(t, BucketSized, db.Status)
	require.NotNil(t, db.Needed)
	assert.Equal(t, 2, db.Needed.Decode, "6.8 r/s at 1 pod is short of 9; 13.6 r/s at 2 is not")
	require.NotNil(t, db.Limit)
	require.NotNil(t, db.Limit.Value)
	assert.InDelta(t, 13.6, *db.Limit.Value, 1e-9, "two pods' safe edge, 16 r/s, times 0.85")
	assert.Equal(t, DayVerdictUnder, db.Verdict, "the one pod it had holds 6.8 r/s")
}

// The planner's knee, read where the group was probed (kneeFrom planner),
// refused at the count priced holds no pods under any rate: the aggregated
// limit is that refusal, as the planner's fleet limit and the day plan's
// decode-alone sizing name it (heldDecodeLimit), not the TPOT term's 5 r/s
// a pod. Before, the refused knee's term was dropped and the pods were
// sized on TPOT alone.
func TestAggregatedSizingRefusesAPlannerKneeRefusedAtTheCount(t *testing.T) {
	r := &stubResolver{noPrefillRole: true, decodeKneeAs: pinnedB}
	q, g := aggKneeOnly(r)
	perPod := 5.0
	g.agg.tpot, g.agg.tpotUnit = true, &perPod
	for _, n := range []int{1, 3} {
		lim, err := q.aggLimit(g.agg, n, q.sc.Headroom)
		require.NoError(t, err)
		u, ok := lim.(whatif.Unanswerable)
		require.True(t, ok, "%d pods: the refused knee refuses the pods: %+v", n, lim)
		assert.Equal(t, whatif.PinnedDefaultB, u.Reason, "%d pods", n)
	}
}

// A knee whose safe edge is not known (its band reaches 0), with nothing
// served and always answer off, holds no pods under any rate: the planner's
// fleet limit refuses the fleet for it, and the aggregated limit is that
// refusal, not the point's 10.2 r/s a pod.
func TestAggregatedSizingRefusesAKneeHeldAtNothing(t *testing.T) {
	r := &stubResolver{noPrefillRole: true, decodeKneeAs: whatif.Answer{Value: 12, Band: &whatif.Interval{Lo: 0, Hi: 20}}}
	q, g := aggKneeOnly(r)
	lim, err := q.aggLimit(g.agg, 1, q.sc.Headroom)
	require.NoError(t, err)
	u, ok := lim.(whatif.Unanswerable)
	require.True(t, ok, "the knee held at nothing refuses the pods: %+v", lim)
	assert.Equal(t, whatif.NoCapacity, u.Reason)
}
