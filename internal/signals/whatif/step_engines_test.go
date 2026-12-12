package whatif

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// stepEnginesDecode is a decode replica of engines engines, each of 100,000
// KV tokens and a batch cap of 64, on one line, at eps 0.3.
func stepEnginesDecode(engines int, stepEngines int) Decode {
	return Decode{
		Line: itl.Model{A: 0.012, B: 0.008}, CapacityTokens: 100_000 * float64(engines),
		KVPerRequest: 20_000, OutputTokens: 400, ReplicaCap: 64 * int64(engines), Replicas: 1,
		SingleStepShare: 0.3, StepEngines: stepEngines,
	}
}

// A replica of four engines, each stepping its own batch, saves what each
// engine saves at its own sequences: eps is learned on engine rows, so pi1
// is read at the replica's sequences over its engines. Its single-sequence
// cut and its tail are one engine's at every fill; read at the whole
// replica's sequences (StepEngines unset) they were not.
func TestStepEngines_AGroupStepsAsItsEngines(t *testing.T) {
	one, group, unread := stepEnginesDecode(1, 1), stepEnginesDecode(4, 4), stepEnginesDecode(4, 0)
	for _, k := range []float64{0.05, 0.1, 0.2, 0.4, 0.8} {
		assert.InDelta(t, one.singleStepCut(k), group.singleStepCut(k), 1e-15, "the cut at k %g", k)
		assert.InDelta(t, one.itlAt(k), group.itlAt(k), 1e-15, "the step at k %g", k)
	}
	require.Greater(t, one.singleStepCut(0.2), 2*unread.singleStepCut(0.2),
		"premise: read at the replica's sequences the group saves under half an engine's")
	t.Logf("cut at k 0.2: one engine %.3g ms, group of 4 %.3g ms (read at the replica's sequences %.3g ms)",
		1e3*one.singleStepCut(0.2), 1e3*group.singleStepCut(0.2), 1e3*unread.singleStepCut(0.2))

	tail := func(d Decode) AnalyticTail { return NewAnalyticTail(d, 0.95, 20_000, 400, SpecDecode{}) }
	for _, k := range []float64{0.05, 0.2, 0.6} {
		assert.InDelta(t, tail(one).RatioAt(k), tail(group).RatioAt(k), 1e-12, "R_q at k %g: one engine's batch", k)
	}
	assert.InDelta(t, tail(one).MeanFor(0.03), tail(group).MeanFor(0.03), 1e-12, "the mean a p95 of 30 ms allows")
	require.Greater(t, tail(one).RatioAt(0.2), tail(unread).RatioAt(0.2), "premise: the replica's batch under-reads the spread")
	t.Logf("p95 R_q at k 0.2: one engine %.4f, group of 4 %.4f (at the replica's batch %.4f); mean for p95 30 ms: %.3f ms, %.3f ms (%.3f ms)",
		tail(one).RatioAt(0.2), tail(group).RatioAt(0.2), tail(unread).RatioAt(0.2),
		1e3*tail(one).MeanFor(0.03), 1e3*tail(group).MeanFor(0.03), 1e3*tail(unread).MeanFor(0.03))
}

// One engine a replica, 0 or 1, prices as before, to the bit.
func TestStepEngines_OneEngineIsUnchanged(t *testing.T) {
	zero, one := stepEnginesDecode(1, 0), stepEnginesDecode(1, 1)
	for _, k := range []float64{0.05, 0.2, 0.8} {
		assert.Equal(t, zero.singleStepCut(k), one.singleStepCut(k))
		assert.Equal(t, NewAnalyticTail(zero, 0.9, 20_000, 400, SpecDecode{}).RatioAt(k),
			NewAnalyticTail(one, 0.9, 20_000, 400, SpecDecode{}).RatioAt(k))
	}
}
