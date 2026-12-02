package saturation

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// busyLineCycle is lineCycle at 1.5 requests in prefill: a prefill pod that
// never queues, serving prompts of prompt computed tokens on the line
// S = 0.2 s + prompt/20000, its prefill time S*(2.5).
func (h *observeHarness) busyLineCycle(prompt float64) prefill.Estimate {
	h.t.Helper()
	states := []domain.VariantReplicaState{
		{VariantName: "decode", Role: domain.RoleDecode, AcceleratorName: "H100", CurrentReplicas: 1, GPUsPerReplica: 1},
		{VariantName: "prefill", Role: domain.RolePrefill, AcceleratorName: "H100", CurrentReplicas: 1, GPUsPerReplica: 1},
	}
	t := (0.2 + prompt/20000) * 2.5
	pre := makeReplicaMetrics("prefill-0", "prefill", 0, 16000, 0, 2000, 1)
	pre.RequestRate, pre.RequestRateKnown = 1.5/t, true
	pre.PrefillComputedTokenRate, pre.PrefillComputedTokenRateKnown = pre.RequestRate*prompt, true
	pre.AvgPrefillTime, pre.AvgPrefillTimeKnown = t, true
	rows := []domain.ReplicaMetrics{makeReplicaMetrics("decode-0", "decode", 5000, 16000, 0, 4000, 500), pre}
	_, err := h.a.Analyze(h.ctx, makeAnalyzerInput(rows, states))
	require.NoError(h.t, err)
	h.clock = h.clock.Add(time.Minute)
	est, _, ok := h.a.PrefillEstimate("test-ns", "test-model", "prefill")
	require.True(h.t, ok)
	return est
}

// SwitchPrefillVPEngineRate through Analyze: a prefill pod that never
// queues, its prompts cycling from 1000 to 4000 computed tokens. On, V_P is
// the engine rate, the median of x / (0.2 + x/20000) over the settled minutes, not a
// bound, and the observed line carries the reading; off, V_P is refused for
// want of a queue and the line carries no engine-rate field.
func TestPrefillVPEngineRate_ThroughAnalyze(t *testing.T) {
	run := func(on bool) (prefill.Estimate, string) {
		h := newObserveHarness(t, &capacity.EngineParams{Engine: inferenceengine.EngineVLLM})
		require.NoError(t, h.a.SetSwitchesForReplay(map[string]bool{SwitchPrefillVPEngineRate: on}))
		var est prefill.Estimate
		for i := range 48 {
			est = h.busyLineCycle(float64(1000 * (1 + i%4)))
		}
		lines := observedLines(h.lines)
		require.NotEmpty(t, lines)
		return est, lines[len(lines)-1]
	}
	on, onLine := run(true)
	off, offLine := run(false)
	require.Empty(t, on.VPRefused, "%+v", on)
	assert.Equal(t, prefill.SourceEngineRate, on.VPSource)
	at := func(x float64) float64 { return x / (0.2 + x/20000) }
	// The settling minutes are left out, so the count of minutes per
	// prompt is not even: the median is at 2000 or 3000 tokens, or between.
	assert.GreaterOrEqual(t, on.VP, at(2000)-1e-6)
	assert.LessOrEqual(t, on.VP, at(3000)+1e-6)
	assert.False(t, on.VPLowerBound)
	assert.Contains(t, onLine, `"vpEngineRateRefused"=""`)
	assert.Equal(t, prefill.NoPrefillCapacity, off.VPRefused)
	assert.Zero(t, off.VPEngineRate)
	assert.NotContains(t, offLine, "vpEngineRate", "off, the observed line is as before the switch")
}
