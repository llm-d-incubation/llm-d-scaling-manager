package slo

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/metrics"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/shape"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

func tpotPolicy(percentile int) *config.ScalingPolicy {
	return &config.ScalingPolicy{SLO: &config.SLOPolicy{TPOT: &config.SLOObjective{
		Target: config.SLODuration{Duration: 30 * time.Millisecond}, Percentile: config.SLOPercentile(percentile)}}}
}

// The switch is registered, on from the constructor as in the planner's
// replay (learnreplay's own test holds the latter), and can be turned off.
func TestTPOTAnalyticTail_SwitchOnFromConstructor(t *testing.T) {
	assert.Contains(t, ReplaySwitchNames(), SwitchTPOTAnalyticTail)
	assert.True(t, New(nil, nil).SwitchValues()[SwitchTPOTAnalyticTail])
	off := New(nil, nil)
	require.NoError(t, off.SetSwitchesForReplay(map[string]bool{SwitchTPOTAnalyticTail: false}))
	assert.False(t, off.SwitchValues()[SwitchTPOTAnalyticTail])
	assert.Equal(t, saturation.SwitchTPOTAnalyticTail, SwitchTPOTAnalyticTail,
		"one LLMSM_ANALYZER_SWITCHES entry sets the sizing and the observed figures alike")
}

func TestTPOTAnalyticTail_MeanTarget(t *testing.T) {
	line := itl.Model{A: 0.012, B: 0.008}
	fleet := fleetReading{shape: shape.New(2000, 400, 0)}
	const capTokens = 400000.0
	vs := domain.VariantReplicaState{VariantName: "decode"}

	a := New(nil, nil)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTPOTAnalyticTail: false}))
	got, analytic := a.tpotMeanTarget(tpotPolicy(95), domain.AnalyzerInput{}, vs, fleet, itl.Reading{}, line, capTokens, nil, 0.030)
	assert.False(t, analytic, "off: the percentile is priced as a mean")
	assert.Equal(t, 0.030, got)

	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTPOTAnalyticTail: true}))
	got, analytic = a.tpotMeanTarget(tpotPolicy(0), domain.AnalyzerInput{}, vs, fleet, itl.Reading{}, line, capTokens, nil, 0.030)
	assert.False(t, analytic, "a mean objective is priced as it is")
	assert.Equal(t, 0.030, got)

	got, analytic = a.tpotMeanTarget(tpotPolicy(95), domain.AnalyzerInput{}, vs, fleet, itl.Reading{}, line, capTokens, nil, 0.030)
	require.True(t, analytic)
	want := whatif.NewAnalyticTail(whatif.Decode{Line: line, CapacityTokens: capTokens}, 0.95, fleet.shape.KVreq,
		fleet.shape.AvgOutputTokens, whatif.SpecDecode{}).MeanFor(0.030)
	assert.InDelta(t, want, got, 1e-15)
	assert.Less(t, got, 0.030, "the mean that meets a p95 sits below it")

	// No line: the tail cannot price, the target stands.
	got, analytic = a.tpotMeanTarget(tpotPolicy(95), domain.AnalyzerInput{}, vs, fleet, itl.Reading{}, itl.Model{}, capTokens, nil, 0.030)
	assert.False(t, analytic)
	assert.Equal(t, 0.030, got)
}

// A speculating engine's tail reads k from its flags and the accepted
// drafts its rows measured, so its mean differs from the steady law's.
func TestTPOTAnalyticTail_SpeculatingReadsMeasuredAcceptance(t *testing.T) {
	line := itl.Model{A: 0.012, B: 0.008}
	fleet := fleetReading{shape: shape.New(2000, 400, 0)}
	vs := domain.VariantReplicaState{VariantName: "decode"}
	params := &capacity.EngineParams{Engine: inferenceengine.EngineVLLM, SpeculativeConfig: `{"method":"mtp","num_speculative_tokens":3}`}
	rows := []domain.ReplicaMetrics{
		{VariantName: "decode", SpecAcceptedPerStep: 1.8, SpecAcceptedPerStepKnown: true},
		{VariantName: "decode", SpecAcceptedPerStep: 2.2, SpecAcceptedPerStepKnown: true},
		{VariantName: "other", SpecAcceptedPerStep: 0.1, SpecAcceptedPerStepKnown: true},
		{VariantName: "decode", SpecAcceptedPerStep: 9, SpecAcceptedPerStepKnown: false},
	}
	assert.InDelta(t, 2.0, acceptedPerStep(rows, "decode"), 1e-12)

	a := New(nil, nil)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTPOTAnalyticTail: true}))
	got, analytic := a.tpotMeanTarget(tpotPolicy(95), domain.AnalyzerInput{ReplicaMetrics: rows}, vs, fleet, itl.Reading{}, line, 400000, params, 0.030)
	require.True(t, analytic)
	want := whatif.NewAnalyticTail(whatif.Decode{Line: line, CapacityTokens: 400000}, 0.95, fleet.shape.KVreq,
		fleet.shape.AvgOutputTokens, whatif.SpecDecode{Tokens: 3, Accepted: 2.0}).MeanFor(0.030)
	assert.InDelta(t, want, got, 1e-15)
	steady, _ := a.tpotMeanTarget(tpotPolicy(95), domain.AnalyzerInput{}, vs, fleet, itl.Reading{}, line, 400000, nil, 0.030)
	assert.NotEqual(t, steady, got)
}

// A TPOT objective stated at a percentile is judged at it, on the router's
// per-request TPOT histogram, as a TTFT is; a mean objective on the mean.
func TestJudge_TPOTPercentileObjective(t *testing.T) {
	rl := &domain.RouterLatency{WindowSeconds: 300, TPOTSumRate: 0.05, TPOTCountRate: 2,
		TPOTBuckets: buckets(0.02, 1.0, 0.03, 1.9, 0.05, 2.0, inf, 2.0)}
	judge := func(percentile int) metrics.SLOObjectiveReading {
		out, _, _ := New(fakeRouter{latency: rl}, nil).judge(context.Background(),
			domain.AnalyzerInput{ModelID: "m", Namespace: "ns"}, tpotPolicy(percentile).SLO)
		require.Len(t, out, 1)
		return out[0]
	}
	p95 := judge(95)
	assert.Equal(t, "p95", p95.Statistic)
	assert.InDelta(t, 0.95, p95.ObjectiveRatio, 1e-12)
	assert.InDelta(t, 600, p95.Requests, 1e-9)
	assert.InDelta(t, 0.95, p95.Attainment, 1e-9, "1.9 of 2 requests within 30 ms")
	assert.True(t, p95.Observed > 0.02 && p95.Observed <= 0.03, "p95 %v", p95.Observed)

	mean := judge(0)
	assert.Equal(t, "mean", mean.Statistic)
	assert.InDelta(t, 0.025, mean.Observed, 1e-12)
}
