package saturation

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// A P/D fleet whose prefill pods take most of their prefix from a tier the
// GPU hit rate does not count (an offload tier or a KV connector): each pod
// completes muRequests req/s of muPrompt-token prompts, the GPU cache reads
// muGPUHit, and the engines compute muComputed tokens a request, a quarter
// of what the GPU hit rate leaves (muPrompt x (1 - muGPUHit) = 6000).
const (
	muRequests = 3.2
	muPrompt   = 50_000.0
	muGPUHit   = 0.88
	muComputed = 1_500.0
	// muPrefill is the prefill variant's name.
	muPrefill = "prefill"
)

// muComputedHitRows is one cycle's rows: a decode pod and two prefill pods,
// each full and queued past the threshold, so its rate is a saturated
// reading.
func muComputedHitRows() []domain.ReplicaMetrics {
	rows := make([]domain.ReplicaMetrics, 0, 3)
	rows = append(rows, makeReplicaMetrics("decode-0", "decode", 5000, 16000, 0, 4000, 500))
	for _, pod := range []string{"prefill-0", "prefill-1"} {
		pre := makeReplicaMetrics(pod, muPrefill, 140_000, 160_000, 8, muPrompt, 1)
		pre.Ready = true
		pre.AvgInputTokensRecent = muPrompt
		pre.PrefixCacheHitRate = muGPUHit
		pre.RequestRate, pre.RequestRateKnown = muRequests, true
		pre.PrefillComputedTokenRate, pre.PrefillComputedTokenRateKnown = muRequests*muComputed, true
		rows = append(rows, pre)
	}
	return rows
}

var muComputedHitRoles = map[string]string{"decode": domain.RoleDecode, muPrefill: domain.RolePrefill}

// The role's computed hit counts every tier, the GPU's alone does not, and
// decode's rows are not read.
func TestFleetComputedHitRate_CountsEveryTier(t *testing.T) {
	rows := muComputedHitRows()
	got, ok := fleetComputedHitRate(rows, muComputedHitRoles)
	require.True(t, ok)
	assert.InDelta(t, 1-muComputed/muPrompt, got, 1e-9)
	assert.InDelta(t, muGPUHit, fleetPrefixHitRate(rows, muComputedHitRoles), 1e-9)

	// A decode row that carries a computed series is still not read.
	rows[0].Ready = true
	rows[0].AvgInputTokensRecent = muPrompt
	rows[0].RequestRate, rows[0].RequestRateKnown = 10, true
	rows[0].PrefillComputedTokenRate, rows[0].PrefillComputedTokenRateKnown = 10*muPrompt, true
	got, ok = fleetComputedHitRate(rows, muComputedHitRoles)
	require.True(t, ok)
	assert.InDelta(t, 1-muComputed/muPrompt, got, 1e-9, "a decode row moved prefill's computed hit")

	// One prefill row that reads no computed tokens beside one that does:
	// the hit is the reading row's. Not Ready, a row is not read at all.
	rows[1].PrefillComputedTokenRateKnown = false
	got, ok = fleetComputedHitRate(rows, muComputedHitRoles)
	require.True(t, ok)
	assert.InDelta(t, 1-muComputed/muPrompt, got, 1e-9)
	rows[2].Ready = false
	_, ok = fleetComputedHitRate(rows, muComputedHitRoles)
	assert.False(t, ok, "a prefill row that is not Ready was read")

	// Computed tokens with no one-minute prompt are no computed hit.
	rows = muComputedHitRows()
	for i := range rows {
		rows[i].AvgInputTokensRecent = 0
	}
	_, ok = fleetComputedHitRate(rows, muComputedHitRoles)
	assert.False(t, ok, "no one-minute prompt: the caller keeps the GPU hit rate")

	rows = muComputedHitRows()
	for i := range rows {
		rows[i].PrefillComputedTokenRateKnown = false
	}
	_, ok = fleetComputedHitRate(rows, muComputedHitRoles)
	assert.False(t, ok, "no prefill row reads the computed tokens: the caller keeps the GPU hit rate")
}

// What a prefill pod served, in the requests/s its mu is measured in, is
// the rate it completes at the computed hit; at the GPU hit it reads a
// quarter of it, a mu no pod could be serving under.
func TestPrefillMuComputedHit_ServedIsWhatAPodCompletes(t *testing.T) {
	rows := muComputedHitRows()
	tune := defaultTuning
	served := func(hit float64) float64 {
		return tune.servedBounds(rows, muComputedHitRoles, 5, 0.8, 1, muPrompt, 1, hit)[muPrefill].max
	}
	hit, ok := fleetComputedHitRate(rows, muComputedHitRoles)
	require.True(t, ok)
	assert.InEpsilon(t, muRequests, served(hit), 1e-6)
	assert.InEpsilon(t, muRequests*muComputed/(muPrompt*(1-muGPUHit)), served(fleetPrefixHitRate(rows, muComputedHitRoles)), 1e-6)
}

// Through Analyze: the prefill pods, full and queued, are read saturated
// every cycle, and mu is the 3.2 req/s each completes. Keyed at the GPU hit
// rate, as the controller shipped before, it read a quarter of that, which
// the throughput floor divided the arrival rate by.
func TestPrefillMuComputedHit_ThroughAnalyze(t *testing.T) {
	h := newObserveHarness(t, &capacity.EngineParams{Engine: inferenceengine.EngineVLLM})
	states := []domain.VariantReplicaState{
		{VariantName: "decode", Role: domain.RoleDecode, AcceleratorName: "H100", CurrentReplicas: 1, GPUsPerReplica: 1},
		{VariantName: muPrefill, Role: domain.RolePrefill, AcceleratorName: "H100", CurrentReplicas: 2, GPUsPerReplica: 1},
	}
	var res *domain.AnalyzerResult
	for range 20 {
		var err error
		res, err = h.a.Analyze(h.ctx, makeAnalyzerInput(muComputedHitRows(), states))
		require.NoError(t, err)
		h.clock = h.clock.Add(15 * time.Second)
	}
	var mu float64
	for _, vc := range res.VariantCapacities {
		if vc.VariantName == muPrefill {
			require.NotNil(t, vc.ServiceRate, "premise: prefill reports a service rate")
			mu = vc.ServiceRate.Rate
		}
	}
	require.Positive(t, mu, "premise: no prefill variant in the result")
	t.Logf("prefill mu: %.3f req/s; each pod completes %.1f; at the GPU hit it read %.3f",
		mu, muRequests, muRequests*muComputed/(muPrompt*(1-muGPUHit)))
	assert.InEpsilon(t, muRequests, mu, 1e-6, "mu is what a saturated pod completes")
}

// Through Analyze: the scheduler queue's prefill charge takes the discount
// mu is keyed and converted at, so the floor's quotient is a replica count
// (prefill_hitrate_symmetry_test.go). A queue of n requests is charged n
// prompts of the model's mean length at the computed hit, not at the GPU
// hit, four times as many tokens here.
func TestPrefillMuComputedHit_SchedulerQueueChargedAtTheComputedHit(t *testing.T) {
	const queued = 100
	states := []domain.VariantReplicaState{
		{VariantName: "decode", Role: domain.RoleDecode, AcceleratorName: "H100", CurrentReplicas: 1, GPUsPerReplica: 1},
		{VariantName: muPrefill, Role: domain.RolePrefill, AcceleratorName: "H100", CurrentReplicas: 2, GPUsPerReplica: 1},
	}
	h := newObserveHarness(t, &capacity.EngineParams{Engine: inferenceengine.EngineVLLM})
	in := makeAnalyzerInput(muComputedHitRows(), states)
	in.SchedulerQueue = &domain.SchedulerQueueMetrics{QueueSize: queued}
	_, err := h.a.Analyze(h.ctx, in)
	require.NoError(t, err)
	// The charge the floor divides by mu, as the cycle logs it.
	var charge float64
	found := 0
	prefillCharge := regexp.MustCompile(`"prefill"=([0-9.e+-]+)`)
	for _, l := range h.lines {
		if !strings.Contains(l, `"scheduler-queue-demand"`) {
			continue
		}
		m := prefillCharge.FindStringSubmatch(l)
		require.Len(t, m, 2, "premise: the queue line carries prefill's charge: %s", l)
		charge, err = strconv.ParseFloat(m[1], 64)
		require.NoError(t, err)
		found++
	}
	require.Equal(t, 1, found, "premise: the cycle logged its scheduler-queue demand once")
	// The queue's prompt is the model's mean (computeModelWorkloadAverages),
	// read from the helper the charge reads, not retyped here.
	avgInput, _, _ := computeModelWorkloadAverages(muComputedHitRows(), muComputedHitRoles)
	t.Logf("prefill charge for %d queued: %.0f tokens; at the GPU hit it would be %.0f", queued, charge,
		queued*avgInput*(1-muGPUHit))
	assert.InEpsilon(t, queued*avgInput*muComputed/muPrompt, charge, 1e-6, "the queue is charged at the computed hit")
}
