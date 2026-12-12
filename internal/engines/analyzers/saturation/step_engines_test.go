package saturation

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// stepEnginesCycle is a decode cycle priced at a pooled eps of 0.3 under the
// analytic p95 tail, its input the one row rm.
func stepEnginesCycle(t *testing.T, rm domain.ReplicaMetrics) *cycle {
	t.Helper()
	c := fillGateCycle(t, map[string]bool{SwitchTPOTAnalyticTail: true}, domain.RoleDecode, "", true)
	stepShareAt(c.a, stepShareT0)
	c.a.capacityStore.Update("ns", "m", "v", capacity.Record{AcceleratorName: "H100", GpuCount: 4}, stepShareT0)
	ws := []PriorWindowSnapshot{
		{Accelerator: "H100", GPUs: 4, Model: "m", RunStart: stepShareT0.Add(-3 * time.Hour), StepShare: 0.25, StepShareIdentified: true, At: stepShareT0},
		{Accelerator: "H100", GPUs: 4, Model: "m", RunStart: stepShareT0.Add(-2 * time.Hour), StepShare: 0.35, StepShareIdentified: true, At: stepShareT0},
	}
	require.Equal(t, 2, c.a.restoreLearnedState(LearnedState{PriorWindows: ws, Seed: true}).PriorWindows)
	require.InDelta(t, 0.3, c.a.StepShare("ns", "m", "v", domain.RoleDecode), 1e-12, "premise: the pooled eps")
	c.cfg.SLO.TPOT.Percentile = 95
	c.input.ReplicaMetrics = []domain.ReplicaMetrics{rm}
	return c
}

// A LeaderWorkerSet decode group of four engines, each with a quarter of its
// KV, read engine by engine: eps is learned on the engines' rows, so the
// mean TPOT a p95 target allows is one engine's, the figure a one-engine
// replica of a quarter of the KV is sized at. Read at the group's whole
// sequences, pi1 and the tail's batch were four times an engine's.
func TestStepEngines_AGroupIsSizedAsItsEngines(t *testing.T) {
	const kvReq = 40_000
	quarter := makeReplicaMetrics("e", "v", 25_000, 376_480/4, 0, 1000, 500)
	group := fillGateRow()
	for w := range 4 {
		e := makeReplicaMetrics(fmt.Sprintf("p0-%d", w), "v", 25_000, 376_480/4, 0, 1000, 500)
		group.GroupEngines = append(group.GroupEngines, domain.EngineReadingOf(e))
	}
	one := stepEnginesCycle(t, quarter).tpotMeanTarget(quarter, kvReq, 500, nil)
	four := stepEnginesCycle(t, group).tpotMeanTarget(group, kvReq, 500, nil)
	whole := stepEnginesCycle(t, fillGateRow()).tpotMeanTarget(fillGateRow(), kvReq, 500, nil)
	t.Logf("mean TPOT a p95 of 32 ms allows: one engine of a quarter %.4f ms, a group of four %.4f ms, one engine of the whole KV %.4f ms",
		1e3*one, 1e3*four, 1e3*whole)
	require.NotEqual(t, one, whole, "premise: an engine's batch prices another mean than the group's")
	assert.InDelta(t, one, four, 1e-12, "four engines: one engine's mean")
}
