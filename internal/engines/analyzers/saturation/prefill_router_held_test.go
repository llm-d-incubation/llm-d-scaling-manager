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

// A P/D model behind the router's flow control: the prefill pod computes
// 16000 tok/s and reads no waiting request of its own, while the router's
// queue holds held requests (SchedulerQueue). The pod queued, at the router:
// V_P is the peak under a queue, not the served peak of a fleet that never
// queued (NeverQueued), which prices no TTFT. With the router's queue empty
// the same minutes never queued.
func TestPrefillVP_RouterHeldQueueThroughAnalyze(t *testing.T) {
	run := func(held int64) prefill.Estimate {
		h := newObserveHarness(t, &capacity.EngineParams{Engine: inferenceengine.EngineVLLM})
		require.NoError(t, h.a.SetSwitchesForReplay(map[string]bool{SwitchPrefillVPServedUnqueued: true}))
		states := []domain.VariantReplicaState{
			{VariantName: "decode", Role: domain.RoleDecode, AcceleratorName: "H100", CurrentReplicas: 1, GPUsPerReplica: 1},
			{VariantName: "prefill", Role: domain.RolePrefill, AcceleratorName: "H100", CurrentReplicas: 1, GPUsPerReplica: 1},
		}
		var est prefill.Estimate
		for range 6 {
			pre := makeReplicaMetrics("prefill-0", "prefill", 0, 16000, 0, 2000, 1)
			pre.RequestRate, pre.RequestRateKnown = 8, true
			pre.PrefillComputedTokenRate, pre.PrefillComputedTokenRateKnown = 16000, true
			rows := []domain.ReplicaMetrics{makeReplicaMetrics("decode-0", "decode", 5000, 16000, 0, 4000, 500), pre}
			in := makeAnalyzerInput(rows, states)
			in.SchedulerQueue = &domain.SchedulerQueueMetrics{QueueSize: held}
			_, err := h.a.Analyze(h.ctx, in)
			require.NoError(t, err)
			h.clock = h.clock.Add(time.Minute)
			var ok bool
			est, _, ok = h.a.PrefillEstimate("test-ns", "test-model", "prefill")
			require.True(t, ok)
		}
		return est
	}
	held, free := run(40), run(0)
	require.Empty(t, held.VPRefused, "%+v", held)
	assert.Equal(t, prefill.SourcePeakUnderQueue, held.VPSource)
	assert.Equal(t, 16000.0, held.VP)
	assert.True(t, held.VPLowerBound)
	assert.Empty(t, held.VPLowerBoundReason)
	assert.Zero(t, held.VPBusyMinutes, "a router-held minute is not busy: the engine's own queue is empty")

	require.Empty(t, free.VPRefused, "%+v", free)
	assert.Equal(t, prefill.SourceServedPeak, free.VPSource)
	assert.Equal(t, prefill.NeverQueued, free.VPLowerBoundReason)
}
