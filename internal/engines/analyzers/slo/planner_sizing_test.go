package slo

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/aggregation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// plannerCycle is a P/D model's cycle at rate: four decode pods at fill 0.3
// with a batch of 12 each, two prefill pods, a TPOT target of 30 ms.
func plannerCycle(rate float64) domain.AnalyzerInput {
	decode := func(pod string) domain.ReplicaMetrics {
		return domain.ReplicaMetrics{PodName: pod, VariantName: "d1", Ready: true, RequestRate: rate / 4, RequestRateKnown: true,
			AvgITL: 0.022, AvgITLKnown: true, KvUsageInstant: 0.3, KvUsageInstantKnown: true, TotalKvCapacityTokens: 500000,
			AvgOutputTokens: 200, AvgOutputTokensRecent: 200, AvgInputTokens: 1000, RunningRequests: 12, RunningRequestsKnown: true}
	}
	prefillPod := func(pod string) domain.ReplicaMetrics {
		return domain.ReplicaMetrics{PodName: pod, VariantName: "p1", Ready: true, RequestRate: rate / 2, RequestRateKnown: true,
			AvgInputTokens: 1000}
	}
	return domain.AnalyzerInput{ModelID: "m", Namespace: "ns", Config: policy(30*time.Millisecond, 0), ArrivalRate: rate,
		VariantStates: []domain.VariantReplicaState{
			{VariantName: "p1", Role: domain.RolePrefill, CurrentReplicas: 2},
			{VariantName: "d1", Role: domain.RoleDecode, CurrentReplicas: 4}},
		ReplicaMetrics: []domain.ReplicaMetrics{prefillPod("p-a"), prefillPod("p-b"),
			decode("d-a"), decode("d-b"), decode("d-c"), decode("d-d")}}
}

// plannerAnalyzer is an analyzer over a store holding decode's engine
// arguments (a batch cap of 256), with the planner sizing on when on.
func plannerAnalyzer(t *testing.T, on bool) *Analyzer {
	t.Helper()
	s := capacity.NewStore()
	s.Update("ns", "m", "d1", capacity.Record{EngineParams: &capacity.EngineParams{MaxNumSeqs: 256}}, time.Now())
	a := New(nil, s)
	if on {
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchSizesThroughPlanner: true}))
	}
	return a
}

// plannerLine is decode's own line, a full fit over the band.
func plannerLine() generatingLine {
	return generatingLine{state: domain.VariantReplicaState{VariantName: "d1", Role: domain.RoleDecode, CurrentReplicas: 4},
		detail: pricingDetail{line: itl.Reading{Model: itl.Model{A: 0.04, B: 0.01}, Tier: whatif.TierOLS},
			band: whatif.FillBand{Lo: 0.15, Hi: 0.85}}}
}

// plannerResult is the analyzer's result before the sizing: decode's demand,
// and both variants as its own pricing left them.
func plannerResult() *domain.AnalyzerResult {
	return &domain.AnalyzerResult{TotalDemand: 9000, RoleDemand: map[string]float64{domain.RoleDecode: 9000},
		VariantCapacities: []domain.VariantCapacity{
			{VariantName: "p1", Role: domain.RolePrefill, ReplicaCount: 2, ObservedReplicas: 2, Reason: domain.ReasonNoData},
			{VariantName: "d1", Role: domain.RoleDecode, ReplicaCount: 4, ObservedReplicas: 4, TotalDemand: 9000,
				PerReplicaCapacity: 1500, Reason: "slo-own"}}}
}

// smallestDecode is the count the planner's decode limit asks at rate, by a
// plain walk: the fewest decode replicas whose RateForTPOT reaches it.
func smallestDecode(t *testing.T, d whatif.Decode, tpot, headroom, rate float64) int {
	t.Helper()
	for n := 1; n <= 64; n++ {
		d.Replicas = n
		if r, ok := whatif.RateForTPOT(d, whatif.RateQuery{Target: whatif.TPOTTarget{Seconds: tpot}, Headroom: headroom}).(whatif.Answer); ok && r.Value >= rate {
			return n
		}
	}
	t.Fatal("no decode count within 64 reaches the rate")
	return 0
}

// Off from the constructor, the analyzer sizes nothing through the planner.
// On, decode's count is the planner's decode limit's round trip on the
// analyzer's own line: that count reaches the rate, one fewer does not; it
// is entered so the composite needs exactly it at the scale-up threshold;
// and every variant it did not size is no-data, so nothing else of this
// analyzer's can size.
func TestPlannerSizing_DecodeIsThePlannerSearchOnTheOwnLine(t *testing.T) {
	assert.False(t, New(nil, nil).sizesThroughPlanner, "off from the constructor")
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	in := plannerCycle(20)
	cfg := policy(30*time.Millisecond, 0)

	a := plannerAnalyzer(t, false)
	res := plannerResult()
	require.Nil(t, a.sizeThroughPlanner(in, cfg, readFleet(in), []generatingLine{plannerLine()}, nil, res, now), "off: no sizing")
	assert.Equal(t, "slo-own", res.VariantCapacities[1].Reason, "off: the result is untouched")
	assert.Empty(t, a.PlannerSizings())

	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchSizesThroughPlanner: true}))
	res = plannerResult()
	got := a.sizeThroughPlanner(in, cfg, readFleet(in), []generatingLine{plannerLine()}, nil, res, now)
	require.NotNil(t, got)
	require.Empty(t, got.Unmet)
	assert.Equal(t, PlannerLineOwn, got.Source)
	assert.False(t, got.Anchored, "no router reading to anchor on")
	assert.False(t, got.TTFT, "no prefill TTFT priced: decode sized alone")
	assert.True(t, got.Trusted())
	assert.Equal(t, 20.0, got.Sized, "one cycle: the window's statistic is its rate")

	dec := a.decodeOf(in, readFleet(in), "d1", plannerLine().detail)
	want := smallestDecode(t, dec, 0.030, 0.85, 20)
	assert.Equal(t, want, got.Decode, "the planner's decode limit's count")
	dec.Replicas = want - 1
	short, _ := whatif.RateForTPOT(dec, whatif.RateQuery{Target: whatif.TPOTTarget{Seconds: 0.030}, Headroom: 0.85}).(whatif.Answer)
	assert.Less(t, short.Value, 20.0, "one fewer misses the rate")

	d := res.VariantCapacities[1]
	assert.Equal(t, ReasonPlannerSized, d.Reason)
	demand, _ := aggregation.DemandForRole(res, domain.RoleDecode)
	assert.Equal(t, want, d.SizedReplicas, "a count: the composite adds no headroom or band to it")
	assert.InDelta(t, float64(want), demand/d.PerReplicaCapacity, 1e-9, "its demand over the per-replica capacity is the count")
	assert.Equal(t, domain.ReasonNoData, res.VariantCapacities[0].Reason, "prefill not sized: no-data")
	assert.Contains(t, a.PlannerSizings(), reportModel("ns", "m"))

	// A loose target: the operating-point cap at the scale-up threshold
	// binds, as it does the planner's, so the count is the cap's.
	// The rate is the first, in steps of 10 r/s, at which the cap's count
	// exceeds the count with no cap.
	loose := policy(time.Second, 0)
	rate := 0.0
	for r := 10.0; r <= 2000 && rate == 0; r += 10 {
		if smallestDecode(t, dec, 1, 0.85, r) > smallestDecode(t, dec, 1, 1, r) {
			rate = r
		}
	}
	require.Positive(t, rate, "premise: some rate where the cap binds")
	hot := plannerCycle(rate)
	got = plannerAnalyzer(t, true).sizeThroughPlanner(hot, loose, readFleet(hot), []generatingLine{plannerLine()}, nil, plannerResult(), now)
	require.NotNil(t, got)
	assert.Equal(t, smallestDecode(t, dec, 1, 0.85, rate), got.Decode, "the cap at the threshold, at %g r/s", rate)
}

// The rate sized is the planner's bucket statistic of the trailing five
// minutes, not the cycle's own: after a burst the count holds for the
// window, as the bucket that held the burst is sized for it.
func TestPlannerSizing_SizesTheTrailingBucketRate(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	cfg := policy(30*time.Millisecond, 0)
	a := plannerAnalyzer(t, true)
	var w whatifapi.TrailingRate
	var got *PlannerSizing
	for i := range 20 {
		rate := 10.0
		if i >= 10 && i < 14 {
			rate = 40
		}
		now := t0.Add(time.Duration(i) * 15 * time.Second)
		in := plannerCycle(rate)
		want := w.Note(now, rate, true)
		got = a.sizeThroughPlanner(in, cfg, readFleet(in), []generatingLine{plannerLine()}, nil, plannerResult(), now)
		require.NotNil(t, got)
		assert.InDelta(t, want, got.Sized, 1e-12, "cycle %d", i)
	}
	assert.Greater(t, got.Sized, 10.0, "the burst is still in the window")
	assert.Equal(t, 10.0, got.Rate, "the cycle's own rate is back to 10")
	in := plannerCycle(10)
	dec := a.decodeOf(in, readFleet(in), "d1", plannerLine().detail)
	assert.Equal(t, smallestDecode(t, dec, 0.030, 0.85, got.Sized), got.Decode, "the count is the sized rate's")
	assert.Greater(t, got.Decode, smallestDecode(t, dec, 0.030, 0.85, 10), "negative control: more than the cycle's own rate asks")
}

// The online learner's ITL line, on the batch per pod, is priced on the KV
// fill at the operating point's requests a unit of fill (the batch read over
// the fill held): its slope times that. Anchored, B moves so the line's mean
// TPOT at the running fleet's fill is the router's measured one.
func TestPlannerSizing_OnlineLineAtTheOperatingPointAndAnchored(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	now := t0.Add(6*time.Minute + 5*time.Second)
	in := plannerCycle(20)
	fleet := readFleet(in)
	a := plannerAnalyzer(t, true)
	m := tpotModel(t0, 4, 16) // anchored at 40 ms, batch 10, ITL = 30 ms + 1 ms a request
	m.fleets[constants.SLOObjectiveTPOT] = onlineFleet{n: 4, since: t0}
	m.anchorFleet[m.anchorKey(constants.SLOObjectiveTPOT, constants.SLOStatisticMean)] = 4
	a.online[reportModel("ns", "m")] = m

	out := &PlannerSizing{}
	dec, ok := a.plannerDecode(in, fleet, plannerLine(), m, out, now)
	require.True(t, ok)
	assert.Equal(t, PlannerLineOnline, out.Source)
	fill, _ := lineFill(fleet.rows, "d1")
	assert.InDelta(t, 0.001*10/fill, dec.Line.A, 1e-9, "the slope a request times the requests a unit of fill")
	assert.NotEqual(t, 0.001*dec.CapacityTokens/dec.KVPerRequest, dec.Line.A, "negative control: not the shape's KV per request")
	require.True(t, out.Anchored)
	at := dec
	at.Replicas = 4
	assert.InDelta(t, 0.040, at.MeanTPOT(0.3), 1e-9, "anchored: the measured TPOT at the running fill")
	assert.InDelta(t, 0.030+out.Shift, dec.Line.B, 1e-12)

	// An anchor read on another fleet does not move the line.
	m.anchorFleet[m.anchorKey(constants.SLOObjectiveTPOT, constants.SLOStatisticMean)] = 3
	out = &PlannerSizing{}
	dec, ok = a.plannerDecode(in, fleet, plannerLine(), m, out, now)
	require.True(t, ok)
	assert.False(t, out.Anchored)
	assert.InDelta(t, 0.030, dec.Line.B, 1e-9)
}

// A line on the default intercept with no slope learned and no anchor
// prices nothing: the role is left to saturation.
func TestPlannerSizing_DefaultInterceptUnanchoredSizesNothing(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	in := plannerCycle(20)
	cfg := policy(30*time.Millisecond, 0)
	a := plannerAnalyzer(t, true)
	g := plannerLine()
	g.detail.line.Model.B = itl.DefaultBaselineSec
	g.detail.line.Tier = whatif.TierPinnedB
	res := plannerResult()
	got := a.sizeThroughPlanner(in, cfg, readFleet(in), []generatingLine{g}, nil, res, now)
	require.NotNil(t, got)
	assert.Equal(t, plannerUnmetNoLine, got.Unmet)
	assert.Zero(t, got.Decode)
	for _, vc := range res.VariantCapacities {
		assert.Equal(t, domain.ReasonNoData, vc.Reason, vc.VariantName)
		assert.Zero(t, vc.PerReplicaCapacity, vc.VariantName)
	}
	assert.False(t, math.IsNaN(got.Sized))
}
