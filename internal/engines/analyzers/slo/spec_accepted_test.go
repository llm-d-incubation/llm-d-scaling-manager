package slo

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The v2 TPOT learner's cycle reads the store's k: switched on, the decode
// row's 4.5 drafts over k 3 give no decode group, and its output lengths are
// still read; off, the row is read as it is.
func TestSpecAcceptedAtMostK_TheV2LearnerReadsK(t *testing.T) {
	s := capacity.NewStore()
	spec := capacity.EngineParams{Engine: inferenceengine.EngineVLLM,
		SpeculativeConfig: `{"method":"mtp","num_speculative_tokens":3}`}
	s.Update("ns", "m", "d1", capacity.Record{EngineParams: &spec}, time.Now())
	cycle := func(on bool) whatif.FitCycle {
		t.Helper()
		a := New(nil, s)
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchSpecAcceptedAtMostK: on}))
		in, router := modelInputsCycle()
		in.ReplicaMetrics[1].SpecAcceptedPerStep, in.ReplicaMetrics[1].SpecAcceptedPerStepKnown = 4.5, true
		a.mu.Lock()
		defer a.mu.Unlock()
		_, c, _ := a.observeModelLocked(in, router, time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC))
		return c
	}
	off := cycle(false)
	require.Len(t, off.Decode.Groups, 1, "off: the row is read")
	assert.InDelta(t, 4.5, off.Decode.Groups[0].Accepted, 1e-12)

	on := cycle(true)
	assert.Empty(t, on.Decode.Groups, "on: 4.5 drafts over k 3 give no group")
	assert.NotEmpty(t, on.Decode.Output, "on: its output lengths are still read")
}

// The switch is off from the constructor: the controller's v2 TPOT model
// reads a row's accepted drafts as it is, as before.
func TestSpecAcceptedAtMostK_OffFromTheConstructor(t *testing.T) {
	a := New(nil, nil)
	fields := a.switchFields()
	require.Contains(t, fields, SwitchSpecAcceptedAtMostK)
	assert.False(t, *fields[SwitchSpecAcceptedAtMostK])
	assert.Contains(t, ReplaySwitchNames(), SwitchSpecAcceptedAtMostK)
	assert.Nil(t, a.maxAcceptedFor("ns", "m"), "off: nothing is held")
}

// On, each variant's k is its engine's num_speculative_tokens, read from
// the store; a variant with no record, or flags that do not speculate,
// reads 0, which withholds nothing.
func TestSpecAcceptedAtMostK_ReadsKFromTheStore(t *testing.T) {
	s := capacity.NewStore()
	spec := capacity.EngineParams{Engine: inferenceengine.EngineVLLM,
		SpeculativeConfig: `{"method":"mtp","num_speculative_tokens":3}`}
	plain := capacity.EngineParams{Engine: inferenceengine.EngineVLLM}
	s.Update("ns", "m", "spec", capacity.Record{EngineParams: &spec}, time.Now())
	s.Update("ns", "m", "plain", capacity.Record{EngineParams: &plain}, time.Now())
	a := New(nil, s)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchSpecAcceptedAtMostK: true}))
	k := a.maxAcceptedFor("ns", "m")
	require.NotNil(t, k)
	assert.Equal(t, 3, k("spec"))
	assert.Equal(t, 0, k("plain"))
	assert.Equal(t, 0, k("absent"))
}
