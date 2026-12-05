package slo

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/metrics"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// lightLoadCycle is a P/D model at light load: every decode pod far below
// the ITL band (KV 1 %), so the analyzer's own line refuses (no-line), and a
// router reading of 600 requests over its 5-minute window, TTFT p90 near
// 96 ms and TPOT mean 6.6 ms, as the shadow run measured.
func lightLoadCycle() domain.AnalyzerInput {
	ttft := []domain.LatencyBucket{{UpperBound: 0.05, Rate: 0}, {UpperBound: 0.1, Rate: 1.9}, {UpperBound: 0.25, Rate: 2},
		{UpperBound: math.Inf(1), Rate: 2}}
	tpot := []domain.LatencyBucket{{UpperBound: 0.005, Rate: 0}, {UpperBound: 0.01, Rate: 1.9}, {UpperBound: 0.025, Rate: 2},
		{UpperBound: math.Inf(1), Rate: 2}}
	decode := func(pod string) domain.ReplicaMetrics {
		return domain.ReplicaMetrics{PodName: pod, VariantName: "d1", Ready: true, RequestRate: 1, RequestRateKnown: true,
			AvgITL: 0.0066, AvgITLKnown: true, KvUsageInstant: 0.01, KvUsageInstantKnown: true, TotalKvCapacityTokens: 500000,
			AvgOutputTokens: 200, AvgOutputTokensRecent: 200, AvgInputTokens: 1000, RunningRequests: 2, RunningRequestsKnown: true}
	}
	prefillPod := func(pod string) domain.ReplicaMetrics {
		return domain.ReplicaMetrics{PodName: pod, VariantName: "p1", Ready: true, RequestRate: 1, RequestRateKnown: true,
			AvgTTFT: 0.06, AvgTTFTKnown: true, AvgPrefillTime: 0.04, AvgPrefillTimeKnown: true,
			AvgQueueTime: 0.00001, AvgQueueTimeKnown: true, AvgInputTokens: 1000}
	}
	return domain.AnalyzerInput{ModelID: "m", Namespace: "ns", Config: policy(50*time.Millisecond, 2*time.Second), ArrivalRate: 2,
		VariantStates: []domain.VariantReplicaState{
			{VariantName: "p1", Role: domain.RolePrefill, CurrentReplicas: 2},
			{VariantName: "d1", Role: domain.RoleDecode, CurrentReplicas: 2}},
		ReplicaMetrics: []domain.ReplicaMetrics{prefillPod("p-a"), prefillPod("p-b"), decode("d-a"), decode("d-b")},
		RouterLatency: &domain.RouterLatency{WindowSeconds: 300, TTFTBuckets: ttft, TTFTSumRate: 0.16, TTFTCountRate: 2,
			TPOTBuckets: tpot, TPOTSumRate: 0.0132, TPOTCountRate: 2}}
}

// online is the figures of learner online in a published snapshot.
func online(p []metrics.SLOPrediction) map[string]metrics.SLOPrediction {
	out := map[string]metrics.SLOPrediction{}
	for _, f := range p {
		if f.Learner == learn.Online {
			out[f.Objective+"/"+f.Statistic] = f
		}
	}
	return out
}

// At light load the analyzer's own models refuse, so it publishes no
// predicted figure at all: off from the constructor that stays so. With
// SwitchOnlineLatency on, every cycle publishes the TTFT and TPOT at the
// running fleet, anchored to the router's figures, with a band and the
// reason anchored, and no figure of another learner moves.
func TestOnlineLatency_PublishesAtLightLoadOnlyWithTheSwitch(t *testing.T) {
	run := func(on bool) []judged {
		a := New(fakeRouter{lightLoadCycle().RouterLatency}, nil)
		t0 := time.Date(2026, 12, 1, 0, 40, 0, 0, time.UTC)
		clock := t0
		a.now = func() time.Time { return clock }
		if on {
			require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchOnlineLatency: true}))
		}
		out := make([]judged, 0, 8)
		for i := range 8 {
			clock = t0.Add(time.Duration(i) * 15 * time.Second)
			a.BeginCycle()
			_, j, err := a.analyze(context.Background(), lightLoadCycle())
			require.NoError(t, err)
			out = append(out, j)
		}
		return out
	}
	assert.False(t, New(nil, nil).onlineLatency, "off from the constructor")
	for _, j := range run(false) {
		assert.Empty(t, j.Published.Predicted, "off: the light load publishes nothing")
		for _, v := range j.Published.Variants {
			assert.Equal(t, constants.SLOSourceNoLine, v.Source, "the line refuses at light load")
		}
	}
	for _, j := range run(true) {
		got := online(j.Published.Predicted)
		require.Len(t, got, 6, "TTFT and TPOT at mean, p90 and p95")
		assert.Len(t, j.Published.Predicted, 6, "no other learner publishes")
		p90 := got[constants.SLOObjectiveTTFT+"/"+constants.SLOStatisticP90]
		assert.Equal(t, "p1", p90.Variant)
		assert.InDelta(t, 0.0974, p90.Seconds, 0.001, "the router's p90 inside its bucket")
		mean := got[constants.SLOObjectiveTPOT+"/"+constants.SLOStatisticMean]
		assert.Equal(t, "d1", mean.Variant)
		assert.InDelta(t, 0.0066, mean.Seconds, 1e-9)
		require.NotNil(t, mean.Band)
		assert.Equal(t, onlineReasonAnchored, mean.Band.Reason)
		// Two minutes of cycles: no reading a router window old to score
		// yet, so the band is the floor doubled, and says it is untested.
		assert.Equal(t, whatif.EstimateCalibratedUntested, mean.Band.Calibration)
		assert.InDelta(t, mean.Seconds*math.Exp(2*onlineBandFloor), mean.Band.Upper, 1e-12)
		assert.Less(t, mean.Band.Lower, mean.Seconds)
		assert.Greater(t, mean.Band.Upper, mean.Seconds)
	}
}

// tpotModel is a TPOT anchored at 40 ms (steady, so its band is the floor) on
// a running batch of 10 per decode pod, with a slope learned over batches
// lo to hi (identified) where hi > lo, or none.
func tpotModel(t0 time.Time, lo, hi int) *onlineModel {
	m := newOnlineModel()
	// Six minutes of 15 s cycles: the band is scored a router window ahead.
	for i := range 25 {
		m.anchor(constants.SLOObjectiveTPOT, constants.SLOStatisticMean).Observe(t0.Add(time.Duration(i)*15*time.Second), 0.040)
		m.batch.Observe(t0.Add(time.Duration(i)*15*time.Second), 10)
	}
	for x := lo; hi > lo && x <= hi; x++ {
		m.itl.Observe(t0.Add(6*time.Minute), float64(x), 0.03+0.001*float64(x))
	}
	return m
}

var tpotMean = onlineStat{constants.SLOStatisticMean, 0}

// Sizing reads the band's upper bound: a TPOT anchored under its target
// whose upper bound is over it asks for more pods (the conservative side),
// and the same figure with the target above its upper bound asks nothing.
// With no slope learned, more pods are only "at most the anchor": the upper
// bound does not fall, so no count meets and nothing is asked.
func TestOnlineLatency_SizesUpOnlyOnTheUpperBound(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	now := t0.Add(6*time.Minute + 5*time.Second)
	m := tpotModel(t0, 5, 15)
	f, ok := m.at(constants.SLOObjectiveTPOT, tpotMean, 2, 2, now)
	require.True(t, ok)
	require.InDelta(t, 0.040*math.Exp(onlineBandFloor), f.hi, 1e-9, "the anchor's band: its floor")

	n, reason := m.ask(constants.SLOObjectiveTPOT, tpotMean, 0.041, 2, now)
	assert.Equal(t, 3, n, "the value meets 41 ms, its upper bound (42 ms) does not: one more pod")
	assert.Equal(t, onlineReasonModel, reason)
	// Negative control: the target above the upper bound asks no pod (and
	// the batch one pod would run, 20, lies outside the 5-15 learned).
	n, _ = m.ask(constants.SLOObjectiveTPOT, tpotMean, 0.043, 2, now)
	assert.Zero(t, n)

	// No slope learned: no count's upper bound falls, nothing is asked.
	bare := tpotModel(t0, 0, 0)
	n, _ = bare.ask(constants.SLOObjectiveTPOT, tpotMean, 0.041, 2, now)
	assert.Zero(t, n, "an anchored-only figure never claims what more pods buy")
	g, ok := bare.at(constants.SLOObjectiveTPOT, tpotMean, 1, 2, now)
	require.True(t, ok)
	assert.True(t, math.IsInf(g.hi, 1), "fewer pods with no slope: no upper bound")
	assert.Equal(t, onlineReasonBound, g.reason)
}

// A smaller count is asked only on an identified model, with the batch per
// pod asked inside the range learned: a slope only held as a prior, or no
// slope at all, never shrinks the fleet, however far under target. And a
// variant whose own model priced it is never sized by the online learner.
func TestOnlineLatency_NeverScalesDownOnAPriorOrAnAnchor(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	now := t0.Add(6*time.Minute + 5*time.Second)
	// Learned over batches 2-30: one pod's 20 is inside.
	m := tpotModel(t0, 2, 30)
	n, reason := m.ask(constants.SLOObjectiveTPOT, tpotMean, 0.060, 2, now)
	assert.Equal(t, 1, n, "identified, inside the range: one pod meets 60 ms")
	assert.Equal(t, onlineReasonModel, reason)

	// The same slope held only as a prior: no scale-down.
	prior := tpotModel(t0, 0, 0)
	prior.slopePrior, prior.slopePriorAt = 0.001, t0
	f, ok := prior.at(constants.SLOObjectiveTPOT, tpotMean, 1, 2, now)
	require.True(t, ok)
	assert.Equal(t, onlineReasonSlopePrior, f.reason)
	assert.Less(t, f.hi, 0.080, "the prior's figure, band doubled, meets 80 ms")
	n, _ = prior.ask(constants.SLOObjectiveTPOT, tpotMean, 0.080, 2, now)
	assert.Zero(t, n, "a prior-only figure never shrinks the fleet")
	n, _ = tpotModel(t0, 0, 0).ask(constants.SLOObjectiveTPOT, tpotMean, 1, 2, now)
	assert.Zero(t, n, "an anchored-only figure never shrinks the fleet, even at 25 times the target")

	// The asks reach only a variant left no-data, and no ask leaves it so.
	result := &domain.AnalyzerResult{VariantCapacities: []domain.VariantCapacity{
		{VariantName: "d1", Role: domain.RoleDecode, Reason: domain.ReasonNoData, TotalDemand: 900, ObservedReplicas: 2},
		{VariantName: "d2", Role: domain.RoleDecode, Reason: "slo-fitted", TotalDemand: 900, PerReplicaCapacity: 600}}}
	sizeOnline(result, &onlineCycle{tpotVariant: "d1", tpotAsk: 3}, 2)
	assert.Equal(t, reasonOnlineSized, result.VariantCapacities[0].Reason)
	assert.InDelta(t, 300, result.VariantCapacities[0].PerReplicaCapacity, 1e-9, "its demand over the ask")
	assert.Equal(t, 3, result.VariantCapacities[0].SizedReplicas, "the ask is a count")
	sizeOnline(result, &onlineCycle{tpotVariant: "d2", tpotAsk: 3}, 2)
	assert.Equal(t, 600.0, result.VariantCapacities[1].PerReplicaCapacity, "its own model priced it")
	assert.Zero(t, result.VariantCapacities[1].SizedReplicas, "a capacity, not a count")
	none := &domain.AnalyzerResult{VariantCapacities: []domain.VariantCapacity{
		{VariantName: "d1", Role: domain.RoleDecode, Reason: domain.ReasonNoData, TotalDemand: 900}}}
	sizeOnline(none, &onlineCycle{tpotVariant: "d1"}, 2)
	assert.Equal(t, domain.ReasonNoData, none.VariantCapacities[0].Reason, "no ask: no hold, no-data")
	assert.Zero(t, none.VariantCapacities[0].PerReplicaCapacity)
}

// A TTFT at another prefill count stretches by processor sharing on the
// prefill pod's unshared work: fewer pods read longer, more read shorter,
// and a load per pod at which the work saturates a pod has no upper bound.
func TestOnlineLatency_TTFTStretchesByProcessorSharing(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	m := newOnlineModel()
	p90 := onlineStat{constants.SLOStatisticP90, 0.9}
	for i := range 12 {
		at := t0.Add(time.Duration(i) * 15 * time.Second)
		m.anchor(constants.SLOObjectiveTTFT, constants.SLOStatisticMean).Observe(at, 0.08)
		m.anchor(constants.SLOObjectiveTTFT, constants.SLOStatisticP90).Observe(at, 0.096)
		m.lambda.Observe(at, 2)
		m.prompt.Observe(at, 1000)
		lam := 1 + 0.2*float64(i)
		m.work.Observe(at, 1000, 0.04)
		m.load.Observe(at, lam, 0.04)
	}
	now := t0.Add(165 * time.Second)
	cur, ok := m.at(constants.SLOObjectiveTTFT, p90, 2, 2, now)
	require.True(t, ok)
	fewer, ok := m.at(constants.SLOObjectiveTTFT, p90, 1, 2, now)
	require.True(t, ok)
	more, ok := m.at(constants.SLOObjectiveTTFT, p90, 4, 2, now)
	require.True(t, ok)
	// S = 40 ms: at 2 req/s a pod T = 0.04/0.92, at 4 req/s 0.04/0.84.
	wantDelta := (0.04/0.84 - 0.04/0.92) * 0.096 / 0.08
	assert.InDelta(t, cur.value+wantDelta, fewer.value, 1e-6)
	assert.Less(t, more.value, cur.value)
	assert.Equal(t, onlineReasonModel, fewer.reason)
	sat, ok := m.at(constants.SLOObjectiveTTFT, p90, 1, 30, now)
	require.True(t, ok)
	assert.True(t, math.IsInf(sat.hi, 1), "60 req/s on one pod of 40 ms work: no upper bound")
}
