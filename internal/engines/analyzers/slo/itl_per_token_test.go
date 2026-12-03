package slo

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// speculating is vLLM with MTP proposing three draft tokens a step.
var speculating = capacity.EngineParams{Engine: inferenceengine.EngineVLLM, MaxNumSeqs: 256,
	SpeculativeConfig: `{"method":"mtp","num_speculative_tokens":3}`}

// A speculating decode row's ITL is a step's: read per token, it is divided
// by the tokens a step emits; a row with no counter offers no reading; a
// variant that does not speculate, and another variant's rows, are left as
// they are, and the input is not written.
func TestPerTokenRows_ReadsAStepAsItsTokens(t *testing.T) {
	rows := []domain.ReplicaMetrics{
		{VariantName: "d1", AvgITL: 0.033, AvgITLKnown: true, SpecAcceptedPerStep: 1.83, SpecAcceptedPerStepKnown: true},
		{VariantName: "d1", AvgITL: 0.033, AvgITLKnown: true},
		{VariantName: "p1", AvgITL: 0.033, AvgITLKnown: true, SpecAcceptedPerStep: 1.83, SpecAcceptedPerStepKnown: true},
	}
	got := perTokenRows(rows, "d1", &speculating)
	assert.InDelta(t, 0.033/2.83, got[0].AvgITL, 1e-12, "a step of 2.83 tokens: 1.83 accepted drafts")
	assert.False(t, got[1].AvgITLKnown, "no counter beside speculative flags: no reading")
	assert.Equal(t, rows[2], got[2], "another variant's row as it is")
	assert.Equal(t, 0.033, rows[0].AvgITL, "the input is not written")
	plain := perTokenRows(rows[1:2], "d1", &capacity.EngineParams{Engine: inferenceengine.EngineVLLM, MaxNumSeqs: 256})
	assert.Equal(t, rows[1:2], plain, "one token a step: as it is")
}

// With no router reading, the online learner anchors the TPOT on the decode
// engines' mean ITL: on a speculating fleet that is the step time over the
// tokens a step emits, the TPOT a request sees, not the step time itself.
func TestOnlineLatency_EngineAnchorIsPerToken(t *testing.T) {
	in := lightLoadCycle()
	in.RouterLatency = nil
	for i := range in.ReplicaMetrics {
		if in.ReplicaMetrics[i].VariantName == "d1" {
			in.ReplicaMetrics[i].AvgITL = 0.0283
			in.ReplicaMetrics[i].SpecAcceptedPerStep, in.ReplicaMetrics[i].SpecAcceptedPerStepKnown = 1.83, true
		}
	}
	run := func(params *capacity.EngineParams, counter bool) float64 {
		in := in
		in.ReplicaMetrics = append([]domain.ReplicaMetrics(nil), in.ReplicaMetrics...)
		for i := range in.ReplicaMetrics {
			in.ReplicaMetrics[i].SpecAcceptedPerStepKnown = counter && in.ReplicaMetrics[i].VariantName == "d1"
		}
		s := capacity.NewStore()
		s.Update("ns", "m", "d1", capacity.Record{EngineParams: params}, time.Now())
		a := New(fakeRouter{nil}, s)
		now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		a.now = func() time.Time { return now }
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchOnlineLatency: true}))
		a.BeginCycle()
		_, j, err := a.analyze(context.Background(), in)
		require.NoError(t, err)
		got := online(j.Published.Predicted)[constants.SLOObjectiveTPOT+"/"+constants.SLOStatisticMean]
		return got.Seconds
	}
	assert.InDelta(t, 0.010, run(&speculating, true), 1e-9, "28.3 ms a step of 2.83 tokens: 10 ms a token")
	assert.InDelta(t, 0.0283, run(&capacity.EngineParams{Engine: inferenceengine.EngineVLLM, MaxNumSeqs: 256}, false), 1e-9,
		"an engine that does not speculate, no counter: its ITL as it is")
}
