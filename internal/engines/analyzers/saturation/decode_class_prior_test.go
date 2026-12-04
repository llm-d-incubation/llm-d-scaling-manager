package saturation

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// withPriors runs t with whatif.DecodeClassPriors set to ps.
func withPriors(t *testing.T, ps []whatif.DecodePrior) {
	t.Helper()
	old := whatif.DecodeClassPriors
	whatif.DecodeClassPriors = ps
	t.Cleanup(func() { whatif.DecodeClassPriors = old })
}

// coldDecode is a cold start's first cycle: one decode variant of four
// replicas, every one reading the same fill and ITL, so no line of its own
// fits and there is none to borrow. It returns the analyzer and the
// cycle's priced records.
func coldDecode(t *testing.T, prior bool) (*SaturationAnalyzer, []capacity.ReplicaCapacity) {
	t.Helper()
	const ns, model, accel, variant = "test-ns", "test-model", "H100", "decode"
	store := capacity.NewStore()
	store.Update(ns, model, variant, capacity.Record{AcceleratorName: accel, GpuCount: 1, EngineParams: &capacity.EngineParams{
		Engine: inferenceengine.EngineVLLM, GpuMemoryUtilization: 0.9, BlockSize: 16, KvCacheDtype: "auto", WeightDtype: "auto",
		TensorParallelSize: 1, MaxNumSeqs: 256, EffectiveMaxBatchedTokens: 8192,
	}}, time.Now())
	a := NewSaturationAnalyzer(store)
	a.decodeClassPrior = prior
	states := []domain.VariantReplicaState{{VariantName: variant, Role: domain.RoleDecode, AcceleratorName: accel,
		CurrentReplicas: 4, GPUsPerReplica: 1}}
	rows := make([]domain.ReplicaMetrics, 0, 4)
	for i := range 4 {
		rm := makeReplicaMetrics(fmt.Sprintf("decode-%d", i), variant, 5000, 16000, 0, 6000, 1000)
		rm.Ready = true
		rm.KvUsageInstant = 0.30
		rm.AvgITL, rm.AvgITLKnown = 0.012, true
		rows = append(rows, rm)
	}
	ctx, _ := observedCtx(t)
	in := makeReusingAnalyzerInput(rows, states)
	_, err := a.Analyze(ctx, in)
	require.NoError(t, err)
	pol, ok := in.Config.(*config.ScalingPolicy)
	require.True(t, ok)
	c := a.newCycle(ctx, in, pol)
	c.observeFleetShape()
	c.resolvePricing()
	c.fitLines()
	caps, err := c.priceReplicas(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, caps, "no record priced: the test proves nothing")
	return a, caps
}

// A cold start's decode, with nothing of its own and nothing to borrow, is
// priced from its first cycle on its class's prior: the derived mu is
// there, as the variant's own evidence (not a borrowed line, which may not
// grow the fleet), and the analyzer says which variant it priced on it.
// Off, the same cycle derives nothing: KV occupancy alone sizes it.
func TestDecodeClassPrior_PricesAColdStartFromItsFirstCycle(t *testing.T) {
	withPriors(t, []whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 2, Clusters: 6},
		Mu: whatif.FallbackBand{Factor: 1.5, Clusters: 6}}})
	a, caps := coldDecode(t, true)
	assert.Equal(t, []string{"decode"}, a.ClassPriorVariants("test-ns", "test-model"))
	for _, rc := range caps {
		assert.True(t, rc.SaturatedThroughputDerived, "%s: no mu derived on the prior", rc.PodName)
		assert.False(t, rc.SaturatedThroughputLineBorrowed, "%s: the prior is the variant's own evidence", rc.PodName)
		assert.Greater(t, rc.SaturatedThroughput, 0.0)
	}
	off, offCaps := coldDecode(t, false)
	assert.Nil(t, off.ClassPriorVariants("test-ns", "test-model"))
	for _, rc := range offCaps {
		assert.False(t, rc.SaturatedThroughputDerived, "%s: mu derived with the switch off", rc.PodName)
	}
}

// The prior's mu is priced at its band's safe end: twice the factor, half
// the rate, so the count it adds is the larger.
func TestDecodeClassPrior_MuAtTheBandsSafeEnd(t *testing.T) {
	rate := func(f float64) float64 {
		withPriors(t, []whatif.DecodePrior{{Cell: "", Ratio: 3, Mu: whatif.FallbackBand{Factor: f, Clusters: 6}}})
		_, caps := coldDecode(t, true)
		require.True(t, caps[0].SaturatedThroughputDerived)
		return caps[0].SaturatedThroughput
	}
	one, two := rate(1), rate(2)
	assert.InDelta(t, one/2, two, one*1e-9, "mu at factor 2 is not half mu at factor 1")
}

// A class with no prior calibrated, and no pooled row, prices nothing on a
// prior.
func TestDecodeClassPrior_NoRowNoPrior(t *testing.T) {
	withPriors(t, []whatif.DecodePrior{{Cell: "moe-ep", Ratio: 3, Mu: whatif.FallbackBand{Factor: 1.5}}})
	a, caps := coldDecode(t, true)
	assert.Nil(t, a.ClassPriorVariants("test-ns", "test-model"))
	assert.False(t, caps[0].SaturatedThroughputDerived)
}
