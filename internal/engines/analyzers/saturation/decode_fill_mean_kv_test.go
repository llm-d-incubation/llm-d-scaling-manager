package saturation

import (
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// meanKVRow is the budget decode pod holding the fraction mean of its cache
// on the minute's mean, read at a one-minute peak of peak.
func meanKVRow(mean, peak float64) domain.ReplicaMetrics {
	rm := budgetRow()
	total := float64(rm.TotalKvCapacityTokens)
	rm.TokensInUse = int64(peak * total)
	rm.KvCacheUsage = peak
	rm.KvUsageMean, rm.KvUsageMeanKnown = mean, true
	rm.KvUsageInstant, rm.KvUsageInstantKnown = mean, true
	return rm
}

// priceMeanKV prices rm with sw, at planner, what the planner's fill made
// of the replica.
func priceMeanKV(t *testing.T, rm domain.ReplicaMetrics, sw map[string]bool, planner plannerFillPrice) *capacity.ReplicaCapacity {
	t.Helper()
	store := capacity.NewStore()
	store.Update("test-ns", "test-model", rm.VariantName, capacity.Record{EngineParams: budgetParams()}, time.Now())
	a := NewSaturationAnalyzer(store)
	require.NoError(t, a.SetSwitchesForReplay(sw))
	cfg := &config.ScalingPolicy{KvCacheThreshold: 0.8, ScaleUpThreshold: 0.85, QueueLengthThreshold: 5}
	rc := a.computeReplicaCapacity(rm, cfg, tuningOf(cfg), "test-model", "test-ns", 32, domain.RoleDecode, "H100",
		outputKeys{k2: budgetOut, mu: budgetOut}, budgetOut, budgetIn, 0, whatif.DerivedMu{}, servedRates{}, false, false,
		replicaRouting{}, false, itlBatchBound{}, planner, logr.Discard())
	require.NotNil(t, rc)
	return rc
}

// A pod at a minute's mean of 10 % of its 32M tokens, read at a peak of
// 15 %: on, where the fill prices it, it is charged the mean; off (the
// negative control), the peak, as shipped. The fill's price is the same
// either way.
func TestDecodeFillMeanKV_ChargedTheMeanWhereTheFillPrices(t *testing.T) {
	rm := meanKVRow(0.10, 0.15)
	total := rm.TotalKvCapacityTokens
	fill := plannerFillPrice{capacity: total / 2}
	off := priceMeanKV(t, rm, map[string]bool{SwitchDecodeFillMeanKV: false}, fill)
	on := priceMeanKV(t, rm, map[string]bool{SwitchDecodeFillMeanKV: true}, fill)
	assert.Equal(t, rm.TokensInUse, off.ReplicaDemand, "off: the peak")
	assert.Equal(t, total/10, on.ReplicaDemand, "on: the mean")
	assert.Equal(t, off.EffectiveCapacity, on.EffectiveCapacity, "the price is the fill's either way")
	assert.Equal(t, off.ComputeBoundCapacity, on.ComputeBoundCapacity, "k2 keeps the peak")
}

// A peak past DecodeMeanKVPeakRatio times the mean is a peak the ordinary
// spread of a minute does not hold: it is charged at peak / ratio.
func TestDecodeFillMeanKV_APeakPastTheRatioIsStillCharged(t *testing.T) {
	rm := meanKVRow(0.10, 0.36)
	on := priceMeanKV(t, rm, map[string]bool{SwitchDecodeFillMeanKV: true}, plannerFillPrice{capacity: rm.TotalKvCapacityTokens / 2})
	assert.InDelta(t, float64(rm.TokensInUse)/DecodeMeanKVPeakRatio, float64(on.ReplicaDemand), 1)
	assert.Greater(t, on.ReplicaDemand, rm.TotalKvCapacityTokens/10)
}

// Only where the fill prices the replica, and only with a KV reading: a
// replica the k1/k2 path prices (no fill, or a recent saturation holding
// it), and one with neither a mean nor an instant reading, keep the peak.
func TestDecodeFillMeanKV_OnlyWhereTheFillPrices(t *testing.T) {
	on := map[string]bool{SwitchDecodeFillMeanKV: true}
	rm := meanKVRow(0.10, 0.15)
	assert.Equal(t, rm.TokensInUse, priceMeanKV(t, rm, on, plannerFillPrice{}).ReplicaDemand, "no fill")
	assert.Equal(t, rm.TokensInUse, priceMeanKV(t, rm, on, plannerFillPrice{heldBy: boundK2RecentSaturation}).ReplicaDemand,
		"held at k2 by a recent saturation")
	rm.KvUsageMeanKnown, rm.KvUsageInstantKnown = false, false
	assert.Equal(t, rm.TokensInUse, priceMeanKV(t, rm, on, plannerFillPrice{capacity: rm.TotalKvCapacityTokens / 2}).ReplicaDemand,
		"no KV reading")
}

func TestDecodeFillMeanKVAndWindow_ConstructorDefaults(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	fields := a.switchFields()
	for name, on := range map[string]bool{SwitchK2DerivedWindowMedian: true, SwitchDecodeFillMeanKV: false} {
		require.Contains(t, ReplaySwitchNames(), name)
		assert.Equal(t, on, *fields[name], name)
	}
}
