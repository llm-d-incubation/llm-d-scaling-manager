package saturation

import (
	"maps"
	"slices"

	"github.com/go-logr/logr"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/shape"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchDecodeFallbackBandByClass is the replay switch for the capacity
// planner's decode fallback band calibrated per model class
// (whatif.DecodeFallbackBandFor, issue
// llm-d-incubation/llm-d-scaling-manager#638): a figure priced on the
// decode fallback line carries the band of its decode engine's MoE class,
// else the pooled one, marked wide where the class held fewer than
// whatif.MinCalibrationClusters recording clusters. Off, it carries
// whatif.DecodeFallbackBand. The analyzer accepts the switch and does
// nothing with it: the planner reads it
// (learnreplay.State.DecodeFallbackBandByClass). Off from the constructor,
// on in the planner (learnreplay.PlannerSwitches).
const SwitchDecodeFallbackBandByClass = "decode-fallback-band-class"

// SwitchDecodeClassPrior is the replay switch for the decode class prior
// (whatif.DecodeClassPriors): a decode variant with no line of its own and
// none to borrow -- a cold start, no learned state -- is priced from its
// first cycle with readings on the line through its latest readings at the
// slope over intercept its model class holds (whatif.DecodeClassPriorLine),
// and its derived mu is divided by the prior's mu band
// (whatif.DecodePrior.Mu), so the warm-up errs safe: the count it adds
// under-asks only where the variant's full line lies outside that band. The
// line is the variant's own evidence, its level measured, so it may grow
// the fleet (it is not a borrowed line); it is never published to siblings,
// the k2 bound at the TPOT target does not hold on it (itlBoundClassPrior),
// and it ends the cycle the variant's own line or a borrowed one prices.
//
// The capacity planner prices a decode with the same prior where even the
// fallback line refuses (learnreplay.State.DecodeClassPrior). Off from the
// constructor, on in the planner (learnreplay.PlannerSwitches); the
// controller adopts it by an explicit, validated flip (issue
// llm-d-incubation/llm-d-scaling-manager#169).
const SwitchDecodeClassPrior = "decode-class-prior"

// SwitchDecodeClassPriorStacked is the replay switch for the capacity
// planner's words where the decode fallback line refuses on readings
// stacked at one fill (learnreplay.State.DecodeClassPriorStacked): their
// fill spread under itl.FallbackStackedSpread. It now changes only the
// wording. With SwitchDecodeClassPrior on, the planner prices every window
// whose fallback line refuses on the class prior, stacked or not, and this
// switch only names the stacking as the reason (such a window says nothing
// for or against a slope) in place of the fallback line giving none. Off
// from the constructor, planner-only; the analyzer does not read it.
const SwitchDecodeClassPriorStacked = "decode-class-prior-stacked"

// itlBoundClassPrior is why k2 is not held at the TPOT target on a decode
// variant priced on the class prior: the line's slope is the class's, not
// the variant's.
const itlBoundClassPrior = "class-prior-line"

// classPriorLine is the prior's line for a decode variant of the cycle
// with nothing of its own and nothing to borrow (SwitchDecodeClassPrior):
// through its readings' latest anchor at its class's ratio. ok is false
// with the switch off, for a variant that is not decode, with no prior
// calibrated or no anchor.
func (c *cycle) classPriorLine(variant, role, key string, params *capacity.EngineParams, log logr.Logger) (itl.Model, whatif.DecodePrior, bool) {
	if !c.a.decodeClassPrior || domain.CanonicalRole(role) != domain.RoleDecode {
		return itl.Model{}, whatif.DecodePrior{}, false
	}
	p, ok := whatif.DecodeClassPriorFor(whatif.MoEClassName(params.MoEClass()))
	if !ok {
		return itl.Model{}, whatif.DecodePrior{}, false
	}
	// Its Ratio pooled over the windows a seed carried (C39).
	p = c.a.PooledClassPrior(p, c.input.Namespace, c.input.ModelID, variant)
	m, anchor, ok := whatif.DecodeClassPriorLine(p, c.a.ITLReadings(key).All)
	if !ok {
		return itl.Model{}, whatif.DecodePrior{}, false
	}
	log.V(logging.DEFAULT).Info("itl-line-class-prior",
		"variant", variant, "key", key, "cell", p.Cell, "ratio", p.Ratio,
		"anchorFill", anchor.K, "anchorITL", anchor.ITLSec, "a", m.A, "b", m.B,
		"muFactor", p.Mu.Factor, "muWide", p.Mu.Wide())
	c.noteEdgeUncalibrated(variant, params, p, log)
	return m, p, true
}

// priorAtMeasuredSequences is mu, priced for rm on its class's prior
// (classPriorMu), held to the rate where each replica runs the most
// sequences its replicas were measured to run times the class's edge band,
// the narrowest of the prior's and the class's fallback line's
// (whatif.MuAtMeasuredSequences, whatif.MeasuredSequencesBand): the
// ceiling the planner holds the same
// line to (whatif.MeasuredSequencesOn, answer.go's decodeVariants). The
// prior's slope by fill says nothing of a replica running more than any
// ran, and its mu is priced at the pricing point's fill held only to the
// batch cap: 256 sequences a replica on a GLM-5.3 P/D decode (64 an engine
// rank, four ranks) whose busiest cycle ran 8.8. The replica is the one mu prices: its KV as the line
// reads it (lineCapacityTokens), the cycle's KV per request and mu
// divisor, its batch cap over its ranks, and the floor read below the band
// (noteDecodeBelowBand), as the planner reads it. mu comes back as it is
// for a variant not on the prior, or with no sequences read.
func (c *cycle) priorAtMeasuredSequences(mu whatif.DerivedMu, line itl.Model, rm domain.ReplicaMetrics, role string,
	params *capacity.EngineParams, batchCap int64, muShape shape.Shape) whatif.DerivedMu {
	p := c.itlPrior[rm.VariantName]
	if p == nil || !mu.OK {
		return mu
	}
	ranks := c.engineRanks(rm, role, params)
	d := fillDecode(line, c.cfg, float64(c.lineCapacityTokens(rm, params, ranks)), muShape.KVreq, c.muDivisor,
		max(batchCap, 0)*int64(max(ranks, 1)))
	d.Tier, d.BelowBand = whatif.TierFallback, c.fillBelowBand[rm.VariantName]
	// The edge is the class's (whatif.MeasuredSequencesBand), the one the
	// planner reads on the prior and on the fallback line alike.
	band := whatif.MeasuredSequencesBand(whatif.MoEClassName(params.MoEClass()), &p.Rate)
	d.Measured = whatif.MeasuredSequencesOn(c.mostSequences[rm.VariantName], band)
	return whatif.MuAtMeasuredSequences(mu, d)
}

// noteEdgeUncalibrated logs, once per variant per cycle where the variant
// is put on its class's prior (classPriorLine), that no band calibrates its
// measured-sequences edge (whatif.EdgeBandUncalibrated): the edge stands at
// the most sequences measured, and a fleet held there never moves it. Only
// with sequences read, as the planner says it (edgeBandWords): with none
// there is no edge. The band is the class's and Most the variant's, so a
// replica adds nothing to the line, and none is logged per replica.
func (c *cycle) noteEdgeUncalibrated(variant string, params *capacity.EngineParams, p whatif.DecodePrior, log logr.Logger) {
	most := c.mostSequences[variant]
	moe := whatif.MoEClassName(params.MoEClass())
	band := whatif.MeasuredSequencesBand(moe, &p.Rate)
	if !whatif.EdgeBandUncalibrated(band) || !(most > 0) {
		return
	}
	edge := whatif.MeasuredSequencesOn(most, band)
	log.V(logging.DEFAULT).Info("measured-sequences-edge-uncalibrated",
		"variant", variant, "class", moe, "most", most, "edge", edge.Ceiling(),
		"priorBand", p.Rate.Factor, "fallbackBand", whatif.DecodeFallbackBandFor(moe).Factor)
}

// classPriorMu is mu priced on the class prior, at its band's safe end:
// the derived rate over the prior's mu band factor (at least 1). A figure
// not priced, or a variant not on the prior, comes back unchanged. The
// figure is floored at a measured rate of the variant's own
// (whatif.DerivedMu.FloorAtMeasured): the band is for a decode nothing has
// measured, and a controller restarted under load measures within a cycle.
// Without the floor a restart before a load step ordered 31 to 44 replicas
// for a need of 17 (TestClosedLoopProbe_AClassPriorRestartBeforeALoadStepStaysUnderTheCeiling).
func classPriorMu(d whatif.DerivedMu, p *whatif.DecodePrior) whatif.DerivedMu {
	if p == nil || !d.OK {
		return d
	}
	d.FloorAtMeasured = true
	if !(p.Mu.Factor > 1) {
		return d
	}
	d.Rate /= p.Mu.Factor
	d.TokenSec /= p.Mu.Factor
	return d
}

// classPriorAtFirstRead is replicas with each figure priced on the class
// prior (capacity.ReplicaCapacity.SaturatedThroughputClassPrior) raised to
// its role's first read at the batch cap, haircut as the drain price takes
// it before two readings (drainRead.mu0, SaturationAnalyzer.drainHaircut),
// where that is higher: the first read is a measurement, and the prior's
// band is for a decode nothing has measured. A restarted controller has
// no reading of its own on the cycle a load step saturates its replicas,
// and the band alone ordered the step at 1.711 times its need. The slice
// is copied only where a figure is raised.
func (a *SaturationAnalyzer) classPriorAtFirstRead(input domain.AnalyzerInput, replicas []capacity.ReplicaCapacity,
	variants []domain.VariantCapacity, roleOf map[string]string) []capacity.ReplicaCapacity {
	if !slices.ContainsFunc(replicas, func(rc capacity.ReplicaCapacity) bool { return rc.SaturatedThroughputClassPrior }) {
		return replicas
	}
	reads := a.drainReads(input, replicas, variants, roleOf)
	out := replicas
	for i, rc := range replicas {
		if !rc.SaturatedThroughputClassPrior {
			continue
		}
		first := a.drainHaircut * reads[roleOf[rc.VariantName]].mu0
		if !(first > rc.SaturatedThroughput) {
			continue
		}
		if &out[0] == &replicas[0] {
			out = slices.Clone(replicas)
		}
		out[i].SaturatedThroughput = first
	}
	return out
}

// noteClassPrior keeps the variants the model's analysis priced on the
// class prior, replacing the last analysis's.
func (a *SaturationAnalyzer) noteClassPrior(namespace, modelID string, priced map[string]*whatif.DecodePrior) {
	a.classPriorMu.Lock()
	defer a.classPriorMu.Unlock()
	key := namespace + "/" + modelID
	if len(priced) == 0 {
		delete(a.classPriorPriced, key)
		return
	}
	if a.classPriorPriced == nil {
		a.classPriorPriced = map[string][]string{}
	}
	a.classPriorPriced[key] = slices.Sorted(maps.Keys(priced))
}

// ClassPriorVariants is the decode variants of the model the analyzer's last
// analysis of it priced on the class prior (SwitchDecodeClassPrior), sorted;
// nil for none. Read-only: a replay reports its warm-up by it.
func (a *SaturationAnalyzer) ClassPriorVariants(namespace, modelID string) []string {
	a.classPriorMu.Lock()
	defer a.classPriorMu.Unlock()
	return slices.Clone(a.classPriorPriced[namespace+"/"+modelID])
}
