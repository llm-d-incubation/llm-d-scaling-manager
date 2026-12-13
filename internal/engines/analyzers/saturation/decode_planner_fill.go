package saturation

import (
	"math"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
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
// (plannerFill), on a whatif.Decode of the variant's line, the policy's band,
// the fleet's KV per request and output length, and the replica's batch cap:
//
//   - with a TPOT objective (slo.tpot, the SLO analyzer listed), the fill
//     whatif.RateForTPOT answers: the line inverted at the mean TPOT, held to
//     the band and to the fill the batch cap lets a replica reach, under the
//     planner's operating-point cap at the saturation analyzer's scale-up
//     threshold, the headroom the controller divides demand by
//     (plannerFill: the headroom is applied once, as the planner applies
//     it);
//   - with none, the knee's fill (whatif.KneeRate): the band's top, or the
//     batch cap's fill below it, which is where the planner's decode limit
//     with no TPOT target is bound.
//
// The reader is the planner's; the inputs are the controller's own. A
// data-parallel decode whose line is read at its busiest rank is priced
// there, as the planner prices it, on the ratio the planner reads
// (noteBusiestRatios). The line is
// read below the band as the planner reads it: on its tier, down to the floor
// the variant's readings below the band give (whatif.BelowBandOf, kept by
// the planner's admission, itl.BelowBandKeeper: noteDecodeBelowBand), so a
// target at or under the line at the band's bottom is priced where the
// planner prices it rather than refused. The fleet's 5-minute shape is
// priced even while a shape change has mu on the short window.
//
// The replica is priced in the KV its requests hold at today's ITL
// (residenceScale): the planner sizes a rate by Little's law at the fill's
// ITL, and the controller's demand is the KV its requests hold now, so the
// fill's KV is carried to today's step time before the two are compared.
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
// And it never overrides a k2 while the variant is still saturating: a
// decode variant that read saturated within the policy's
// analyzerTuning.plannerRules.recentSaturation (30 minutes by default) is
// priced at min(k1, k2), and its replica-capacity-decision line says
// boundBy=k2-recent-saturation (recentDecodeSaturation). A reading is
// saturated when a Ready replica's busiest-rank queue is at or over
// queueLengthThreshold, or its preemption rate is above zero. The fill takes
// over only once the variant has gone the whole window without one.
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

// boundBatchCapUnresolved is the replica-capacity-decision line's boundBy
// where SwitchDecodeAtPlannerFill would have priced the replica and its
// engine's --max-num-seqs is set and could not be read: the k1/k2 path
// stands (decodePlannerPrice), and the line says so. The capacity planner
// prices the same replica at the default and flags it BatchCapUnresolved.
const boundBatchCapUnresolved = "batch-cap-unresolved"

// boundK2RecentSaturation is the replica-capacity-decision line's boundBy
// where SwitchDecodeAtPlannerFill would have priced the replica and its
// variant's recent saturation held it at min(k1, k2) (decodePlannerPrice).
const boundK2RecentSaturation = "k2-recent-saturation"

// boundTargetNearFloor is the replica-capacity-decision line's boundBy
// where SwitchDecodeAtPlannerFill would have priced the replica and the
// planner's reader refused the TPOT target as within the line's own error
// of its floor (whatif.TargetNearFloor): the k1/k2 path stands, as the
// planner refuses the same target on the same reading.
const boundTargetNearFloor = "target-near-floor"

// plannerFillPrice is what SwitchDecodeAtPlannerFill made of one replica:
// capacity, the KV it holds at the planner's fill, or 0 where the fill does
// not price it; and heldBy, the boundBy naming why the k1/k2 path stands
// where the fill would have priced it, "" otherwise.
//
// atMost says capacity is a ceiling on the k1/k2 figure, not a figure in
// its place: the knee's point priced it, its safe edge was not read
// (kneeEdgeUnread). The replica is priced at the stricter of the two
// (withPlannerFill), and its demand is charged at the peak.
type plannerFillPrice struct {
	capacity int64
	heldBy   string
	atMost   bool
}

// withPlannerFill is the replica's effective capacity and boundBy once
// planner is applied to the k1/k2 figure (effective, named bound) under
// k1: the planner's figure in its place, never above k1; with
// planner.atMost the lower of the two; with no figure, the k1/k2 figure,
// named by the guard that held it there where one did. pricedAtFill says
// the planner's figure set the capacity.
func withPlannerFill(k1, effective int64, bound string, planner plannerFillPrice) (capacity int64, by string, pricedAtFill bool) {
	switch {
	case planner.capacity > 0 && planner.atMost:
		if planner.capacity < effective {
			return planner.capacity, boundPlannerFill, true
		}
		return effective, bound, false
	case planner.capacity > 0:
		return min(k1, planner.capacity), boundPlannerFill, true
	case planner.heldBy != "":
		return effective, planner.heldBy, false
	}
	return effective, bound, false
}

// decodePlannerPrice is decodePlannerCapacity, held at k1/k2 for a variant
// whose decode read saturated within the recent-saturation window (fillHeld).
// The guard is asked only where the fill would price the replica, so
// boundBy=k2-recent-saturation names exactly the replicas it held.
func (c *cycle) decodePlannerPrice(rm domain.ReplicaMetrics, kvReq, outputTokens float64, params *capacity.EngineParams) plannerFillPrice {
	tokens := c.decodePlannerCapacity(rm, kvReq, outputTokens, params)
	switch {
	case tokens > 0 && c.fillHeld[rm.VariantName]:
		return plannerFillPrice{heldBy: boundK2RecentSaturation}
	case tokens > 0 && c.fillRefusal == kneeEdgeUnread:
		return plannerFillPrice{capacity: tokens, atMost: true}
	case c.fillRefusal == whatif.TargetNearFloor:
		return plannerFillPrice{heldBy: boundTargetNearFloor}
	case tokens == 0 && c.fillApplies(rm, params) && c.fillCapUnresolved(rm.VariantName, params):
		return plannerFillPrice{heldBy: boundBatchCapUnresolved}
	}
	return plannerFillPrice{capacity: tokens}
}

// recentDecodeSaturation records this cycle's saturated decode readings and
// returns the decode variants that read saturated within cfg's
// recent-saturation window (config.ScalingPolicy.PlannerFillRecentSaturation),
// this cycle included: SwitchDecodeAtPlannerFill's guard. A reading is
// saturated when a Ready replica's busiest-rank queue is at or over
// queueLengthThreshold, as roleSaturated reads the queue, or its engines
// preempted (a preemption rate read and above zero). Unlike roleSaturated,
// the KV need not be full: a decode that queues at a low occupancy is the
// compute-bound case k2 exists for. Nil, and nothing recorded, with the
// switch off.
func (a *SaturationAnalyzer) recentDecodeSaturation(namespace, modelID string, rows []domain.ReplicaMetrics,
	rolesByVariant map[string]string, cfg *config.ScalingPolicy) map[string]bool {
	if !a.decodeAtPlannerFill {
		return nil
	}
	prefix := namespace + "|" + modelID + "|"
	now := a.now()
	window := cfg.PlannerFillRecentSaturation()
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, rm := range rows {
		if !rm.Ready || domain.CanonicalRole(rolesByVariant[rm.VariantName]) != domain.RoleDecode {
			continue
		}
		preempting := rm.PreemptionRateKnown && rm.PreemptionRate > 0
		if rm.BusiestRankQueue() >= int(cfg.QueueLengthThreshold) || preempting {
			// The trailing separator keeps "v" from matching "v2" (dropVariantLocked).
			a.decodeFillSaturatedAt[prefix+rm.VariantName+"|"] = now
		}
	}
	held := map[string]bool{}
	for variant, role := range rolesByVariant {
		if domain.CanonicalRole(role) != domain.RoleDecode {
			continue
		}
		if at, ok := a.decodeFillSaturatedAt[prefix+variant+"|"]; ok && now.Sub(at) <= window {
			held[variant] = true
		}
	}
	return held
}

// decodeFillMemo is what SwitchDecodeAtPlannerFill keeps of one model's
// decode across cycles, and when the model was last read (seen): each
// variant's readings below the band, kept by the admission the planner's
// replay and the slo analyzer run (itl.BelowBandKeeper); and, for a
// variant whose line is read at its busiest rank, its busiest/mean rank fill
// ratios, kept by the planner's rule (itl.BusiestRatios, noteBusiestRatios).
type decodeFillMemo struct {
	below  itl.BelowBandKeeper
	ratios itl.BusiestRatios
	seen   time.Time
}

// decodeFillMemoLocked is the model key's memo, made where there is none,
// read at now. Callers hold a.mu.
func (a *SaturationAnalyzer) decodeFillMemoLocked(key string, now time.Time) *decodeFillMemo {
	m := a.decodeFillReads[key]
	if m == nil {
		m = &decodeFillMemo{}
		a.decodeFillReads[key] = m
	}
	m.seen = now
	return m
}

// noteDecodeBelowBand keeps the cycle's readings below the band and returns
// each decode variant's floor below the band (whatif.BelowBandOf), the
// floor the planner's reader reads the line down to: SwitchDecodeAtPlannerFill
// prices the fill on it, as the planner prices decode on the floor its
// replay kept (learnreplay's lineSamples, by the same admission). Each
// serving row of a variant that is not prefill is read at the fill its line
// pairs with (BusiestRankKvUsageForITL where BusiestRankFillFor, else
// KvUsageForITL), against the policy's band bottom and steady gate, per
// token as the line is (domain.ITLStep). A pod unread for the line's horizon
// is forgotten (itl.BelowBandKeeper.ForgetPodsBefore), as the slo analyzer
// forgets one. The keeper also counts the sequences each replica ran
// (mostSequences), the ceiling a mu on the class prior is held to
// (SwitchDecodeClassPrior, priorAtMeasuredSequences). Nil, and nothing
// kept, with both switches off.
func (a *SaturationAnalyzer) noteDecodeBelowBand(namespace, modelID string, rows []domain.ReplicaMetrics,
	rolesByVariant map[string]string, cfg *config.ScalingPolicy) map[string]whatif.BelowBand {
	if !a.decodeAtPlannerFill && !a.decodeClassPrior {
		return nil
	}
	bottom, _ := cfg.ITLBand()
	steady := cfg.ITLSteadiness()
	// The engine of each variant first: the store takes its own lock.
	steps, busiest := map[string]domain.ITLStep{}, map[string]bool{}
	for _, rm := range rows {
		if _, done := steps[rm.VariantName]; done {
			continue
		}
		params := engineParamsFor(a, namespace, modelID, rm.VariantName)
		steps[rm.VariantName], busiest[rm.VariantName] = params.ITLStep(), a.BusiestRankFillFor(params)
	}
	now := a.now()
	key := namespace + "|" + modelID
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.decodeFillMemoLocked(key, now)
	m.below.ForgetPodsBefore(now.Add(-itl.DefaultObservationMaxAge))
	for _, rm := range rows {
		if !prefill.Serving(rm) || domain.CanonicalRole(rolesByVariant[rm.VariantName]) == domain.RolePrefill {
			continue
		}
		k := rm.KvUsageForITL()
		if busiest[rm.VariantName] {
			k = rm.BusiestRankKvUsageForITL()
		}
		m.below.Note(rm, k, steps[rm.VariantName], now, steady, bottom)
	}
	out := map[string]whatif.BelowBand{}
	for variant, role := range rolesByVariant {
		if domain.CanonicalRole(role) == domain.RoleDecode {
			out[variant] = whatif.BelowBandOf(m.below.Evidence(variant))
		}
	}
	return out
}

// mostSequences is, per decode variant, the most sequences its replicas
// ran on average in any one cycle the model's keeper read
// (itl.BelowBandKeeper.MostSequences, noted by noteDecodeBelowBand), the
// planner's State.MeasuredSequences from the same keeper. Nil where
// nothing is kept.
func (a *SaturationAnalyzer) mostSequences(namespace, modelID string, rolesByVariant map[string]string) map[string]float64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.decodeFillReads[namespace+"|"+modelID]
	if m == nil {
		return nil
	}
	out := map[string]float64{}
	for variant, role := range rolesByVariant {
		if domain.CanonicalRole(role) == domain.RoleDecode {
			out[variant] = m.below.MostSequences(variant)
		}
	}
	return out
}

// fillSaturationHorizon is how long decodeFillSaturatedAt keeps a stamp: past
// the longest recent-saturation window a policy may set
// (config.MaxTuningDuration), and never before variantTimeout. A stamp swept
// inside its window would read as no recent saturation and price the variant
// at the fill.
func fillSaturationHorizon(variantTimeout time.Duration) time.Duration {
	return max(variantTimeout, config.MaxTuningDuration.Duration())
}

// decodePlannerCapacity is the KV, in tokens, a decode replica holds at the
// planner's fill (SwitchDecodeAtPlannerFill), or 0 where that does not price
// it: the switch off, not decode, a line it may not be held at, a speculating
// engine whose line is per step, or a fill the reader refuses. kvReq and
// outputTokens are the fleet's shape, params the replica's engine.
//
// The batch cap is the one the derived k2 is priced at (pricingBatchCap, read
// without stamping its use) over the replica's engine ranks (engineRanks:
// the count the collector read, else the ranks the flags run, as the mu and
// the k2 are priced at), always held to
// the batch the step budget runs (atStepBudget), whatever the step-budget
// switches say: the fill replaces k2, so it must not sell a batch the
// scheduler cannot run, and the hold only lowers it. A replica whose cap is
// unread (no engine parameters), or read as the default where the flag was
// set and could not be parsed, is not priced at the fill: the planner's
// reader refuses no cap (whatif.NoBatchCap), and the band's top alone would
// drop the one bound a learned k2 usually carries, so the k1/k2 path stands.
// Erring there costs replicas, not the SLO
// (docs/plans/analyzers/k2-capacity-model.md). An unparsed flag is named on
// the replica's decision line (boundBy=batch-cap-unresolved); the planner,
// which always answers, prices the default and flags the figure
// BatchCapUnresolved, so both say the cap was not read. Nor is a warm-pool
// bridge, whose KV is the pool engine's.
//
// A data-parallel replica whose line is read at its busiest rank
// (BusiestRankFillFor, SwitchMoEBusiestRank) is priced there, as the planner
// prices one (busiestRankCapacity, on VariantState.BusiestRankFill): its KV is
// divided by the variant's busiest-to-mean fill ratio, the median of its
// loaded rows' as the planner reads it (noteBusiestRatios), where one is
// kept, since the fill the line answers is then the busiest rank's. A line read on the mean
// over the ranks answers a mean fill, which the replica's whole KV holds: its
// readings already carry the busiest rank's step at that mean, so dividing
// again would price the busiest rank twice.
//
// c.fillRefusal is left the reason the planner's reader refused the fill
// for rm, where it did, "" otherwise: decodePlannerPrice names a target
// near the floor from it, and reads kneeEdgeUnread, which comes with a
// figure, as a ceiling on k1/k2.
func (c *cycle) decodePlannerCapacity(rm domain.ReplicaMetrics, kvReq, outputTokens float64, params *capacity.EngineParams) int64 {
	c.fillRefusal = ""
	if !c.fillApplies(rm, params) || c.fillCapUnresolved(rm.VariantName, params) {
		return 0
	}
	variant := rm.VariantName
	batchCap := c.a.pricingBatchCapFor(c.input.Namespace, c.input.ModelID, variant, params,
		c.cfg.EnableBatchCapLearning, false)
	// The computed prompt is not priced here: a decode pod computes none,
	// and an aggregated pod's reads its prompt's share at the derived mu.
	batchCap = atStepBudget(batchCap, params, true, stepMixOf(c.rolesByVariant[variant], 0, outputTokens, rm))
	if batchCap.perRank <= 0 {
		return 0
	}
	replicaCap := batchCap.perRank * int64(c.engineRanks(rm, c.rolesByVariant[variant], params))
	capacityTokens := float64(rm.TotalKvCapacityTokens)
	busiest := c.a.BusiestRankFillFor(params)
	if r, ok := c.busiestRatio(variant, params); ok {
		capacityTokens /= r
	}
	eps := c.a.StepShare(c.input.Namespace, c.input.ModelID, variant, c.rolesByVariant[variant])
	line := c.stepShareLine(variant, eps)
	headroom := 1.0
	if c.cfg != nil {
		headroom, _ = c.cfg.AnalyzerThresholds(domain.SaturationAnalyzerName)
	}
	d := fillDecode(line, c.cfg, capacityTokens, kvReq, outputTokens, replicaCap)
	d.SingleStepShare, d.StepEngines = eps, c.stepEngines(variant, c.rolesByVariant[variant], params)
	// On the line's tier and the floor below the band, as the planner reads
	// it (answer.go's decodeVariants): the controller states no B, so the
	// line is read below the band wherever its intercept was measured
	// (whatif.MeasuredIntercept) and a floor was read.
	d.Tier, d.BelowBand = c.itlTier[variant], c.fillBelowBand[variant]
	// A target the line's floor clears by no more than the line's own error
	// is refused (whatif.TargetNearFloor), as the planner refuses it on the
	// same reading: the k1/k2 path stands.
	d.FloorError = c.itlLineError[variant]
	// The measured k2 the planner's knee is held to, from the same memo and
	// in the same unit (SwitchPlannerKVAtSaturation, kv_at_saturation.go):
	// the last cycle's, as the planner's replay reads it after that cycle.
	if k2, ok := c.a.MeasuredK2(c.input.Namespace, c.input.ModelID, variant); ok {
		d.SaturatedKV = k2
		if r, ok := c.busiestRatio(variant, params); ok {
			d.SaturatedKV /= r
		}
	}
	fill, scale, refused := plannerFill(d, c.tpotMeanTarget(rm, kvReq, outputTokens, params), headroom)
	// A knee whose edge was not read (kneeEdgeUnread) prices its point,
	// which decodePlannerPrice makes a ceiling on k1/k2.
	c.fillRefusal = refused
	if refused != "" && refused != kneeEdgeUnread {
		return 0
	}
	now := rm.KvUsageForITL()
	if busiest {
		now = rm.BusiestRankKvUsageForITL()
	}
	return int64(fill * capacityTokens * residenceScale(line, now, fill) * scale)
}

// fillApplies reports whether the planner fill may price rm at all: the
// switch on, a cache size read, a decode variant on a line it may be held at
// (k2ITLDistrust), not a per-step line on a speculating engine, and not a
// warm-pool bridge, whose KV is the pool engine's and its line and cap the
// variant's.
func (c *cycle) fillApplies(rm domain.ReplicaMetrics, params *capacity.EngineParams) bool {
	if !c.a.decodeAtPlannerFill || rm.TotalKvCapacityTokens <= 0 || rm.FromWarmPool {
		return false
	}
	if domain.CanonicalRole(c.rolesByVariant[rm.VariantName]) != domain.RoleDecode {
		return false
	}
	if why, ok := c.itlDistrust[rm.VariantName]; !ok || why != "" {
		return false
	}
	return !params.SpeculatesPerStep() || c.a.itlPerToken
}

// fillCapUnresolved reports a variant whose batch cap would be the parser's
// default where the flag is set and could not be read: the default stands in
// for a cap that may be lower (boundBatchCapUnresolved).
func (c *cycle) fillCapUnresolved(variant string, params *capacity.EngineParams) bool {
	bc := c.a.pricingBatchCapFor(c.input.Namespace, c.input.ModelID, variant, params, c.cfg.EnableBatchCapLearning, false)
	return bc.source == batchCapDefault && params.MaxNumSeqsUnresolved()
}

// residenceScale is the KV a request holds at the fill it is read at now
// over the KV it holds at the fill the replica is priced at: ITL(now) /
// ITL(fill) on line. The replica's demand is the KV its requests hold now,
// each resident for its output length times the ITL at today's fill; the
// fill the planner's reader answers is one where each step is slower, so the
// same rate holds more KV there. The planner prices that by Little's law, a
// rate at the target's residence (whatif.RateForTPOT); the controller, which
// compares the KV it measures with the KV a replica holds, must price its
// replica in the KV the rate holds at today's residence, or it sells the
// rate of a fleet at today's ITL at the target's fill, and sizes decode
// below the planner by up to ITL(fill)/ITL(now). It is 1 where either ITL is
// not positive and finite; now is held to [0, 1].
func residenceScale(line itl.Model, now, fill float64) float64 {
	at, here := line.ITLAt(fill), line.ITLAt(min(max(now, 0), 1))
	if !(at > 0) || !(here > 0) || math.IsInf(at, 0) || math.IsInf(here, 0) {
		return 1
	}
	return here / at
}

// fillDecode is the whatif.Decode of one replica of capacityTokens on line,
// the band the policy's, for plannerFill: on no tier, and the line read no
// lower than the band's bottom (the zero whatif.BelowBand), until the caller
// says otherwise.
func fillDecode(line itl.Model, cfg *config.ScalingPolicy, capacityTokens, kvReq, outputTokens float64,
	replicaCap int64) whatif.Decode {
	lo, hi := cfg.ITLBand()
	return whatif.Decode{
		Line: line, Band: whatif.FillBand{Lo: lo, Hi: hi}, CapacityTokens: capacityTokens,
		KVPerRequest: kvReq, OutputTokens: outputTokens, ReplicaCap: replicaCap, Replicas: 1,
	}
}

// plannerFill is the fill the planner's reader answers for one replica, d:
// whatif.RateForTPOT's at a mean TPOT of tpot seconds, or with no objective
// (tpot 0) whatif.KneeRate's;
// and scale, what the replica's KV at that fill is multiplied by so that the
// headroom is applied once. ok is false where the reader refuses, or answers
// no fill in (0, 1].
//
// headroom is the saturation analyzer's scale-up threshold, which the engine
// divides the replica's demand by (applyUniversalThreshold). The planner
// sizes a rate at min(rate at the target, headroom x knee): the headroom is a
// cap only, and a rate the target sets is sized as it is. So where the
// operating point sets the planner's rate, the replica is priced at the
// knee's fill and the threshold makes it headroom x knee (scale 1); where
// the target sets it, the replica is priced at the target's fill over the
// headroom (scale 1/headroom), which the threshold takes back. Priced at the
// target's fill and divided again, decode was sized at 1/headroom of the
// planner's figure, 18% more replicas at the default 0.85. A headroom
// outside (0, 1] is read as 1: no operating point, scale 1, as before.
//
// Where the knee sets the fill, the replica is held at the knee's safe
// edge, never its point (kneeEdgeShare): scale carries the share of the
// point's rate the edge is. The knee sets it with no target, and wherever
// the target's rate is above headroom x the edge: the planner holds decode
// there (fleetRate: headroom times the hold's edge), so a target whose rate
// falls between headroom x the edge and headroom x the point, which
// RateForTPOT still names the target's, is held at the edge too, as is one
// past the knee itself at a headroom of 1.
//
// refused is the reader's reason where it refused, or noFill where it
// answered no fill in (0, 1]; "" where it priced one. kneeEdgeUnread comes
// with a fill and scale: the knee's edge was not read, and the figure is a
// ceiling on k1/k2 only (kneeEdgeShare).
func plannerFill(d whatif.Decode, tpot, headroom float64) (fill, scale float64, refused whatif.Reason) {
	if !(headroom > 0 && headroom <= 1) {
		headroom = 1
	}
	var target whatif.Answer
	asked := tpot > 0 && !math.IsInf(tpot, 0)
	if asked {
		res := whatif.RateForTPOT(d, whatif.RateQuery{Target: whatif.TPOTTarget{Seconds: tpot}, Headroom: headroom})
		if u, isRefusal := res.(whatif.Unanswerable); isRefusal {
			return 0, 0, u.Reason
		}
		a, isAnswer := res.(whatif.Answer)
		if !isAnswer || !(a.Basis.Fill > 0) || a.Basis.Fill > 1 {
			return 0, 0, noFill
		}
		target = a
	}
	res := whatif.KneeRate(d)
	if u, isRefusal := res.(whatif.Unanswerable); isRefusal {
		return 0, 0, u.Reason
	}
	point, isAnswer := res.(whatif.Answer)
	if !isAnswer || !(point.Basis.Fill > 0) || point.Basis.Fill > 1 {
		return 0, 0, noFill
	}
	share, why := kneeEdgeShare(d, point)
	switch why {
	case "":
	case kneeEdgeUnread:
		// No edge to hold at: the stricter of the figures the reader
		// gave, the target's rate as RateForTPOT capped it at headroom x
		// the point, or the point, priced as a ceiling on k1/k2 only
		// (plannerFillPrice.atMost), never in its place.
		if asked && !slices.Contains(target.Basis.BoundBy, whatif.BoundOperatingPoint) {
			return target.Basis.Fill, 1 / headroom, kneeEdgeUnread
		}
		return point.Basis.Fill, 1, kneeEdgeUnread
	default:
		return 0, 0, why
	}
	if asked && !slices.Contains(target.Basis.BoundBy, whatif.BoundOperatingPoint) &&
		!(target.Value > headroom*point.Value*share) {
		// The target's rate, at or under headroom x the edge: priced at
		// the target's fill over the headroom, which the threshold takes
		// back.
		return target.Basis.Fill, 1 / headroom, ""
	}
	// headroom x the knee's edge: the threshold takes the headroom off
	// the knee's fill, and the share takes the point to its edge.
	return point.Basis.Fill, share, ""
}

// kneeEdgeShare is the share of point, d's knee at its point
// (whatif.KneeRate), that the knee's safe edge is: the knee read on d's
// line raised by the line's own error against its readings
// (Decode.FloorError) at every fill, each step slower by that error. The
// knee's fill is the slots' or the band's top, which no line moves, so the
// edge is a lower rate at the same fill, and the replica, priced in the
// KV that rate holds, is that share of the point's. The planner holds its
// knee at the resampled band's safe edge (whatif.KneeEdge); the
// controller keeps no resamples, and the line's error is the spread it
// reads. Held at the point, decode was sized at a knee no reading
// supports below it, too few replicas.
//
// The share is 1 with no error read (0 or less). why is noFill for an
// error that is NaN or infinite, or a point at no finite positive rate:
// no line prices that, and the k1/k2 path stands. It is kneeEdgeUnread
// where the raised line prices no knee while the point does (a raised B
// on the default intercept, say): plannerFill then prices the point as a
// ceiling on k1/k2, not in its place.
func kneeEdgeShare(d whatif.Decode, point whatif.Answer) (share float64, why whatif.Reason) {
	e := d.FloorError
	if math.IsNaN(e) || math.IsInf(e, 0) || !whatif.FinitePositive(point.Value) {
		return 0, noFill
	}
	if !(e > 0) {
		return 1, ""
	}
	up := d
	up.Line.B += e
	edge, isAnswer := whatif.KneeRate(up).(whatif.Answer)
	if !isAnswer || !whatif.FinitePositive(edge.Value) {
		return 0, kneeEdgeUnread
	}
	return min(edge.Value/point.Value, 1), ""
}

// noFill is plannerFill's refusal of an answer with no fill in (0, 1].
const noFill whatif.Reason = "NoFill"

// kneeEdgeUnread is plannerFill's reason where the knee's point prices and
// its safe edge does not (kneeEdgeShare): the fill it returns beside it is
// a ceiling on the k1/k2 figure, never a figure in its place.
const kneeEdgeUnread whatif.Reason = "KneeEdgeUnread"

// SwitchDecodeFillMeanKV is the replay switch that charges a decode replica
// priced at the planner's fill (SwitchDecodeAtPlannerFill) the KV it holds on
// the minute's mean, not at the minute's peak.
//
// The fill is a mean: the variant's line is fitted on each minute's mean KV
// (domain.ReplicaMetrics.KvUsageForITL), and the planner sizes the rate that
// holds it by Little's law, the mean KV a rate holds at its residence. The
// replica's demand as shipped is the collector's one-minute peak of its
// busiest engine rank (TokensInUse), which on a 24-hour P/D day read 1.49
// times the minute's mean at the median replica-cycle and 1.82 at the 95th
// percentile. Priced against a mean, a peak asks for about half as many
// replicas again as the planner sizes.
//
// On, a replica the fill prices is charged max(mean, peak /
// DecodeMeanKVPeakRatio) (decodeMeanKVDemand): its minute's mean KV, the
// reading residenceScale carries the fill to, and never under its peak over
// the 95th-percentile ratio, so a peak past the ordinary spread of a minute
// is still charged. A replica with no mean or instant KV read keeps the
// charge as shipped, and so does every replica the fill does not price
// (a recent saturation, no trusted line). The saturation tests, k2 and its
// admission, and the idle-room guard keep the peak.
//
// Off from the constructor and in the planner (learnreplay.PlannerSwitches)
// until it is validated.
const SwitchDecodeFillMeanKV = "decode-fill-mean-kv"

// DecodeMeanKVPeakRatio is the peak over mean KV under which
// SwitchDecodeFillMeanKV charges the mean: the 95th percentile of a decode
// replica's one-minute peak over its minute's mean, over every Ready
// replica-cycle of a 24-hour P/D day (63371 readings: 1.30 at the 5th, 1.49
// at the median, 1.82 at the 95th, 2.03 at the 99th).
const DecodeMeanKVPeakRatio = 1.8

// decodeMeanKVDemand is the resident KV SwitchDecodeFillMeanKV charges rm:
// the minute's mean KV (KvUsageForITL, the instant reading where no mean
// was read), held to at least the peak (TokensInUse) over
// DecodeMeanKVPeakRatio. charged, the replica's charge as shipped, stands
// where neither reading was read.
func decodeMeanKVDemand(rm domain.ReplicaMetrics, charged int64) int64 {
	if rm.TotalKvCapacityTokens <= 0 || (!rm.KvUsageMeanKnown && !rm.KvUsageInstantKnown) {
		return charged
	}
	mean := int64(math.Round(min(max(rm.KvUsageForITL(), 0), 1) * float64(rm.TotalKvCapacityTokens)))
	return max(mean, int64(math.Round(float64(rm.TokensInUse)/DecodeMeanKVPeakRatio)))
}
