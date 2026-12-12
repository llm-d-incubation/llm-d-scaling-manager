package slo

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// The analyzer's keeper reads a LeaderWorkerSet group engine by engine, and
// keeps each engine's reading at its replica's sequences, as the planner's
// does: whatif.Decode reads the floor by count at a replica's sequences.
// Four engines at 3 sequences each are a replica at 12, not 3.
func TestTPOTBelowBand_AGroupsEnginesAreKeptAtTheReplicasSequences(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	clk := clocktesting.NewFakePassiveClock(t0)
	store := capacity.NewStore()
	store.Update("ns", "m", "d1", capacity.Record{EngineParams: &capacity.EngineParams{Engine: inferenceengine.EngineVLLM}}, t0)
	a := New(nil, store).WithClock(clk).WithModelRefits(365*24*time.Hour, false)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTPOTBelowBand: true}))
	in, router := modelInputsCycle()
	in.Config = &config.ScalingPolicy{}
	d := &in.ReplicaMetrics[1]
	require.Equal(t, "d1", d.VariantName, "premise: the decode row")
	engines := make([]domain.EngineReading, 4)
	for i := range engines {
		engines[i] = domain.EngineReading{PodName: d.PodName + string(rune('a'+i)), EngineRanks: 1,
			KvUsageInstant: 0.04, KvUsageInstantKnown: true, AvgITL: 0.02, AvgITLKnown: true,
			RunningRequests: 3, RunningRequestsKnown: true}
	}
	engines[0].PodName = d.PodName
	d.GroupEngines, d.EngineRanks, d.RunningRequests = engines, 4, 12
	d.KvUsageInstant, d.KvUsageInstantKnown = 0.04, true
	for i := range 30 {
		clk.SetTime(t0.Add(time.Duration(i) * 15 * time.Second))
		a.beginCycle()
		a.ObserveModelInputs(in, router)
	}
	w := a.models[reportModel("ns", "m")]
	require.NotNil(t, w)
	readings, sequences := w.below.Evidence("d1").BelowBand()
	require.NotEmpty(t, readings, "premise: the engines are kept")
	for _, n := range sequences {
		assert.InDelta(t, 12, n, 1e-12, "four engines at 3 sequences: a replica at 12")
	}
}
