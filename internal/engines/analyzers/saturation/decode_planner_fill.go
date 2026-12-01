package saturation

import (
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchDecodeAtPlannerFill is the replay switch that prices a decode replica
// at a fill read through the capacity planner's own reader (audit row 4,
// issue llm-d-incubation/llm-d-scaling-manager#169).
//
// Off (as shipped), a decode replica's capacity is min(k1, k2): the memory
// bound, or the compute bound learned from a saturated reading. k2 is a KV
// stock, and a decode fleet that saturated once at a low occupancy keeps that
// figure (docs/plans/analyzers/k2-capacity-model.md). On a client day decode's
// per-replica capacity fell from k1 (25.3M tokens) to a learned k2 (7.7M) and
// held decode at 10-11 replicas where the planner, which has no k2, sized a
// few.
//
// On, for a decode variant with a line of its own it may be held at
// (k2ITLDistrust, the rule SwitchK2BatchAtITLTarget reads), a replica's
// capacity is the KV it holds at the fill the planner's reader answers
// (fillOn), on a whatif.Decode of the variant's line, the policy's band,
// the fleet's KV per request and output length, and the replica's batch cap:
//
//   - with a TPOT objective (slo.tpot, the SLO analyzer listed), the fill
//     whatif.RateForTPOT answers: the line inverted at the mean TPOT, held to
//     the band and to the fill the batch cap lets a replica reach, with no
//     operating-point cap (the controller's scale-up threshold is its own
//     headroom);
//   - with none, the knee's fill (whatif.KneeRate): the band's top, or the
//     batch cap's fill below it, which is where the planner's decode limit
//     with no TPOT target is bound.
//
// The reader is the planner's; the inputs are the controller's own. A
// data-parallel decode whose line is read at its busiest rank is priced
// there, as the planner prices it, but on this cycle's ratio; the line is not
// read below the band, and the fleet's 5-minute shape is priced even while a
// shape change has mu on the short window.
//
// Never above k1. With no trusted line, or a refusal, the k1/k2 path stands.
//
// It can price a replica above a k2 learned from a saturated reading: that is
// the switch's purpose, and the risk it takes. k2 errs one way only (priced
// too high, tail latency breaks and does not recover), so what bounds the
// fill instead is the variant's own trusted line at the TPOT objective, or
// with none the band's top, the batch cap and the step budget. Validate on
// a window where decode saturated at a low occupancy before turning it on.
//
// k2 itself is not changed: it is computed, recorded and persisted as before,
// the capacity store keeps min(k1, k2), and so a variant priced from the store
// (no live row: parked, scaled to zero, the fallback path, a compatible
// sibling's clamp) is priced at k2 as before. Only a live replica's capacity
// this cycle reads the fill, and its row says so (ReplicaCapacity.PlannerFill:
// "planner-fill" in replica-capacity-summary). The idle-room guard still
// reads min(k1, k2) (pricedIdle).
//
// Off from the constructor, on in the planner (learnreplay.PlannerSwitches),
// which prices decode from the same reader.
const SwitchDecodeAtPlannerFill = "decode-at-planner-fill"

// boundPlannerFill is the replica-capacity-decision line's boundBy, and the
// replica-capacity-summary bound, where SwitchDecodeAtPlannerFill priced the
// replica.
const boundPlannerFill = "planner-fill"

// plannerPrice is what the planner's reader priced a decode replica at
// (decodePlannerPrice): the KV it holds at the fill, the fill, the Decode
// the reader answered it on, and whether the line's fill is the busiest
// rank's. The zero value is a replica the fill does not price.
type plannerPrice struct {
	// capacity is the KV, in tokens, the replica holds at fill: 0 where the
	// fill does not price it.
	capacity int64
	fill     float64
	decode   whatif.Decode
	// atBusiestRank says the line is read at the busiest rank, so its fill
	// axis is that rank's (BusiestRankFillFor) and decode's capacity the
	// replica's KV over the busiest-to-mean ratio.
	atBusiestRank bool
	// residence is the ratio the replica's mean resident KV is charged at
	// (decodeDemandResidence, SwitchDecodeDemandAtFillResidence), 0 where
	// the switch does not charge it.
	residence float64
}

// decodePlannerPrice is what a decode replica is priced at the planner's fill
// (SwitchDecodeAtPlannerFill): the KV, in tokens, it holds there, the fill and
// the Decode the reader answered it on (plannerPrice), or the zero value where
// that does not price it: the switch off, not decode, a line it may not be
// held at, a speculating engine whose line is per step, or a fill the reader
// refuses. kvReq and outputTokens are the fleet's shape, params the replica's
// engine.
//
// The batch cap is the one the derived k2 is priced at (pricingBatchCap, read
// without stamping its use) over the replica's engine ranks, always held to
// the batch the step budget runs (atStepBudget), whatever the step-budget
// switches say: the fill replaces k2, so it must not sell a batch the
// scheduler cannot run, and the hold only lowers it. A replica whose cap is
// unread (no engine parameters), or read as the default where the flag was
// set and could not be parsed, is not priced at the fill: the planner's
// reader refuses no cap (whatif.NoBatchCap), and the band's top alone would
// drop the one bound a learned k2 usually carries, so the k1/k2 path stands.
// Erring there costs replicas, not the SLO
// (docs/plans/analyzers/k2-capacity-model.md). Nor is a warm-pool bridge,
// whose KV is the pool engine's.
//
// A data-parallel replica whose line is read at its busiest rank
// (BusiestRankFillFor, SwitchMoEBusiestRank) is priced there, as the planner
// prices one (busiestRankCapacity, on VariantState.BusiestRankFill): its KV is
// divided by this cycle's busiest-to-mean fill ratio
// (domain.ReplicaMetrics.BusiestRankFillRatio) where one is read, since the
// fill the line answers is then the busiest rank's. A line read on the mean
// over the ranks answers a mean fill, which the replica's whole KV holds: its
// readings already carry the busiest rank's step at that mean, so dividing
// again would price the busiest rank twice.
func (c *cycle) decodePlannerPrice(rm domain.ReplicaMetrics, kvReq, outputTokens float64, params *capacity.EngineParams) plannerPrice {
	if !c.a.decodeAtPlannerFill || rm.TotalKvCapacityTokens <= 0 {
		return plannerPrice{}
	}
	variant := rm.VariantName
	if domain.CanonicalRole(c.rolesByVariant[variant]) != domain.RoleDecode {
		return plannerPrice{}
	}
	if why, ok := c.itlDistrust[variant]; !ok || why != "" {
		return plannerPrice{}
	}
	if params.SpeculatesPerStep() && !c.a.itlPerToken {
		return plannerPrice{}
	}
	if rm.FromWarmPool {
		// A bridge's KV is the pool engine's, its line and cap the variant's.
		return plannerPrice{}
	}
	batchCap := c.a.pricingBatchCapFor(c.input.Namespace, c.input.ModelID, variant, params,
		c.cfg.EnableBatchCapLearning, false)
	if batchCap.source == batchCapDefault && params.MaxNumSeqsUnresolved() {
		// The flag is set and unreadable: the default stands in for a cap
		// that may be lower.
		return plannerPrice{}
	}
	batchCap = atStepBudget(batchCap, params, true)
	if batchCap.perRank <= 0 {
		return plannerPrice{}
	}
	replicaCap := batchCap.perRank * int64(rm.Ranks())
	capacityTokens := float64(rm.TotalKvCapacityTokens)
	atBusiest := false
	if r, ok := rm.BusiestRankFillRatio(); ok && r > 1 && c.a.BusiestRankFillFor(params) {
		capacityTokens /= r
		atBusiest = true
	}
	d := plannerDecode(c.itlModels[variant], c.cfg, capacityTokens, kvReq, outputTokens, replicaCap)
	fill, ok := fillOn(d, sloTPOTTarget(c.cfg))
	if !ok {
		return plannerPrice{}
	}
	p := plannerPrice{capacity: int64(fill * capacityTokens), fill: fill, decode: d, atBusiestRank: atBusiest}
	p.residence = c.decodeDemandResidence(rm, p, params)
	return p
}

// plannerDecode is the whatif.Decode the planner's reader prices one replica
// of capacityTokens on line at, the band the policy's.
func plannerDecode(line itl.Model, cfg *config.ScalingPolicy, capacityTokens, kvReq, outputTokens float64,
	replicaCap int64) whatif.Decode {
	lo, hi := cfg.ITLBand()
	return whatif.Decode{
		Line: line, Band: whatif.FillBand{Lo: lo, Hi: hi}, CapacityTokens: capacityTokens,
		KVPerRequest: kvReq, OutputTokens: outputTokens, ReplicaCap: replicaCap, Replicas: 1,
	}
}

// fillOn is the fill the planner's reader answers on d: whatif.RateForTPOT's
// at a mean TPOT of tpot seconds, or with no objective (tpot 0)
// whatif.KneeRate's. ok is false where the reader refuses, or answers no fill
// in (0, 1].
func fillOn(d whatif.Decode, tpot float64) (float64, bool) {
	var res whatif.Result
	if tpot > 0 && !math.IsInf(tpot, 0) {
		res = whatif.RateForTPOT(d, whatif.RateQuery{Target: whatif.TPOTTarget{Seconds: tpot}, Headroom: 1})
	} else {
		res = whatif.KneeRate(d)
	}
	a, ok := res.(whatif.Answer)
	if !ok || !(a.Basis.Fill > 0) || a.Basis.Fill > 1 {
		return 0, false
	}
	return a.Basis.Fill, true
}
