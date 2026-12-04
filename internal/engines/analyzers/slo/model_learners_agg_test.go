package slo

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// classTableTTFTModels is each TTFT model the planner's class table can name
// (whatif.ModelByClass), its fallbacks too, once each.
func classTableTTFTModels() []string {
	var models []string
	for _, e := range whatif.ModelByClass {
		for _, m := range []string{e.TTFT, e.TTFTFallback} {
			if m != "" && !slices.Contains(models, m) {
				models = append(models, m)
			}
		}
	}
	return models
}

// The controller's P/D learner fits no aggregated model
// (whatif.QueueRankMixtureAgg, the planner's --experimental-ttft=v2agg): its
// switches never ask Agg, and a window of aggregated pods (the both role)
// gives the P/D fit no fit, even where the both-role variant is handed to it
// as the prefill variant. Only SwitchV2AggChunked fits it, on a window with
// no prefill variant, through fitAggModel
// (TestModelLearners_TheAggregatedChunkedTTFT). With
// SwitchClassTable on, the table chooses the model, so each TTFT model the
// planner's table can name (whatif.ModelByClass, its fallbacks too) is
// chosen in turn by a test's table for the window's class, and none fits
// the aggregated model either.
func TestModelLearners_TheAggregatedModelIsOff(t *testing.T) {
	assert.False(t, modelMixtureSwitches.Agg)
	t0 := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	// Every switch but the window kept as steps (SwitchV2WindowEvidence),
	// whose refit fits the steps without the cycles' fit core the test
	// hooks; that path is held below, on the steps of the same window.
	every := map[string]bool{}
	for _, name := range ReplaySwitchNames() {
		every[name] = name != SwitchV2WindowEvidence
	}
	require.True(t, every[SwitchClassTable])
	tableModels := classTableTTFTModels()
	require.NotEmpty(t, tableModels)
	type run struct {
		sws   map[string]bool
		model string
	}
	runs := make([]run, 1, 1+len(tableModels))
	for _, m := range tableModels {
		runs = append(runs, run{sws: every, model: m})
	}
	for _, r := range runs {
		clk := clocktesting.NewFakePassiveClock(t0)
		a := tableOff(t, New(nil, nil).WithClock(clk).WithModelRefits(ModelRefitEvery, false))
		asked := emptyGateFits(a)
		require.NoError(t, a.SetSwitchesForReplay(r.sws))
		assert.False(t, a.mixtureSwitches().Agg, "switches %v", r.sws)
		if r.model != "" {
			// The gate's window reads R=agg (no serving prefill pods).
			a.classModels = []whatif.ClassModels{{Cell: whatif.MustClassCell("R=agg"), TTFT: r.model, Evidence: "test"}}
		}
		refitWithAFitInUse(t, a, clk, t0)
		require.NotEmpty(t, *asked, "model %q", r.model)
		for _, sw := range *asked {
			assert.False(t, sw.Agg, "switches %v, model %q", r.sws, r.model)
			assert.NotEqual(t, whatif.QueueRankMixtureAgg, sw.Model(), "switches %v, model %q", r.sws, r.model)
		}
	}

	row := domain.ReplicaMetrics{PodName: "a", VariantName: "agg", RequestRate: 2, RequestRateKnown: true, AvgPrefillTime: 0.2,
		AvgPrefillTimeKnown: true, AvgQueueTime: 0.01, AvgQueueTimeKnown: true, AvgTTFT: 0.3, AvgTTFTKnown: true, AvgInputTokens: 900,
		PrefillComputedTokenRate: 1200, PrefillComputedTokenRateKnown: true, AvgITL: 0.025, AvgITLKnown: true, KvUsageMean: 0.4,
		KvUsageMeanKnown: true, GenerationTokenRate: 500, GenerationTokenRateKnown: true, AvgOutputTokens: 250, EngineRanks: 1,
		Ready: true, ComputedTokensBuckets: []domain.LengthBucket{{UpperBound: 1000, Rate: 2}}}
	in := domain.AnalyzerInput{Namespace: "ns", ModelID: "m", ArrivalRate: 2, ReplicaMetrics: []domain.ReplicaMetrics{row},
		VariantStates: []domain.VariantReplicaState{{VariantName: "agg", Role: domain.RoleBoth}}}
	router := &domain.RouterLatency{WindowSeconds: 60, TTFTBuckets: []domain.LatencyBucket{{UpperBound: 0.5, Rate: 1.8},
		{UpperBound: 2, Rate: 2}, {UpperBound: math.Inf(1), Rate: 2}}, TTFTSumRate: 0.6, TTFTCountRate: 2}
	cycles := make([]whatif.FitCycle, 0, 240)
	for i := range 240 {
		cycles = append(cycles, whatif.FitCycleOf(in, router, t0.Add(time.Duration(i)*15*time.Second), "", "agg"))
	}
	require.True(t, cycles[0].Mixture.Aggregated, "the window is an aggregated fleet's")
	// nil: SwitchClassTable is off in New, so refitModel passes no choice.
	tt, _, _ := New(nil, nil).fitModel("ns", "m", "agg", "", cycles, nil, false, nil, nil)
	assert.Contains(t, tt.Abstained(), "aggregated fleet", "the learner's v2 does not fit an aggregated fleet")
	// The window kept as steps (SwitchV2WindowEvidence), and as its evidence
	// restores it, refuses it the same.
	steps := whatif.FitStepsOf(cycles, ModelStep)
	for i := range steps {
		steps[i] = whatif.KeptFitStep(steps[i])
	}
	tt, _, _ = New(nil, nil).fitModel("ns", "m", "agg", "", nil, steps, true, nil, nil)
	assert.Contains(t, tt.Abstained(), "aggregated fleet", "the learner's v2 does not fit an aggregated fleet's steps")
	for _, m := range tableModels {
		sel := choiceOf(whatif.ModelSelection{Model: m}, whatif.ModelSelection{})
		tt, _, _ = New(nil, nil).fitModel("ns", "m", "agg", "", cycles, nil, false, nil, sel)
		assert.Contains(t, tt.Abstained(), "aggregated fleet", "the table's %q does not fit an aggregated fleet", m)
		assert.Contains(t, sel.ttft.Reason, "aggregated fleet", "the choice of %q says why it abstained", m)
		// With both switches on, the table's choice is fitted on the steps
		// and priced as on the cycles: it abstains and says why.
		sel = choiceOf(whatif.ModelSelection{Model: m}, whatif.ModelSelection{})
		tt, _, _ = New(nil, nil).fitModel("ns", "m", "agg", "", nil, steps, true, nil, sel)
		assert.Contains(t, tt.Abstained(), "aggregated fleet", "the table's %q does not fit an aggregated fleet's steps", m)
		assert.Empty(t, sel.ttft.Model, "the table's %q, on the steps", m)
		assert.Contains(t, sel.ttft.Reason, "aggregated fleet", "the choice of %q says why it abstained on the steps", m)
	}
}
