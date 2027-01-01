package saturation

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// leastFailedMessage is the line prefill_observe.go logs once a run of
// failed capacity queue least queries outlasts prefill.LeastHorizon.
const leastFailedMessage = "the capacity queue least query has failed for longer than the prefill horizon"

// leastFailedCycle runs one cycle of a P/D model whose prefill pod waits for
// capacity at the minute's peak with its least query failed, a minute after
// the last, and returns the cycle's lines.
func (h *observeHarness) leastFailedCycle() []string {
	h.t.Helper()
	states := []domain.VariantReplicaState{
		{VariantName: "decode", Role: domain.RoleDecode, AcceleratorName: "H100", CurrentReplicas: 1, GPUsPerReplica: 1},
		{VariantName: "prefill", Role: domain.RolePrefill, AcceleratorName: "H100", CurrentReplicas: 1, GPUsPerReplica: 1},
	}
	dec := makeReplicaMetrics("decode-0", "decode", 5000, 16000, 0, 4000, 500)
	pre := makeReplicaMetrics("prefill-0", "prefill", 0, 16000, 3, 2000, 1)
	pre.RequestRate, pre.RequestRateKnown = 5, true
	pre.PrefillComputedTokenRate, pre.PrefillComputedTokenRateKnown = 10000, true
	pre.CapacityQueueLength, pre.CapacityQueueKnown = 3, true
	pre.CapacityQueueMinFailed = true
	h.lines = nil
	_, err := h.a.Analyze(h.ctx, makeAnalyzerInput([]domain.ReplicaMetrics{dec, pre}, states))
	require.NoError(h.t, err)
	h.clock = h.clock.Add(time.Minute)
	return h.lines
}

// Through Analyze, with the queue read by capacity: a least query failing
// for longer than prefill.LeastHorizon is logged once, naming the query and
// the horizon, and every observed line counts the failed minutes as no
// evidence about the queue.
func TestPrefillObserve_ALongFailedLeastIsLoggedOnce(t *testing.T) {
	h := newObserveHarness(t, &capacity.EngineParams{Engine: inferenceengine.EngineVLLM})
	require.NoError(t, h.a.SetSwitchesForReplay(map[string]bool{
		SwitchPrefillCapacityObserve: true, SwitchPrefillQueueByCapacity: true,
	}))
	start := h.clock
	var logged []string
	var last string
	for !h.clock.After(start.Add(prefill.LeastHorizon + time.Hour)) {
		for _, l := range h.leastFailedCycle() {
			if strings.Contains(l, leastFailedMessage) {
				logged = append(logged, l)
			}
			if strings.Contains(l, `"prefill-capacity-observed"`) {
				last = l
			}
		}
	}
	require.Len(t, logged, 1)
	assert.Contains(t, logged[0], `"query"="capacity_queue_min"`)
	assert.Contains(t, logged[0], `"variant"="prefill"`)
	assert.Contains(t, last, `"queueUnknownMinutes"=`)
	assert.NotContains(t, last, `"queueUnknownMinutes"=0`)
}
