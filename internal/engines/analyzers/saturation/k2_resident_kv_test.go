package saturation

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// The derived k2 is a batch times the KV a request in it holds. The batch is
// the budget's: 24.6 requests a rank on budgetParams (decode_budget_test.go).
// Priced at I + O/2 = 80,350 each, a rank holds 1,977,846 tokens; a reading
// of 267,000 a running request prices it at 24.6 x 267,000. A reading at or
// under I + O/2, or none, is the k2 as before: the switch never lowers it.
func TestK2ResidentKV_TheBatchIsPricedAtTheReading(t *testing.T) {
	p := budgetParams()
	b := decodeStepBudget(budgetRow(), domain.RoleDecode, p)
	base := estimateCapacityAtCapBudget(p, 64, budgetIn, budgetOut, 1, b)
	require.Equal(t, int64(1_977_846), base, "premise: the budget's batch at I + O/2")
	nSteady := steadyBatch(256, 64, budgetIn, budgetOut, b)

	assert.Equal(t, int64(nSteady*267_000), estimateCapacityAtCapResident(p, 64, budgetIn, budgetOut, 1, b, 267_000))
	assert.Equal(t, base, estimateCapacityAtCapResident(p, 64, budgetIn, budgetOut, 1, b, 0), "no reading")
	assert.Equal(t, base, estimateCapacityAtCapResident(p, 64, budgetIn, budgetOut, 1, b, 50_000), "under I + O/2")
	assert.Equal(t, base, estimateCapacityAtCapResident(p, 64, budgetIn, budgetOut, 1, b, budgetIn+budgetOut/2), "at it")
	assert.Equal(t, int64(0), estimateCapacityAtCapResident(p, 0, budgetIn, budgetOut, 1, b, 267_000), "no cap, no k2")
}

// residentBudgetRow is budgetRow read at an instant fill of 0.2, inside the
// ITL band the reading is taken in, with 24 requests running in its 6.4M
// tokens: 266,667 a request, 3.3x its context, as a client P/D decode reads
// (sparse-attention keys and MTP draft KV beside the prompt).
func residentBudgetRow() domain.ReplicaMetrics {
	rm := budgetRow()
	rm.RunningRequests = 24
	rm.KvUsageInstant, rm.KvUsageInstantKnown = 0.2, true
	return rm
}

// Through Analyze: off, the P3 k2 prices each request at I + O/2, as before
// (the negative control); on, at the KV the fleet's running requests hold,
// so the replica is priced about 3.3x higher, never above k1.
func TestK2ResidentKV_ThroughAnalyze(t *testing.T) {
	// Under the band's bottom no reading is taken, on or off.
	low := budgetRow()
	low.RunningRequests = 12
	low.KvUsageInstant, low.KvUsageInstantKnown = 0.1, true
	assert.Equal(t, 7_911_384.0, decodeBudgetCapacityOf(t, map[string]bool{SwitchK2ResidentKV: true}, low), "under the band: as before")
	run := func(on bool) float64 {
		return residentBudgetCapacity(t, map[string]bool{SwitchK2ResidentKV: on})
	}
	off, on := run(false), run(true)
	assert.Equal(t, 7_911_384.0, off, "off: the k2 as before")
	k1 := float64(memoryBound(budgetRanks*budgetKVPerRank, 0.8))
	perRequest := 0.2 * budgetRanks * float64(budgetKVPerRank) / 24
	assert.InDelta(t, min(k1, off*perRequest/(budgetIn+budgetOut/2)), on, 4, "on: each request at its reading")
	assert.Greater(t, on, 3*off)
}

// residentBudgetCapacity is decodeBudgetCapacity on residentBudgetRow.
func residentBudgetCapacity(t *testing.T, sw map[string]bool) float64 {
	t.Helper()
	return decodeBudgetCapacityOf(t, sw, residentBudgetRow())
}

// The switch is off from the constructor.
func TestK2ResidentKV_OffFromTheConstructor(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	fields := a.switchFields()
	require.Contains(t, fields, SwitchK2ResidentKV)
	assert.False(t, *fields[SwitchK2ResidentKV])
}
