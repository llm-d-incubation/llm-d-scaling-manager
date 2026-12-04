package slo

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// aggChunkedCycle is one cycle of an aggregated model: one pod of the both
// role, with the decode side the aggregated model reads, and its router.
func aggChunkedCycle() (domain.AnalyzerInput, *domain.RouterLatency) {
	row := domain.ReplicaMetrics{PodName: "a", VariantName: "agg", RequestRate: 2, RequestRateKnown: true, AvgPrefillTime: 0.2,
		AvgPrefillTimeKnown: true, AvgQueueTime: 0.01, AvgQueueTimeKnown: true, AvgTTFT: 0.3, AvgTTFTKnown: true, AvgInputTokens: 900,
		PrefillComputedTokenRate: 1200, PrefillComputedTokenRateKnown: true, AvgITL: 0.025, AvgITLKnown: true, KvUsageMean: 0.4,
		KvUsageMeanKnown: true, GenerationTokenRate: 500, GenerationTokenRateKnown: true, AvgOutputTokens: 250, EngineRanks: 1,
		Ready: true, ComputedTokensBuckets: []domain.LengthBucket{{UpperBound: 1000, Rate: 2}}}
	in := domain.AnalyzerInput{Namespace: "ns", ModelID: "m", ArrivalRate: 2, ReplicaMetrics: []domain.ReplicaMetrics{row},
		VariantStates: []domain.VariantReplicaState{{VariantName: "agg", Role: domain.RoleBoth}}}
	router := &domain.RouterLatency{WindowSeconds: 60, TTFTBuckets: []domain.LatencyBucket{{UpperBound: 0.5, Rate: 1.8},
		{UpperBound: 2, Rate: 2}, {UpperBound: math.Inf(1), Rate: 2}}, TTFTSumRate: 0.6, TTFTCountRate: 2, TPOTCountRate: 1.9,
		TPOTSumRate: 0.05}
	return in, router
}

// The aggregated chunked TTFT (SwitchV2AggChunked) is off from the
// constructor: an aggregated window keeps no decode side and asks no fit.
// On, with the class table off, the window keeps the aggregated ranks'
// decode side and the refit asks the same fit the planner's v2agg does,
// on the aggregated variant's engine flags as whatif.AggEngineOf reads
// them (the budget the engine's default here); the TTFT is priced on the
// aggregated pods. With the class table on, its aggregated cell holds no
// TTFT model, so nothing aggregated is fitted.
func TestModelLearners_TheAggregatedChunkedTTFT(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	params := capacity.EngineParams{MaxNumSeqs: 64, MaxNumSeqsSet: true, ChunkedPrefillEnabled: true, IsV1Engine: true,
		EffectiveMaxBatchedTokens: 8192}
	store := capacity.NewStore()
	store.Update("ns", "m", "agg", capacity.Record{EngineParams: &params}, t0)
	observe := func(sws map[string]bool) (*modelWindow, *[]whatif.RankMixtureSwitches) {
		clk := clocktesting.NewFakePassiveClock(t0)
		a := New(nil, store).WithClock(clk).WithModelRefits(ModelRefitEvery, false)
		require.NoError(t, a.SetSwitchesForReplay(sws))
		asked := emptyGateFits(a)
		in, router := aggChunkedCycle()
		a.beginCycle()
		a.ObserveModelInputs(in, router)
		a.mu.Lock()
		w := a.models[reportModel("ns", "m")]
		a.mu.Unlock()
		require.NotNil(t, w)
		clk.SetTime(t0.Add(time.Minute))
		_, ok := a.RefitModel("ns", "m")
		require.True(t, ok)
		return w, asked
	}

	w, asked := observe(map[string]bool{SwitchClassTable: false})
	assert.False(t, w.agg, "off from the constructor")
	require.NotEmpty(t, w.cycles)
	assert.Nil(t, w.cycles[0].Mixture.RankDecodes, "off, the window keeps no decode side")
	for _, sw := range *asked {
		assert.False(t, sw.Agg, "off, no aggregated fit is asked")
	}

	w, asked = observe(map[string]bool{SwitchClassTable: false, SwitchV2AggChunked: true})
	assert.True(t, w.agg)
	assert.Equal(t, "agg", w.ttftVariant(), "priced on the aggregated pods")
	require.NotEmpty(t, w.cycles)
	assert.NotEmpty(t, w.cycles[0].Mixture.RankDecodes, "on, the window keeps the aggregated ranks' decode side")
	require.NotEmpty(t, *asked)
	want := whatif.AggEngineOf(&params)
	require.NotNil(t, want)
	for _, sw := range *asked {
		assert.True(t, sw.Agg && sw.AggChunked, "the aggregated chunked fit")
		assert.Equal(t, *want, sw.Engine, "the engine flags the planner reads, with the same call")
		assert.Equal(t, int64(8192), sw.Engine.DefaultBudget)
		assert.Equal(t, whatif.QueueRankMixtureAgg, sw.Model())
	}

	w, asked = observe(map[string]bool{SwitchClassTable: true, SwitchV2AggChunked: true})
	assert.True(t, w.agg)
	for _, sw := range *asked {
		assert.False(t, sw.Agg, "the class table's aggregated cell holds no TTFT model")
	}
}

// A TTFT objective on a model with no prefill role reads "unsupported" on
// each aggregated variant, not nothing (issue #636): no prediction, and the
// reason aggregated-unsupported, a value of the published set.
func TestAggregatedUnsupported(t *testing.T) {
	out := aggregatedUnsupported([]string{"agg"}, "p90")
	require.Len(t, out, 1)
	assert.Equal(t, "agg", out[0].Variant)
	assert.Equal(t, "p90", out[0].Statistic)
	assert.True(t, math.IsNaN(out[0].Predicted))
	assert.Equal(t, constants.SLOTTFTReasonAggregatedUnsupported, out[0].Reason)
	assert.Contains(t, constants.SLOTTFTReasons, out[0].Reason)
	assert.Nil(t, aggregatedUnsupported(nil, "p90"), "a fleet with no aggregated variant reads nothing")
}
