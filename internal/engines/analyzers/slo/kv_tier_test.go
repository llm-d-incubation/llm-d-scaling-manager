package slo

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// tierRows is one cycle's four prefill pods at x times the base rate with
// the hit hit, a CPU tier four times their GPU KV and a store rate that
// grows with the rate (whatif's TestPrefillKnee_TierWhoseHitFallsLowersIt
// holds the same fleet).
func tierRows(x, hit float64) []domain.ReplicaMetrics {
	const il, gpuShare = 10000.0, 0.2
	f := func(g float64) float64 { return 0.95 * 0.5 * math.Erfc(-(math.Log(g)-math.Log(60))/1.5/math.Sqrt2) }
	var gap []domain.LatencyBucket
	for e := 0.05; e < 2000; e *= 1.2 {
		gap = append(gap, domain.LatencyBucket{UpperBound: e, Rate: f(min(e, 20))})
	}
	idle := []domain.LatencyBucket{{UpperBound: 10, Rate: 0}, {UpperBound: 30, Rate: 1}, {UpperBound: math.Inf(1), Rate: 1}}
	rows := make([]domain.ReplicaMetrics, 0, 4)
	for i := range 4 {
		r := 2 * x
		rows = append(rows, domain.ReplicaMetrics{PodName: string(rune('a' + i)), VariantName: "p", Ready: true,
			RequestRate: r, RequestRateKnown: true, PrefillComputedTokenRate: r * il * (1 - hit), PrefillComputedTokenRateKnown: true,
			AvgInputTokensRecent:  il,
			ComputedTokensBuckets: []domain.LengthBucket{{UpperBound: 8000, Rate: r * 0.5}, {UpperBound: math.Inf(1), Rate: r}},
			CachedTokenRateBySource: []domain.SourceRate{{Source: whatif.SourceDevice, Rate: r * il * gpuShare},
				{Source: whatif.SourceHost, Rate: r * il * (hit - gpuShare)}},
			KVReuseGapBuckets: gap, KVIdleBeforeEvictBuckets: idle, TotalKvCapacityTokens: 100000,
			KVTierTokens: 400000, KVTierBytes: 4e10,
			KVTransferRates: []domain.KVTransferRate{{Kind: domain.KVTransferOffloadStore, ByteRate: r * 1e8, SecondsRate: 0.01}}})
	}
	return rows
}

// The switch: off from the constructor, no tier is read and the knee is
// today's. On, the analyzer reads the tier's law from its own prompt
// window, the one the planner keeps the same way, and the knee it prices
// through ttftFleet is whatif's on that law: the planner's figure on the
// same learned state, read at the cycle's rate. The tier's hit falls with
// its store rate here, so the knee falls under today's and names the tier.
func TestPlannerKVTier_TheSwitch(t *testing.T) {
	a := New(nil, nil)
	assert.False(t, a.plannerKVTier, "off from the constructor")
	key := ttftWindowKey("ns", "m", "p")
	at := time.Unix(0, 0)
	var last []domain.ReplicaMetrics
	for i := range whatif.PromptWindowCycles {
		x := 0.5 + 0.1*float64(i)
		last = tierRows(x, 0.6-0.15*(x-1))
		a.promptSpread(key, last, at.Add(time.Duration(i)*time.Minute), 0)
	}
	assert.Nil(t, a.tierHit(key, 4, nil), "off: no tier is read")

	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchPlannerKVTier: true}))
	tier := a.tierHit(key, 4, nil)
	require.NotNil(t, tier)
	require.True(t, tier.Measured)
	planner := a.prompts[key].window.Clone().TierHit(4)
	require.NotNil(t, planner)
	assert.Equal(t, planner.Model, tier.Model, "one law from one window")
	assert.Equal(t, planner.FitRate, tier.FitRate)
	assert.InDelta(t, 4*2*2.4, tier.PromptRate, 1e-9, "read at the cycle's rate")

	in := ttftInputs{base: whatif.Prefill{VP: 100000, FixedLatency: 0.05}, pods: 4, prompt: 10000 * (1 - (0.6 - 0.15*1.4))}
	today, _ := ttftFleet(in, 4)
	before, ok := whatif.PrefillKnee(today.Prefill).(whatif.Answer)
	require.True(t, ok)
	in.tier = tier
	fl, _ := ttftFleet(in, 4)
	require.Same(t, tier, fl.Prefill.Tier)
	got, ok := whatif.PrefillKnee(fl.Prefill).(whatif.Answer)
	require.True(t, ok)
	assert.Less(t, got.Value, before.Value)
	assert.Equal(t, []whatif.Bound{whatif.BoundKVTier}, got.Basis.BoundBy)
	assert.Equal(t, whatif.TierKnee(before.Value, 4, tier).Value, got.Value, "whatif's function, the planner's")
}

// The hold switch: off from the constructor, and with it off the tier law is
// the GPU residency law's tier mode, as before. On, the analyzer notes the
// decode rows' reuse gaps into the prefill's prompt window and prices the
// tier's hold law from that window: the planner's law on the same window.
func TestPlannerKVTierHold_TheSwitch(t *testing.T) {
	a := New(nil, nil)
	assert.False(t, a.plannerKVTierHold, "off from the constructor")
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchPlannerKVTier: true}))
	key := ttftWindowKey("ns", "m", "p")
	at := time.Unix(0, 0)
	decode := []domain.ReplicaMetrics{{PodName: "d", VariantName: "d", Ready: true,
		KVReuseGapBuckets: []domain.LatencyBucket{{UpperBound: 10, Rate: 1}, {UpperBound: math.Inf(1), Rate: 1}}}}
	for i := range whatif.PromptWindowCycles {
		x := 0.5 + 0.1*float64(i)
		a.promptSpread(key, tierRows(x, 0.6-0.15*(x-1)), at.Add(time.Duration(i)*time.Minute), 0)
		a.tierHit(key, 4, decode)
	}
	off := a.tierHit(key, 4, decode)
	require.NotNil(t, off)
	assert.Nil(t, off.Hold, "off: the residency law's tier mode")
	assert.Equal(t, whatif.GapSourceTierPod, a.prompts[key].window.Clone().TierHoldHit(4).Hold.GapSource,
		"off: no decode gap was noted")

	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchPlannerKVTier: true, SwitchPlannerKVTierHold: true}))
	a.cycle++
	a.promptSpread(key, tierRows(2.5, 0.6-0.15*1.5), at.Add(time.Hour), 0)
	on := a.tierHit(key, 4, decode)
	require.NotNil(t, on)
	require.NotNil(t, on.Hold)
	assert.Equal(t, whatif.GapSourceSession, on.Hold.GapSource, "on: the decode rows' gaps")
	planner := a.prompts[key].window.Clone().TierHoldHit(4)
	require.NotNil(t, planner)
	assert.Equal(t, planner.Hold.Reusable, on.Hold.Reusable, "one law from one window")
	assert.Equal(t, planner.FitRate, on.FitRate)
}
