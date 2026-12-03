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

// lawCycle runs one cycle of a single-rank prefill pod that never queues,
// serving prompts of prompt computed tokens in 0.4 s + 70 us a token at 0.3
// requests in prefill, and returns the prefill variant's estimate.
func (h *observeHarness) lawCycle(prompt float64) prefill.Estimate {
	h.t.Helper()
	states := []domain.VariantReplicaState{
		{VariantName: "decode", Role: domain.RoleDecode, AcceleratorName: "H100", CurrentReplicas: 1, GPUsPerReplica: 1},
		{VariantName: "prefill", Role: domain.RolePrefill, AcceleratorName: "H100", CurrentReplicas: 1, GPUsPerReplica: 1},
	}
	t := 0.4 + 70e-6*prompt
	pre := makeReplicaMetrics("prefill-0", "prefill", 0, 16000, 0, 2000, 1)
	pre.RequestRate, pre.RequestRateKnown = 0.3/t, true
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

// SwitchPrefillVPRankLaw through Analyze: a prefill pod that never queues,
// its prompts cycling from 1000 to 4000 computed tokens. On, V_P is the
// law's, I / (0.4 + 70e-6 I) at the minutes' mean prompt I, not a bound, and
// the observed line carries the reading; off, V_P is refused for want of a
// queue and the line carries no field of the law.
func TestPrefillVPRankLaw_ThroughAnalyze(t *testing.T) {
	run := func(on bool) (prefill.Estimate, string) {
		h := newObserveHarness(t, &capacity.EngineParams{Engine: inferenceengine.EngineVLLM})
		require.NoError(t, h.a.SetSwitchesForReplay(map[string]bool{SwitchPrefillVPRankLaw: on}))
		var est prefill.Estimate
		for i := range 48 {
			est = h.lawCycle(float64(1000 * (1 + i%4)))
		}
		lines := observedLines(h.lines)
		require.NotEmpty(t, lines)
		return est, lines[len(lines)-1]
	}
	on, onLine := run(true)
	off, offLine := run(false)
	require.Empty(t, on.VPRefused, "%+v", on)
	assert.Equal(t, prefill.SourceRankLaw, on.VPSource)
	p := on.VPPromptTokens
	assert.InDelta(t, 2350.0, p, 150, "the request-weighted mean computed prompt")
	assert.InDelta(t, p/(0.4+70e-6*p), on.VP, 1e-6)
	assert.False(t, on.VPLowerBound)
	assert.InDelta(t, 0.4, on.VPRankLawS0, 1e-6)
	assert.InDelta(t, 0.4, on.VPRequestSeconds, 1e-6, "s0 over the pod's one rank")
	assert.Contains(t, onLine, `"vpRankLawRefused"=""`)
	assert.Equal(t, prefill.NoPrefillCapacity, off.VPRefused)
	assert.Zero(t, off.VPRankLaw)
	assert.Zero(t, off.VPRequestSeconds)
	assert.NotContains(t, offLine, "vpRankLaw", "off, the observed line is as before the switch")
}
