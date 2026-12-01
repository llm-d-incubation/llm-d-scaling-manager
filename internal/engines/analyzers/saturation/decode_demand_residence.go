package saturation

import (
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchDecodeDemandAtFillResidence is the replay switch that charges a
// decode replica priced at the planner's fill (SwitchDecodeAtPlannerFill)
// the resident KV it would hold at that fill, by Little's law, rather than
// the KV it holds today (issue llm-d-incubation/llm-d-scaling-manager#169).
//
// Off (as shipped), a replica is charged its one-minute peak KV
// (ReplicaMetrics.TokensInUse) against a capacity at the planner's fill,
// which is a mean: the ITL line is fitted on the mean fill over the minute
// its ITL is read in. On a production P/D replay of 11 decode replicas the
// peak ran 1.30 to 1.75 times the mean (median 1.50). A mean alone
// undersizes, though: at the TPOT objective a request is resident longer
// than at today's step time, and the planner prices that, its resident KV
// lambda x residence(TPOT at the fill) x KV per request. The controller did
// not.
//
// On, where the fill prices the replica with a TPOT objective, the resident
// half of its demand is its mean resident KV (KvUsageForITL times its KV)
// times residence at the fill over residence now (decodeDemandResidence):
// the planner's Little's-law demand on the controller's live inputs, since
// the mean over residence now is the replica's arrival rate times its KV per
// request. Both residences are the planner's (whatif.Decode.ResidenceAt) at
// the planner's mean TPOT (whatif.Decode.MeanTPOT); now is the shorter of the
// line at today's fill and the replica's measured ITL, and the ratio is
// never under 1. Each of those errs toward more demand: k2 errs one way only
// (docs/plans/analyzers/k2-capacity-model.md), and a residence read long
// lowers the charge.
//
// A replica whose busiest rank's queue reads saturated
// (QueueLengthThreshold) is never charged less than it is off: a saturation
// the fill does not explain is a reading the line misses, and the charge it
// implies stands (residenceCharge). The waiting queue's footprint is added
// as before, and a routing that charges the instant reading
// (residentCharge) caps the rescaled charge as it caps the peak.
//
// Off, with no TPOT objective, or where the fill does not price the replica,
// the charge is the one shipped, unchanged. Off from the constructor, on in
// the planner (learnreplay.PlannerSwitches), whose decode demand it copies.
const SwitchDecodeDemandAtFillResidence = "decode-demand-at-fill-residence"

// Why a replica's resident charge is what it is under
// SwitchDecodeDemandAtFillResidence: the replica-capacity-decision line's
// demandBy.
const (
	// demandByResidence is the mean resident KV carried to the fill's
	// residence.
	demandByResidence = "fill-residence"
	// demandBySaturated is the charge as shipped, held because the replica
	// reads saturated and the rescaled charge was under it.
	demandBySaturated = "saturated-held"
)

// decodeDemandResidence is the ratio a decode replica's mean resident KV is
// charged at under SwitchDecodeDemandAtFillResidence: the planner's residence
// at the fill p priced over the residence now, at least 1, or 0 where the
// switch does not charge it (off, no fill, no TPOT objective, no fill read
// now, or a residence the reader gives no positive figure for).
//
// Now is the shorter of two readings of today's step time on p's Decode: the
// line's mean TPOT at the replica's fill (KvUsageForITL, the busiest rank's
// where the line is read there), and the replica's measured ITL where it is
// per token (a speculating engine's is per step, and is not read). A line
// read at the band's bottom under a fill below it reads today long, and a
// measured step slower than the line is the line's miss: either would
// shorten the ratio, the direction that under-orders.
func (c *cycle) decodeDemandResidence(rm domain.ReplicaMetrics, p plannerPrice, params *capacity.EngineParams) float64 {
	if !c.a.decodeDemandAtFillResidence || p.capacity <= 0 {
		return 0
	}
	tpot := sloTPOTTarget(c.cfg)
	if !(tpot > 0) || math.IsInf(tpot, 0) {
		return 0
	}
	kNow := rm.KvUsageForITL()
	if p.atBusiestRank {
		kNow = rm.BusiestRankKvUsageForITL()
	}
	if !(kNow > 0) || kNow > 1 {
		return 0
	}
	return residenceRatio(p.decode, p.fill, kNow, measuredStep(rm, params))
}

// residenceRatio is d's residence at fill over its residence now, at least
// 1: now at the mean TPOT the line reads at kNow, or at measured where that
// is shorter (measured 0 is none). 0 where either residence is not a
// positive, finite figure.
func residenceRatio(d whatif.Decode, fill, kNow, measured float64) float64 {
	atFill := d.ResidenceAt(d.MeanTPOT(fill))
	now := d.ResidenceAt(d.MeanTPOT(kNow))
	if measured > 0 && whatif.Finite(measured) {
		now = min(now, d.ResidenceAt(measured))
	}
	if !(atFill > 0) || !(now > 0) || !whatif.Finite(atFill) || !whatif.Finite(now) {
		return 0
	}
	return max(atFill/now, 1)
}

// measuredStep is the replica's measured ITL in seconds where it is a per
// token reading, 0 otherwise: unknown, or a speculating engine's per-step
// time.
func measuredStep(rm domain.ReplicaMetrics, params *capacity.EngineParams) float64 {
	if !rm.AvgITLKnown || !(rm.AvgITL > 0) || params.SpeculatesPerStep() {
		return 0
	}
	return rm.AvgITL
}

// residenceCharge is the resident KV a decode replica is charged under
// SwitchDecodeDemandAtFillResidence at ratio p.residence, and why
// (demandByResidence, demandBySaturated): its mean resident KV times the
// ratio, capped by routing as residentCharge caps the peak, and never under
// shipped, the charge as shipped, where its busiest rank's queue reads
// saturated. With no ratio it is shipped, and why is "".
func residenceCharge(rm domain.ReplicaMetrics, p plannerPrice, shipped int64, cfg *config.ScalingPolicy,
	routing replicaRouting) (int64, string) {
	if !(p.residence > 0) || rm.TotalKvCapacityTokens <= 0 {
		return shipped, ""
	}
	mean := rm.KvUsageForITL() * float64(rm.TotalKvCapacityTokens)
	charge := residentCharge(rm, int64(math.Ceil(mean*p.residence)), rm.TotalKvCapacityTokens, routing)
	if cfg.QueueLengthThreshold > 0 && float64(rm.BusiestRankQueue()) >= cfg.QueueLengthThreshold && charge < shipped {
		return shipped, demandBySaturated
	}
	return charge, demandByResidence
}
