package whatif

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// tierLaw is a reuse-gap law with a sized CPU tier of ratio times a pod's
// GPU KV: a median gap of 60 s, a GPU horizon of 20 s, gaps fixed in
// seconds (a = 0), so the hit falls as the rate rises.
func tierLaw(ratio float64) *prefill.HitModel {
	m := prefill.HitModel{HInf: 0.95, Mu: math.Log(60), Sigma: 1.5, HorizonSeconds: 20, FitCount: 4, K: 1, A: 0,
		Tiers: []prefill.HitTier{{Ratio: ratio}}}
	m.GPUHit, m.TotalHit, _ = m.HitAt(4, 1)
	return &m
}

// The saturating case at the law: a tier four times the GPU KV, a working
// set larger than both. At twice the fit's rate the hit falls, the pods
// compute more a request, and the knee is the fixed point under today's.
func TestTierKnee_SmallTierLowersTheKnee(t *testing.T) {
	m := tierLaw(4)
	tier := &TierHit{Model: m, FitRate: 8, Hit: m.TotalHit, Measured: true}
	const knee = 16.0
	k := TierKnee(knee, 4, tier)
	require.Equal(t, LimitDerived, k.Source)
	assert.Equal(t, BoundKVTier, k.By)
	assert.Less(t, k.Value, knee*0.95, "the tier's hit falls at the knee's rate: the knee falls")
	s, ok := m.ComputedScaleAtRate(4, 1, k.Value/tier.FitRate, tier.Hit)
	require.True(t, ok)
	assert.InDelta(t, knee, k.Value*s, 1e-6*knee, "the fixed point: the knee at the hit priced there")

	// Unmeasured, the same law is a lower bound at today's knee, and no
	// sized tier is not seen.
	tier.Measured = false
	assert.Equal(t, Limit{By: BoundKVTier, Value: knee, Source: LimitLowerBound}, TierKnee(knee, 4, tier))
	assert.True(t, math.IsNaN(TierKnee(knee, 4, &TierHit{Model: tierLaw(0), FitRate: 8, Measured: true}).Value))
	assert.True(t, math.IsNaN(TierKnee(knee, 4, nil).Value))
}

// The control at the law: a tier far larger than the working set holds
// every reused block at any rate, and the knee does not move.
func TestTierKnee_LargeTierHoldsTheKnee(t *testing.T) {
	m := tierLaw(1e5)
	k := TierKnee(16, 4, &TierHit{Model: m, FitRate: 8, Hit: m.TotalHit, Measured: true})
	require.Equal(t, LimitDerived, k.Source)
	assert.InDelta(t, 16, k.Value, 16*0.005)

	// Gaps that move with the rate (a = 1) hold the hit at any tier.
	small := tierLaw(4)
	small.A = 1
	assert.Equal(t, 16.0, TierKnee(16, 4, &TierHit{Model: small, FitRate: 8, Hit: small.TotalHit, Measured: true}).Value)
}

// tierRows is one cycle's four prefill pods at x times the base rate, each
// with the hit hit, a CPU tier of four times its GPU KV, a store rate that
// grows with its rate, and the KV residency histograms of tierLaw's law.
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
		rows = append(rows, domain.ReplicaMetrics{PodName: string(rune('a' + i)), Ready: true,
			RequestRate: r, RequestRateKnown: true, PrefillComputedTokenRate: r * il * (1 - hit), PrefillComputedTokenRateKnown: true,
			AvgInputTokensRecent: il,
			CachedTokenRateBySource: []domain.SourceRate{{Source: SourceDevice, Rate: r * il * gpuShare},
				{Source: SourceHost, Rate: r * il * (hit - gpuShare)}},
			KVReuseGapBuckets: gap, KVIdleBeforeEvictBuckets: idle, TotalKvCapacityTokens: 100000,
			KVTierTokens: 400000, KVTierBytes: 4e10,
			KVTransferRates: []domain.KVTransferRate{{Kind: domain.KVTransferOffloadStore, ByteRate: r * 1e8, SecondsRate: 0.01}}})
	}
	return rows
}

// tierWindow is twenty cycles from half the base rate to 2.4 times it,
// each at hit(x).
func tierWindow(hit func(x float64) float64) *PromptWindow {
	w := &PromptWindow{}
	at := time.Unix(0, 0)
	for i := range PromptWindowCycles {
		x := 0.5 + 0.1*float64(i)
		w.Note(tierRows(x, hit(x)), i, at.Add(time.Duration(i)*time.Minute))
	}
	return w
}

// tierPrefill is the window's fleet priced on its four pods.
func tierPrefill(w *PromptWindow) Prefill {
	prompt, _, _, _ := w.Prompt()
	return Prefill{VP: 100000, FixedLatency: 0.05, Imbalance: 1, Replicas: 4, PromptTokens: prompt}
}

// The saturating case end to end: the tier's hit falls as its store rate
// rises, the window reads the rise (an onset) and the elasticity, and the
// prefill knee falls under today's, named by the tier. On the parent commit
// none of this exists: Prefill has no Tier, and PrefillKnee there is the
// knee at the fit's hit, the figure asserted against here.
func TestPrefillKnee_TierWhoseHitFallsLowersIt(t *testing.T) {
	w := tierWindow(func(x float64) float64 { return 0.6 - 0.15*(x-1) })
	tiers, bytes, ok := w.TierSizes()
	require.True(t, ok)
	assert.Equal(t, []prefill.HitTier{{Ratio: 4}}, tiers)
	assert.Equal(t, 4e10, bytes)

	tier := w.TierHit(4)
	require.NotNil(t, tier)
	require.True(t, tier.Onset.Reached, "the computed share rose with the store rate")
	require.True(t, tier.Measured)
	assert.Less(t, tier.Model.A, 1.0)

	p := tierPrefill(w)
	today, ok := PrefillKnee(p).(Answer)
	require.True(t, ok)
	p.Tier = tier
	got, ok := PrefillKnee(p).(Answer)
	require.True(t, ok)
	t.Logf("today's prefill knee %.4g r/s, with the tier %.4g r/s (a %.2f)", today.Value, got.Value, tier.Model.A)
	assert.Less(t, got.Value, today.Value*0.95, "the knee moves below today's prefill knee")
	assert.Equal(t, []Bound{BoundKVTier}, got.Basis.BoundBy)
	assert.Equal(t, got.Value, got.Basis.TTFT.KneeRate)

	row := KVTierRow(w, p, today.Value)
	assert.Equal(t, LimitDerived, row.Knee.Source)
	assert.InDelta(t, got.Value/4, row.Knee.Value, 1e-9)
	assert.Equal(t, LimitMeasured, row.Onset.Source)
	assert.Equal(t, Limit{By: BoundKVTier, Value: 4e10, Source: LimitStated}, row.Full)
	assert.True(t, math.IsNaN(row.Utilization))
	assert.Greater(t, row.Use, 0.0)
}

// The control end to end: a tier whose hit holds at every rate (larger than
// the working set) shows no onset, its limit is a lower bound, and the knee
// and its bound do not move, to the bit.
func TestPrefillKnee_TierWhoseHitHoldsMovesNothing(t *testing.T) {
	w := tierWindow(func(float64) float64 { return 0.6 })
	tier := w.TierHit(4)
	require.NotNil(t, tier)
	assert.False(t, tier.Onset.Reached)
	assert.False(t, tier.Measured)
	assert.Equal(t, 1.0, tier.Model.A)

	p := tierPrefill(w)
	today := PrefillKnee(p)
	p.Tier = tier
	assert.Equal(t, today, PrefillKnee(p))

	row := KVTierRow(w, p, 10)
	assert.Equal(t, LimitLowerBound, row.Onset.Source)
	assert.NotEqual(t, LimitDerived, row.Knee.Source)
	assert.False(t, KneeOfResources([]ResourceRow{row}, Limit{By: BoundPrefillKnee, Value: 1e9, Source: LimitDerived}).AtLeast)
}

// A window whose rows state no tier has no tier law.
func TestTierHit_NoStatedTierIsNotSeen(t *testing.T) {
	w := &PromptWindow{}
	rows := tierRows(1, 0.6)
	for i := range rows {
		rows[i].KVTierTokens, rows[i].KVTierBytes = 0, 0
	}
	w.Note(rows, 0, time.Unix(0, 0))
	assert.Nil(t, w.TierHit(4))
	_, _, ok := w.TierSizes()
	assert.False(t, ok)
	assert.True(t, math.IsNaN(KVTierRow(w, tierPrefill(w), 1).Knee.Value))
}
