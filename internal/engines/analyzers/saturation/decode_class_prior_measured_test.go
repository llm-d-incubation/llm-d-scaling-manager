package saturation

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest/observer"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// priorDecodeRunning is coldDecode on a replica of 1.6M KV tokens, so that
// the prior's pricing point puts about 170 sequences on it, under its batch
// cap of 256, while each of its four replicas ran running sequences
// (unread where running is 0). It returns the first replica's mu.
func priorDecodeRunning(t *testing.T, running int) float64 {
	t.Helper()
	return priorDecodeWith(t, func(rm *domain.ReplicaMetrics) {
		if running > 0 {
			rm.RunningRequests, rm.RunningRequestsKnown = running, true
		}
	})
}

// priorDecodeWith is priorDecodeRunning with each replica's row set by set:
// the sequences it ran read off its running gauge, or off its tokens a
// second and ITL (itl.RowSequences).
func priorDecodeWith(t *testing.T, set func(*domain.ReplicaMetrics)) float64 {
	t.Helper()
	mu, _ := priorDecodeLogged(t, set)
	return mu
}

// priorDecodeLogged is priorDecodeWith, with the logs of the cycle that
// priced it.
func priorDecodeLogged(t *testing.T, set func(*domain.ReplicaMetrics)) (float64, *observer.ObservedLogs) {
	t.Helper()
	const ns, model, accel, variant = "test-ns", "test-model", "H100", "decode"
	store := capacity.NewStore()
	store.Update(ns, model, variant, capacity.Record{AcceleratorName: accel, GpuCount: 1, EngineParams: &capacity.EngineParams{
		Engine: inferenceengine.EngineVLLM, GpuMemoryUtilization: 0.9, BlockSize: 16, KvCacheDtype: "auto", WeightDtype: "auto",
		TensorParallelSize: 1, MaxNumSeqs: 256, EffectiveMaxBatchedTokens: 8192,
	}}, time.Now())
	a := NewSaturationAnalyzer(store)
	a.decodeClassPrior = true
	states := []domain.VariantReplicaState{{VariantName: variant, Role: domain.RoleDecode, AcceleratorName: accel,
		CurrentReplicas: 4, GPUsPerReplica: 1}}
	rows := make([]domain.ReplicaMetrics, 0, 4)
	for i := range 4 {
		rm := makeReplicaMetrics(fmt.Sprintf("decode-%d", i), variant, 480000, 1600000, 0, 6000, 1000)
		rm.Ready = true
		rm.KvUsageInstant = 0.30
		rm.AvgITL, rm.AvgITLKnown = 0.012, true
		set(&rm)
		rows = append(rows, rm)
	}
	ctx, _ := observedCtx(t)
	in := makeReusingAnalyzerInput(rows, states)
	_, err := a.Analyze(ctx, in)
	require.NoError(t, err)
	pol, ok := in.Config.(*config.ScalingPolicy)
	require.True(t, ok)
	ctx, logs := observedCtx(t)
	c := a.newCycle(ctx, in, pol)
	c.observeFleetShape()
	c.resolvePricing()
	c.fitLines()
	caps, err := c.priceReplicas(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, caps, "no record priced: the test proves nothing")
	require.True(t, caps[0].SaturatedThroughputDerived, "no mu derived on the prior")
	return caps[0].SaturatedThroughput, logs
}

// The controller's mu on the class prior is held to the measured ceiling,
// as the planner's figures on the same prior are (whatif.Decode.Measured):
// the most sequences a replica ran times the prior's band, 4 x 1.5 = 6 a
// replica here, where the prior's pricing point puts about 170 on it. With
// no sequences read there is no ceiling, and mu is the prior's own. Twice
// the sequences read, twice the ceiling, and mu follows it.
func TestDecodeClassPrior_MuHeldToTheMeasuredSequences(t *testing.T) {
	withPriors(t, []whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 1.5, Clusters: 6},
		Mu: whatif.FallbackBand{Factor: 1.5, Clusters: 6}}})
	// A fallback band wider than the prior's, so the class's edge is the
	// prior's (whatif.MeasuredSequencesBand).
	withFallbackBands(t, []whatif.FallbackBand{{Cell: "", Factor: 2, Coverage: 0.9, Clusters: 5}})
	open := priorDecodeRunning(t, 0)
	four := priorDecodeRunning(t, 4)
	eight := priorDecodeRunning(t, 8)
	t.Logf("mu: no sequences read %.4g, 4 a replica %.4g, 8 a replica %.4g r/s", open, four, eight)
	assert.Less(t, four, open/5, "mu on the prior priced past the most sequences measured")
	assert.InDelta(t, 2, eight/four, 0.2, "mu does not follow the ceiling")
	// Six sequences a replica: 6 / ITL / 1000 tokens. Both fills are under
	// the band, where a line with no intercept measured is read at the
	// band's bottom, 0.15: the prior through (0.30, 12 ms) at ratio 3 reads
	// 6.32 + 18.95 x 0.15 = 9.16 ms there.
	b := 0.012 / (1 + 3*0.30)
	assert.InDelta(t, 6/(b*(1+3*0.15))/1000, four, 1e-3, "not the ceiling's rate on the prior")
}
