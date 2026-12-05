package saturation

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// A variant whose engine rank holds less than one request at its
// max_model_len is flagged through Analyze, once, naming both figures, and
// once when it holds one again (kv_context.go, issue #634). It is flagged,
// not held: the replica is priced as it would be without the check. The
// fixture is the e2e simulator's shape, one block of eight tokens under a
// 512-token window; the literal line names keep the test compiling on the
// commit before the check. The model's config reads full attention: with
// none read, nothing is judged (TestKVContext_NoModelConfigIsNotJudged).
func TestKVContext_AnalyzeFlagsAVariantOnceAndScalesItAsBefore(t *testing.T) {
	analyzer := func(maxModelLen int64) *SaturationAnalyzer {
		params := keyParams(256)
		params.MaxModelLen = maxModelLen
		params.ModelConfig = capacity.ModelConfig{Source: "config.json", Attention: capacity.AttentionFull}
		store := capacity.NewStore()
		store.Update("test-ns", "test-model", "sim", capacity.Record{AcceleratorName: "H100", GpuCount: 1,
			EngineParams: params}, propStart)
		return NewSaturationAnalyzer(store)
	}
	// a is judged; bare states no window, so nothing is judged on it.
	a, bare := analyzer(512), analyzer(0)
	clock := propStart
	a.now = func() time.Time { return clock }
	bare.now = a.now
	var lines []string
	ctx := ctrl.LoggerInto(context.Background(),
		funcr.New(func(prefix, args string) { lines = append(lines, prefix+" "+args) }, funcr.Options{Verbosity: 2}))
	states := []domain.VariantReplicaState{
		{VariantName: "sim", Role: domain.RoleDecode, AcceleratorName: "H100", CurrentReplicas: 1, GPUsPerReplica: 1},
	}
	run := func(capacityTokens int64, cycles int) {
		for range cycles {
			rm := makeReplicaMetrics("sim-0", "sim", capacityTokens, capacityTokens, 3, 9, 400)
			res, err := a.Analyze(ctx, makeAnalyzerInput([]domain.ReplicaMetrics{rm}, states))
			require.NoError(t, err)
			want, err := bare.Analyze(context.Background(), makeAnalyzerInput([]domain.ReplicaMetrics{rm}, states))
			require.NoError(t, err)
			// Flagged, not held: the variant is priced as with no window
			// stated.
			assert.Equal(t, want.VariantCapacities, res.VariantCapacities)
			assert.Equal(t, want.TotalDemand, res.TotalDemand)
			clock = clock.Add(propCycle)
		}
	}
	run(8, 3)
	count := func(msg string) (n int, last string) {
		for _, l := range lines {
			if strings.Contains(l, `"`+msg+`"`) {
				n, last = n+1, l
			}
		}
		return n, last
	}
	n, line := count("kv-below-context")
	require.Equal(t, 1, n, "one kv-below-context line over three cycles")
	assert.Contains(t, line, `"kvTokensPerRank"=8`)
	assert.Contains(t, line, `"maxModelLen"=512`)
	assert.Contains(t, line, `"variant"="sim"`)

	run(1024, 2)
	n, _ = count("kv-below-context-ended")
	assert.Equal(t, 1, n, "one kv-below-context-ended line once the rank holds a full context")
	n, _ = count("kv-below-context")
	assert.Equal(t, 1, n, "the flag was logged again")
}

// A model whose config was not read may be sliding-window or hybrid, whose
// rank legitimately holds less KV than its context: it is not judged, so the
// same engine that is flagged with a full-attention config logs nothing.
func TestKVContext_NoModelConfigIsNotJudged(t *testing.T) {
	params := keyParams(256)
	params.MaxModelLen = 512
	params.ModelPath = "Qwen/Qwen3-Next-80B-A3B-Instruct"
	store := capacity.NewStore()
	store.Update("test-ns", "test-model", "sim", capacity.Record{AcceleratorName: "H100", GpuCount: 1,
		EngineParams: params}, propStart)
	a := NewSaturationAnalyzer(store)
	a.now = func() time.Time { return propStart }
	var lines []string
	ctx := ctrl.LoggerInto(context.Background(),
		funcr.New(func(prefix, args string) { lines = append(lines, prefix+" "+args) }, funcr.Options{Verbosity: 2}))
	states := []domain.VariantReplicaState{
		{VariantName: "sim", Role: domain.RoleDecode, AcceleratorName: "H100", CurrentReplicas: 1, GPUsPerReplica: 1},
	}
	rm := makeReplicaMetrics("sim-0", "sim", 8, 8, 3, 9, 400)
	_, err := a.Analyze(ctx, makeAnalyzerInput([]domain.ReplicaMetrics{rm}, states))
	require.NoError(t, err)
	require.NotEmpty(t, lines, "premise: the analyzer logged")
	for _, l := range lines {
		assert.NotContains(t, l, "kv-below-context", "a model with no config read was judged on its context")
	}
	assert.False(t, contextFitOf(rm, params).Known(), "no config read: the fit is unknown")
}
