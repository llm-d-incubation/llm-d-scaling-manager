package saturation

import (
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/shape"
)

// SwitchK2ResidentKV is the replay switch for the KV the derived k2 (P3)
// prices a resident request at.
//
// The derived k2 is a batch times the KV each request in it holds:
// nSteady x ranks x (I + D*O/2), I and O the means of the requests that
// completed. Demand is the KV the replica holds now. Where a running request
// holds more than its prompt and output -- a sparse-attention indexer's keys,
// a speculative draft model's KV, prompts longer among the requests running
// than among those that completed -- the two are in different units: on a
// client P/D decode (sparse attention, MTP) the tokens in use over the
// running requests read 282,000 a request against an I + O/2 of 100,600,
// 2.9x on the mean KV and 4.5x on the one-minute peak demand charges. k2 then
// reads the batch's KV about 3x low, and the occupancy against it 3x high.
//
// The derived mu and the GPS check already price a resident request at that
// reading (SwitchKVPerRequestHitsResident, SwitchKVPerRequestAboveContext,
// withResidentKV), and the capacity planner prices decode at it
// (kvPerRequest, "measured, above the context"). On, the derived k2 takes the
// same figure: the fleet shape's KVreq after withResidentKV, where it is
// above I + D*O/2. With no reading, or one under it, the k2 is as before, so
// on never prices a request at less KV than off and the k2 never falls.
//
// Raising k2 orders fewer replicas, and the derived k2's batch is the step
// budget's throughput ceiling, with no latency term: alone, this switch
// sizes a decode for throughput, not for its TPOT target.
// SwitchK2BatchAtPlannerLine holds that batch to the target. Off from the
// constructor.
const SwitchK2ResidentKV = "k2-resident-kv"

// estimateCapacityAtCapResident is estimateCapacityAtCapBudget with the KV a
// resident request holds priced at residentKV where that is above
// I + D*O/2 (SwitchK2ResidentKV); a residentKV of 0, or one not above it, is
// estimateCapacityAtCapBudget. Only the KV per request moves: the batch is
// the budget's, as before.
func estimateCapacityAtCapResident(params *capacity.EngineParams, batchCap int64, avgInput, avgOutput, dispersion float64,
	budget stepBudget, residentKV float64) int64 {
	base := estimateCapacityAtCapBudget(params, batchCap, avgInput, avgOutput, dispersion, budget)
	if base <= 0 || !finiteNonNegative(residentKV) {
		return base
	}
	if !(dispersion >= 1) || math.IsInf(dispersion, 0) {
		dispersion = 1
	}
	perRequest := avgInput + dispersion*avgOutput/2
	if !(perRequest > 0) || !(residentKV > perRequest) {
		return base
	}
	nSteady := float64(batchCap)
	if params != nil {
		nSteady = steadyBatch(float64(params.EffectiveMaxBatchedTokens), float64(batchCap), avgInput, avgOutput, budget)
	}
	k2 := nSteady * residentKV
	if !(k2 < math.MaxInt64/2) {
		return base
	}
	return max(base, int64(k2))
}

// k2ResidentKV is the KV the derived k2 prices a resident request at this
// cycle (SwitchK2ResidentKV): the fleet shape's KVreq, which pricingShapes
// has already priced at the running requests' reading (withResidentKV); 0
// with the switch off.
func (c *cycle) k2ResidentKV(fleetShape shape.Shape) float64 {
	if !c.a.k2ResidentKV {
		return 0
	}
	return fleetShape.KVreq
}
