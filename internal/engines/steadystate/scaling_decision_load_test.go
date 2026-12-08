package steadystate

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/allocation"
)

// The scaling-decision line carries the load the decision was made at -- the
// router's rate and the fleet's mix -- and says the degraded-Pod count is not
// known rather than printing a 0 that would read as "none".
func TestLogScalingDecisions_CarriesTheLoad(t *testing.T) {
	ctx, logs := zapObserverCtx(t)
	requests := []allocation.ModelScalingRequest{{
		ModelID: "a", Namespace: "ns",
		ArrivalRate: 12.5, MeanPromptTokens: 2048, MeanOutputTokens: 256,
	}}
	decisions := []domain.VariantDecision{
		{ModelID: "a", Namespace: "ns", VariantName: "a1", CurrentReplicas: 2, TargetReplicas: 3, Action: domain.ActionScaleUp},
	}
	logScalingDecisions(ctx, requests, decisions, nil)

	require.Equal(t, 1, logs.Len())
	f := logs.All()[0].ContextMap()
	assert.EqualValues(t, 12.5, f["rate"])
	assert.EqualValues(t, 2048, f["meanPromptTokens"])
	assert.EqualValues(t, 256, f["meanOutputTokens"])
	assert.Equal(t, "unknown", f["degradedPods"])
}

// The mix is read as the saturation analyzer reads it: the prompt length
// without the warm-pool bridges, the output length without prefill (which
// completes every request after one token), both request-weighted.
func TestScalingDecisionMix(t *testing.T) {
	meta := []domain.VariantMetadata{
		{VariantName: "p", Role: domain.RolePrefill},
		{VariantName: "d", Role: domain.RoleDecode},
	}
	replicas := []domain.ReplicaMetrics{
		{VariantName: "p", AvgInputTokens: 1000, AvgOutputTokens: 1, RequestRate: 3},
		{VariantName: "d", AvgInputTokens: 1000, AvgOutputTokens: 300, RequestRate: 1},
		{VariantName: "d", AvgInputTokens: 1000, AvgOutputTokens: 100, RequestRate: 3},
		{VariantName: "d", AvgInputTokens: 9000, AvgOutputTokens: 9000, RequestRate: 5, FromWarmPool: true},
	}
	assert.InDelta(t, 1000, meanPromptTokens(replicas), 1e-9, "a warm-pool bridge is not the fleet's prompt length")
	// The decode replicas, weighted 1:3 -- and the bridge, which generates
	// output like any decode replica: (300 + 3*100 + 5*9000) / 9.
	assert.InDelta(t, (300.0+300+45000)/9, meanOutputTokens(replicas, meta), 1e-9)
	assert.InDelta(t, (300.0+300)/4, meanOutputTokens(replicas[:3], meta), 1e-9, "prefill's one token per request is not an output length")

	assert.Zero(t, meanPromptTokens(nil), "no reading is 0")
	assert.Zero(t, meanOutputTokens(nil, nil), "no reading is 0")
}
