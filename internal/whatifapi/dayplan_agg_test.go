package whatifapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// aggDayEntry is a fleet with no prefill role over n cycles of the
// synthetic aggregated fleet (aggCycles: four pods, its rate stepping
// through eleven levels), on the stub's planner, which prices a decode
// line and knee at any count.
func aggDayEntry(t *testing.T, n int) *inputsEntry {
	t.Helper()
	// The synthetic fleet is drawn from the aggregated model's own forms:
	// its chunked form is off for it (aggChunkedDefault).
	saved := aggChunkedDefault
	aggChunkedDefault = false
	t.Cleanup(func() { aggChunkedDefault = saved })
	r := &stubResolver{noPrefillRole: true, pinnedLine: true}
	under := func(k int) (float64, float64) { x := 280 * 0.6 * (0.25 + 0.75*float64(k%11)/10); return x, x }
	s, l, c := aggCycles(t, n, btT0.Add(-time.Duration(n)*btCycle), under)
	e := btEntry(t, r, "agg", s, l, btConfig("H100"))
	e.mixture, e.doc.Source.Cycle = c, 0
	require.Nil(t, e.doc.Fleet.Prefill)
	return e
}

// aggPlanOf plans e as POST /v1/dayplan does, keeping its sizing.
func aggPlanOf(t *testing.T, e *inputsEntry, req DayPlanRequest) *DayPlanResponse {
	t.Helper()
	req.KeepSizing = true
	q, err := dayQuestionOf(e, req)
	require.NoError(t, err)
	out, err := q.plan(context.Background())
	require.NoError(t, err)
	return out
}

// aggSLO is a TTFT p90 and a TPOT mean target the synthetic fleet meets at
// some counts and misses at others.
var aggSLO = &SLORequest{TTFT: &Objective{Statistic: "p90", Target: ptr(2.0)}, TPOT: &Objective{Statistic: statisticMean, Target: ptr(0.03)}}

// A fleet with no prefill role is sized, not refused: every sized bucket's
// need is the pods' count alone (no prefill counted), labelled aggregated
// and provisional, and it is the fewest pods whose limit reaches the
// bucket's rate: priced again with the group that sized it, that count
// meets the plan's own limit and one pod fewer misses it; and a count is
// priced by splitting the bucket's rate over its pods (checkAggSplit).
func TestDayPlan_AggregatedSizesThePods(t *testing.T) {
	out := aggPlanOf(t, aggDayEntry(t, 3000), DayPlanRequest{SLO: aggSLO})
	require.NotNil(t, out.Aggregated)
	assert.Equal(t, AggregatedRoleBoth, out.Aggregated.Role)
	assert.True(t, out.Aggregated.Provisional)
	t.Logf("TTFT: %s; TPOT: %s; knee: %s", out.Aggregated.TTFT, out.Aggregated.TPOT, out.Aggregated.Knee)
	assert.Contains(t, joinNotes(out.Notes), "PROVISIONAL")
	assert.Contains(t, out.Aggregated.TTFT, TTFTModelAggLabel, "the aggregated TTFT model prices the synthetic fleet")
	sized := 0
	for _, b := range out.Buckets {
		if b.Status != BucketSized {
			continue
		}
		sized++
		require.NotNil(t, b.Needed)
		assert.Nil(t, b.Needed.Prefill, "no prefill is counted on a fleet with no prefill role")
		assert.Contains(t, b.Flags, FlagAggregatedFleet)
		require.NotNil(t, b.Limit.Value)
		assert.GreaterOrEqual(t, *b.Limit.Value, *b.SizedRate*(1-reachTolerance))
		n := b.Needed.Decode
		at, ok, err := out.PriceAt(context.Background(), b.Start, FleetCounts{Decode: n}, PriceAtSized)
		require.NoError(t, err)
		require.True(t, ok)
		assert.True(t, at.Aggregated && at.DecodeOnly)
		assert.True(t, at.MeetsLimit, "%s: %d pods meet their own limit", b.Start, n)
		if n > 1 {
			less, _, err := out.PriceAt(context.Background(), b.Start, FleetCounts{Decode: n - 1}, PriceAtSized)
			require.NoError(t, err)
			assert.False(t, less.MeetsLimit, "%s: %d pods sized, %d meet the limit too", b.Start, n, n-1)
		}
	}
	require.Positive(t, sized, "a bucket was sized: %v", out.Refused)
	require.NotNil(t, out.Summary.PeakNeeded)
	assert.Nil(t, out.Summary.PeakNeeded.Prefill)
	checkAggSplit(t, out)
}

// joinNotes is notes in one string.
func joinNotes(notes []string) string {
	b, _ := json.Marshal(notes)
	return string(b)
}

// checkAggSplit checks that a count is priced by splitting the bucket's
// rate over its pods: at twice the pods each takes half the rate, so its
// TPOT and TTFT are no higher, and its limit is higher.
func checkAggSplit(t *testing.T, out *DayPlanResponse) {
	t.Helper()
	var b *DayBucket
	for i := range out.Buckets {
		if x := &out.Buckets[i]; x.Status == BucketSized && (b == nil || *x.SizedRate > *b.SizedRate) {
			b = x
		}
	}
	require.NotNil(t, b)
	price := func(n int) BucketPoint {
		pt, ok, err := out.PriceAt(context.Background(), b.Start, FleetCounts{Decode: n}, PriceAtSized)
		require.NoError(t, err)
		require.True(t, ok)
		return pt
	}
	one, two := price(b.Actual.Decode), price(2*b.Actual.Decode)
	require.NotNil(t, one.TPOT.Value, "%+v", one.TPOT.Refused)
	require.NotNil(t, two.TPOT.Value)
	assert.LessOrEqual(t, *two.TPOT.Value, *one.TPOT.Value)
	require.NotNil(t, one.Limit.Value)
	require.NotNil(t, two.Limit.Value)
	assert.Greater(t, *two.Limit.Value, *one.Limit.Value)
	if one.TTFT != nil && one.TTFT.Value != nil && two.TTFT.Value != nil {
		assert.LessOrEqual(t, *two.TTFT.Value, *one.TTFT.Value)
	}
}

// Where the aggregated TTFT model does not price (here: a decode variant
// alone, by its class), the pods are sized on TPOT and the knee alone: the
// TTFT term is refused once, naming why, every sized need is a lower bound,
// and its verdict judges that half alone. Nothing is dropped silently.
func TestDayPlan_DecodeOnlyPricesTheTPOTHalf(t *testing.T) {
	e := aggDayEntry(t, 480)
	sig := signalsOfFleet(&e.doc)
	sig.DecodeRole = "decode"
	e.doc.ClassSignals = &sig
	out := aggPlanOf(t, e, DayPlanRequest{SLO: aggSLO})
	require.NotNil(t, out.Aggregated)
	assert.Equal(t, AggregatedRoleDecodeOnly, out.Aggregated.Role)
	var ttft *DayRefusal
	for i := range out.Refused {
		if out.Refused[i].Term == termTTFT {
			ttft = &out.Refused[i]
		}
	}
	require.NotNil(t, ttft, "the TTFT term is refused: %+v", out.Refused)
	assert.Equal(t, ReasonDecodeOnlyFleet, ttft.Reason)
	assert.Positive(t, ttft.Buckets)
	sized := 0
	for _, b := range out.Buckets {
		if b.Status != BucketSized {
			continue
		}
		sized++
		assert.True(t, b.Needed.AtLeast, "a need priced without its TTFT is a lower bound")
		assert.Contains(t, b.Flags, FlagTTFTNotPriced)
		assert.Equal(t, ScopeDecodeOnly, b.Scope)
	}
	require.Positive(t, sized)
}

// POST /v1/size on a fleet with no prefill role answers the pods' count: the
// fewest whose aggregated limit reaches the rate, one fewer short of it, no
// prefill counted and no plan (POST /v1/plan prices a P/D fleet).
func TestSize_AggregatedSizesThePods(t *testing.T) {
	e := aggDayEntry(t, 480)
	req := SizeRequest{Traffic: &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: ptr(120.0)}}}, SLO: aggSLO}
	sc, err := scenarioOf(&e.doc, req.planAt(FleetCounts{Prefill: 1, Decode: 1}))
	require.NoError(t, err)
	k, err := sc.knobs()
	require.NoError(t, err)
	out, err := sizeAggregatedOf(context.Background(), e, sc, k, FleetCounts{Prefill: defaultSizeBound, Decode: defaultSizeBound}, 1)
	require.NoError(t, err)
	require.NotNil(t, out.Aggregated)
	require.NotNil(t, out.Answer, "%+v", out.Unmet)
	a := out.Answer
	assert.Zero(t, a.Fleet.Prefill)
	require.Positive(t, a.Fleet.Decode)
	require.NotNil(t, a.Limit.Value)
	assert.GreaterOrEqual(t, *a.Limit.Value, 120*(1-reachTolerance))
	if a.Fleet.Decode > 1 {
		require.NotNil(t, a.FewerDecode)
		require.NotNil(t, a.FewerDecode.Limit.Value)
		assert.Less(t, *a.FewerDecode.Limit.Value, 120.0)
	}
	require.NotNil(t, a.WithSpare)
	assert.Equal(t, FleetCounts{Decode: a.Fleet.Decode + 1}, a.WithSpare.Fleet, "a spare pod, no prefill")
	b, err := json.Marshal(out)
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(b, &raw))
	ans := raw["answer"].(map[string]any)
	assert.NotContains(t, ans, "plan", "no plan on a fleet with no prefill role")
}

// A plan of a fleet with no prefill role at a day plan's bucket
// (traffic.mix.bucket) prices the pods as that day plan priced the bucket:
// at its Needed pods and sized rate, the aggregated limit is the day plan's
// own, and at the pods that ran, its hadLimit. On the parent the plan read
// the whole window's step, at the pods the models were fitted at, and
// matched no bucket's limit.
func TestPlan_AggregatedAtABucketPricesTheDayPlansLimit(t *testing.T) {
	e := aggDayEntry(t, 3000)
	out := aggPlanOf(t, e, DayPlanRequest{SLO: aggSLO})
	step := (time.Duration(out.Step) * time.Second).String()
	one, checked := 1, 0
	for _, b := range out.Buckets {
		if b.Status != BucketSized || checked == 5 {
			continue
		}
		checked++
		at := b.Start
		limitAt := func(n int) *float64 {
			sc, err := scenarioOf(&e.doc, PlanRequest{Fleet: &FleetKnob{Decode: ptrInt(n), Prefill: &one},
				Traffic: &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: ptr(*b.SizedRate)}}, Mix: &Mix{Bucket: &at, Step: step}}, SLO: aggSLO})
			require.NoError(t, err)
			p, err := planAggregatedOf(e, sc)
			require.NoError(t, err)
			require.NotNil(t, p)
			return p.Limit.Value
		}
		require.NotNil(t, b.Limit.Value)
		got := limitAt(b.Needed.Decode)
		require.NotNil(t, got, "%s", at)
		assert.InDelta(t, *b.Limit.Value, *got, 1e-9, "%s: the limit at Needed %d", at, b.Needed.Decode)
		if b.HadLimit != nil && b.HadLimit.Value != nil {
			had := limitAt(b.Actual.Decode)
			require.NotNil(t, had, "%s", at)
			assert.InDelta(t, *b.HadLimit.Value, *had, 1e-9, "%s: the limit at the %d pods that ran", at, b.Actual.Decode)
		}
	}
	require.Positive(t, checked, "a bucket was sized: %v", out.Refused)
}

// POST /v1/plan of a fleet with no prefill role carries its pods priced on
// the aggregated models beside the planner's own figures: the limit at the
// SLO and headroom, and the latency at the rate. A P/D fleet's plan carries
// none (the negative control).
func TestPlan_AggregatedFigures(t *testing.T) {
	e := aggDayEntry(t, 480)
	one := 1
	sc, err := scenarioOf(&e.doc, PlanRequest{Fleet: &FleetKnob{Decode: ptrInt(4), Prefill: &one},
		Traffic: &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: ptr(100.0)}}}, SLO: aggSLO})
	require.NoError(t, err)
	p, err := planAggregatedOf(e, sc)
	require.NoError(t, err)
	require.NotNil(t, p)
	assert.Equal(t, 4, p.Pods)
	assert.True(t, p.Provisional)
	require.NotNil(t, p.Limit.Value, "%+v", p.Limit.Refused)
	require.NotNil(t, p.TPOTAt)

	pd := aggDayEntry(t, 40)
	pd.doc.Fleet.Prefill = &RoleInfo{Variant: "p", Replicas: 1}
	none, err := planAggregatedOf(pd, sc)
	require.NoError(t, err)
	assert.Nil(t, none)
}
