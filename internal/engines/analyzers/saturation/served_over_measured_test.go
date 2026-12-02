package saturation

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The served rule for a prefill key: past MaxRatio over the measurement it
// yields to what was served, and stays yielded down to ReturnRatio; at
// MaxRatio exactly, with a derived figure (measuredYield's), on another
// role, or on a reading that is no number it does not.
func TestServedOverMeasured_YieldsPastTheRatioOnPrefillOnly(t *testing.T) {
	tune := defaultTuning
	maxR, retR := tune.MuChoice.MaxRatio, tune.MuChoice.ReturnRatio
	require.Greater(t, retR, 1.0, "premise: the return ratio is a band above the measurement")
	require.Greater(t, maxR, retR, "premise: the ratio is above its return")
	low := throughputReading{rate: 1}
	none := whatif.DerivedMu{}
	fresh := func() *SaturationAnalyzer { return NewSaturationAnalyzer(capacity.NewStore()) }

	a := fresh()
	got := a.servedOverMeasured("k", domain.RolePrefill, none, low, 1.01*maxR, tune)
	assert.True(t, got.yields, "served past the ratio, no derived figure: the measurement yields")
	assert.True(t, got.started, "the first cycle past the ratio starts the yield")
	assert.InDelta(t, 1.01*maxR, got.rate, 1e-12)

	assert.False(t, fresh().servedOverMeasured("k", domain.RolePrefill, none, low, maxR, tune).yields,
		"at the ratio exactly the measurement prices")
	assert.True(t, fresh().servedOverMeasured("k", domain.RolePrefill, whatif.DerivedMu{OK: true}, low, 1.01*maxR, tune).yields,
		"a derived figure of 0 is none")
	assert.False(t, fresh().servedOverMeasured("k", domain.RolePrefill, whatif.DerivedMu{OK: true, Rate: 2}, low, 10*maxR, tune).yields,
		"a derived figure is measuredYield's to give way to")
	for _, role := range []string{domain.RoleDecode, domain.RoleBoth, ""} {
		assert.False(t, fresh().servedOverMeasured("k", role, none, low, 10*maxR, tune).yields,
			"role %q: with no line the measurement stands", role)
	}
	for _, bad := range []float64{math.NaN(), math.Inf(1), 0, -1} {
		assert.False(t, fresh().servedOverMeasured("k", domain.RolePrefill, none, low, bad, tune).yields,
			"served %v is no rate to yield to", bad)
		assert.False(t, fresh().servedOverMeasured("k", domain.RolePrefill, none, throughputReading{rate: bad}, 10*maxR, tune).yields,
			"a measurement of %v is no window", bad)
	}
}

// Latched: once yielded the measurement stays yielded while served is past
// ReturnRatio, and a served rate hovering about MaxRatio starts the yield
// once, not every other cycle.
func TestServedOverMeasured_LatchesAtTheReturnRatio(t *testing.T) {
	tune := defaultTuning
	maxR, retR := tune.MuChoice.MaxRatio, tune.MuChoice.ReturnRatio
	low := throughputReading{rate: 1}
	a := NewSaturationAnalyzer(capacity.NewStore())
	yield := func(served float64) servedYield {
		return a.servedOverMeasured("k", domain.RolePrefill, whatif.DerivedMu{}, low, served, tune)
	}
	mid := (maxR + retR) / 2
	assert.False(t, yield(mid).yields, "unlatched, between the ratios: the measurement prices")
	require.True(t, yield(1.01*maxR).started)
	got := yield(mid)
	assert.True(t, got.yields, "latched, between the ratios: still yielded")
	assert.False(t, got.started, "a held yield is no new start")
	assert.False(t, yield(0.99*retR).yields, "under the return ratio the latch lets go")
	assert.False(t, yield(mid).yields, "let go, between the ratios: the measurement prices again")

	// A window restored or brought back is not the one the latch was set on:
	// between the ratios it prices its measurement.
	require.True(t, yield(1.01*maxR).started)
	a.mu.Lock()
	a.unknownLatchLocked("k")
	a.mu.Unlock()
	assert.False(t, yield(mid).yields, "a replaced window inherited the served yield's latch")

	require.Greater(t, 0.9*maxR, retR, "premise: the hover's low cycles sit above the return ratio")
	b := NewSaturationAnalyzer(capacity.NewStore())
	starts, flips, last := 0, 0, false
	for i := range 20 {
		served := 0.9 * maxR
		if i%2 == 1 {
			served = 1.1 * maxR
		}
		got := b.servedOverMeasured("k", domain.RolePrefill, whatif.DerivedMu{}, low, served, tune)
		if got.started {
			starts++
		}
		if i > 0 && got.yields != last {
			flips++
		}
		last = got.yields
	}
	assert.Equal(t, 1, starts, "a served rate hovering at the ratio started the yield more than once")
	assert.Equal(t, 1, flips, "the priced mu flipped with a served rate hovering at the ratio")
}

// Through Analyze: prefill learns mu at 3.2 req/s while its pods are full
// and queued, then the same pods serve 8 req/s unqueued and under the KV
// line, so no sample displaces the window. Prefill has no derived figure,
// so before this rule nothing guarded the window and mu stayed at 3.2
// against pods each completing 8.
func TestServedOverMeasured_PrefillThroughAnalyze(t *testing.T) {
	const served = 8.0
	h := newObserveHarness(t, &capacity.EngineParams{Engine: inferenceengine.EngineVLLM})
	states := []domain.VariantReplicaState{
		{VariantName: "decode", Role: domain.RoleDecode, AcceleratorName: "H100", CurrentReplicas: 1, GPUsPerReplica: 1},
		{VariantName: muPrefill, Role: domain.RolePrefill, AcceleratorName: "H100", CurrentReplicas: 2, GPUsPerReplica: 1},
	}
	mu := func(rows []domain.ReplicaMetrics, cycles int) float64 {
		var res *domain.AnalyzerResult
		for range cycles {
			var err error
			res, err = h.a.Analyze(h.ctx, makeAnalyzerInput(rows, states))
			require.NoError(t, err)
			h.clock = h.clock.Add(15 * time.Second)
		}
		for _, vc := range res.VariantCapacities {
			if vc.VariantName == muPrefill && vc.ServiceRate != nil {
				return vc.ServiceRate.Rate
			}
		}
		return 0
	}
	require.InEpsilon(t, muRequests, mu(muComputedHitRows(), 20), 1e-6, "premise: the window learned 3.2 req/s")

	faster := muComputedHitRows()
	for i := range faster {
		if faster[i].VariantName != muPrefill {
			continue
		}
		faster[i].QueueLength = 0
		faster[i].TokensInUse = 40_000
		faster[i].KvCacheUsage = 0.25
		faster[i].RequestRate = served
		faster[i].PrefillComputedTokenRate = served * muComputed
	}
	got := mu(faster, 4)
	t.Logf("prefill mu after the pods serve %.1f unqueued: %.3f", served, got)
	assert.InEpsilon(t, served, got, 1e-6, "mu yields to what a pod serves, past the ratio over the window")
}
