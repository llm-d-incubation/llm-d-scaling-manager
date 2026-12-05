package learnreplay

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// specDecodeBudgetRecording is six cycles of a P/D decode variant "v" on two
// pods, MTP with num_speculative_tokens 3 and a step budget of 8192, each pod
// running 100 steps a second, each of the given count of requests, that
// accept one draft a step: 100 x requests x 2 tokens generated a second, every iteration in
// (4096, 8192]. accepted < 0 leaves the acceptance counter unread.
func specDecodeBudgetRecording(t *testing.T, requests, accepted float64) []byte {
	t.Helper()
	f := newFixture(replayAt)
	f.buf.Reset()
	rec := learnrec.New(f.buf, 0)
	f.attach(rec)
	rec.Record(learnrec.KindStart, replayAt, defaultStart())
	params := capacity.EngineParams{Engine: inferenceengine.EngineVLLM, MaxNumSeqs: 4096, MaxNumBatchedTokens: 8192,
		ChunkedPrefillEnabled: true, Image: "img:1", SpeculativeConfig: `{"method":"mtp","num_speculative_tokens":3}`}
	f.store.FileScaleTarget("ns", "m", "v", "H200", 1, params, false, replayAt)
	states := []domain.VariantReplicaState{
		{VariantName: "v", Role: domain.RoleDecode, AcceleratorName: "H200", GPUsPerReplica: 1, CurrentReplicas: 2}}
	steps := cumulativeSteps(0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 100)
	now := replayAt
	for range 6 {
		f.clk.SetTime(now)
		rows := make([]domain.ReplicaMetrics, 0, 2)
		for i := range 2 {
			rm := domain.ReplicaMetrics{PodName: fmt.Sprintf("v-%d", i), VariantName: "v", Ready: true,
				ReadySince: replayAt.Add(-time.Hour), KvCacheUsage: 0.4, KvCacheUsageKnown: true, KvUsageInstant: 0.4,
				KvUsageInstantKnown: true, AvgITL: 0.03, AvgITLKnown: true, TotalKvCapacityTokens: 100000,
				TokensInUse: 40000, AvgInputTokens: 1000, AvgOutputTokens: 500, RequestRate: 2, RequestRateKnown: true,
				IterationTokensBuckets: steps,
				GenerationTokenRate:    100 * requests * 2, GenerationTokenRateKnown: true}
			if accepted >= 0 {
				rm.SpecAcceptedPerStep, rm.SpecAcceptedPerStepKnown = accepted, true
			}
			rows = append(rows, rm)
		}
		_, err := f.sat.Analyze(context.Background(), domain.AnalyzerInput{ModelID: "m", Namespace: "ns",
			Config:        &config.ScalingPolicy{KvCacheThreshold: 0.8, ScaleUpThreshold: 0.85, ScaleDownBoundary: 0.7},
			VariantStates: states, ReplicaMetrics: rows})
		require.NoError(t, err)
		now = now.Add(15 * time.Second)
	}
	return bytes.Clone(f.buf.Bytes())
}

// Issue #533 item 2 through the replay: a speculating decode pool at its
// budget (2048 requests a step x (1 + 3) = 8192) binds with the planner's
// switches, read by what its steps scheduled, k from the engine's flags; the
// same pool at a quarter of it does not bind; the switch off (the
// controller's constructor) reads unknown, as before. A pool whose rows read
// no acceptance is unknown with its own reason.
func TestStateAt_ASpeculatingDecodePoolReadsTheTokensItsStepsScheduled(t *testing.T) {
	bindingOf := func(raw []byte, opts Options) capacity.StepBudgetBinding {
		t.Helper()
		st, err := StateAt(context.Background(), raw, opts, StateQuery{})
		require.NoError(t, err)
		require.Len(t, st.Variants, 1)
		return st.Variants[0].StepBudgetBinding()
	}
	off := Options{Switches: map[string]map[string]bool{PackageSaturation: {saturation.SwitchStepBudgetDecodeReading: false}}}

	full := specDecodeBudgetRecording(t, 2048, 1)
	on := bindingOf(full, Options{})
	assert.Equal(t, capacity.StepBudgetBinds, on.Class)
	assert.InDelta(t, 8192, on.ScheduledTokens, 1e-6)
	was := bindingOf(full, off)
	assert.Equal(t, capacity.StepBudgetUnknown, was.Class)
	assert.Equal(t, capacity.StepBudgetDecodeSteps, was.Reason)

	quarter := bindingOf(specDecodeBudgetRecording(t, 512, 1), Options{})
	assert.Equal(t, capacity.StepBudgetDoesNotBind, quarter.Class)
	assert.InDelta(t, 0.25, quarter.ScheduledShare, 1e-9)

	unread := bindingOf(specDecodeBudgetRecording(t, 2048, -1), Options{})
	assert.Equal(t, capacity.StepBudgetUnknown, unread.Class)
	assert.Equal(t, capacity.StepBudgetAcceptanceUnread, unread.Reason)
}

// The planner reads the decode pool's steps by default; the controller's
// constructor keeps it off (TestPlannerSwitches_OffFromTheConstructor).
func TestPlannerSwitches_TheStepBudgetDecodeReadingIsOn(t *testing.T) {
	on, set := PlannerSwitches()[PackageSaturation][saturation.SwitchStepBudgetDecodeReading]
	assert.True(t, set)
	assert.True(t, on)
}
