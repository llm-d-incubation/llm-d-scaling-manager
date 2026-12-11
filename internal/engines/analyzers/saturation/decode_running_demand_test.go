package saturation

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// runningRow is the budget decode pod as a replica of the recorded P/D hour
// read it: 8 sequences running at a mean prompt of 69.8k tokens and output
// of 1575, charged 1.73M tokens at its busiest rank's peak scaled.
func runningRow() domain.ReplicaMetrics {
	rm := budgetRow()
	rm.TokensInUse = 1_730_000
	rm.RunningRequests, rm.RunningRequestsKnown = 8, true
	rm.AvgInputTokens, rm.AvgOutputTokens = 69_800, 1_575
	return rm
}

// On, the replica is charged its 8 sequences at 69.8k + 1575 / 2 tokens,
// a third of the peak; off (the negative control), the peak, as shipped. k2
// is the same either way.
func TestDecodeDemandAtRunning_ChargedTheSequencesItRuns(t *testing.T) {
	rm := runningRow()
	off := priceMeanKV(t, rm, map[string]bool{SwitchDecodeDemandAtRunning: false}, plannerFillPrice{})
	on := priceMeanKV(t, rm, map[string]bool{SwitchDecodeDemandAtRunning: true}, plannerFillPrice{})
	assert.Equal(t, rm.TokensInUse, off.ReplicaDemand, "off: the peak")
	assert.Equal(t, int64(564_700), on.ReplicaDemand, "on: 8 x (69800 + 787.5)")
	assert.Equal(t, off.ComputeBoundCapacity, on.ComputeBoundCapacity, "k2 keeps the peak")
	assert.Equal(t, off.EffectiveCapacity, on.EffectiveCapacity, "the price is the same")
}

// It only ever lowers the charge, and only with the readings it needs: a
// batch whose sequences hold more than the peak, an unread running count,
// and an unread prompt keep the charge as shipped.
func TestDecodeDemandAtRunning_OnlyLowers(t *testing.T) {
	on := map[string]bool{SwitchDecodeDemandAtRunning: true}
	rm := runningRow()
	rm.RunningRequests = 40
	assert.Equal(t, rm.TokensInUse, priceMeanKV(t, rm, on, plannerFillPrice{}).ReplicaDemand, "more than the peak")
	rm = runningRow()
	rm.RunningRequestsKnown = false
	assert.Equal(t, rm.TokensInUse, priceMeanKV(t, rm, on, plannerFillPrice{}).ReplicaDemand, "no running count")
	rm = runningRow()
	rm.AvgInputTokens = 0
	assert.Equal(t, rm.TokensInUse, decodeRunningDemand(rm, rm.TokensInUse), "no prompt")
	assert.Equal(t, int64(0), decodeRunningDemand(domain.ReplicaMetrics{RunningRequestsKnown: true, AvgInputTokens: 100}, 5),
		"an empty batch holds nothing")
}

func TestDecodeDemandAtRunning_OffFromTheConstructor(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	require.Contains(t, ReplaySwitchNames(), SwitchDecodeDemandAtRunning)
	assert.False(t, *a.switchFields()[SwitchDecodeDemandAtRunning])
}
