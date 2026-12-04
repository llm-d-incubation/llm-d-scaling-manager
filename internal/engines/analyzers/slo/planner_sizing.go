package slo

import (
	"math"
	"time"

	"github.com/go-logr/logr"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/aggregation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// SwitchSizesThroughPlanner is the replay switch for the controller sizing a
// model the way the capacity planner's day plan sizes a bucket (issue
// llm-d-incubation/llm-d-scaling-manager#169, the convergence step).
//
// Off (as shipped), this analyzer only observes: the engine leaves it out of
// the composite, and saturation's count, priced on the KV the replicas hold
// and a compute bound learned beside it, is the count. On, each cycle:
//
//   - the rate is the planner's bucket statistic over the trailing five
//     minutes (whatifapi.TrailingRate, whatifapi.P95ModulationRate), not the
//     cycle's own;
//   - decode (or the aggregated variant) is priced by the planner's decode
//     limit, whatif.RateForTPOT at the TPOT target under the operating-point
//     cap at the scale-up threshold, on the line learned online: the online
//     learner's ITL line (latency_online.go) where its slope is identified;
//     else this analyzer's own ITL line where its intercept was measured
//     (a full fit, or pinned through the floor below the band, the rise to
//     it read in its noise and B bounded under it,
//     itl.Admission.FloorInterceptBounded); else the last identified slope
//     within its time constant, or the line on the default intercept, at
//     the upper end of its band (reason prior). Each is shifted to the
//     router's measured TPOT at the running fleet where that is read on it
//     (anchored);
//   - prefill is priced by the planner's TTFT (whatif.TTFTAt on the prefill
//     variant's inputs) where its TTFT prices; with none, decode is sized
//     alone, as the day plan sizes a bucket whose prefill is not priced;
//   - the fleet is the planner's search, whatifapi.SmallestFleet, weighing a
//     replica of each role by its GPUs;
//   - each role sized is entered at that count (ReasonPlannerSized), every
//     other variant no-data, and the engine adds this analyzer to the
//     composite and holds saturation to its memory floor on the roles it
//     sized (steadystate.memoryFloorSaturation): saturation raises a count
//     only where the KV cache would run out.
//
// A role with no line, or a fleet the search finds none for, is not sized
// this cycle, and saturation's own count stands for it. Off from the
// constructor, and off in the planner (learnreplay.PlannerSwitches), until
// a scored check flips it.
const SwitchSizesThroughPlanner = "slo-sizes-through-planner"

// ReasonPlannerSized is the Reason of a variant this analyzer sized through
// the planner's search (SwitchSizesThroughPlanner). The engine reads it to
// add the analyzer to the composite.
const ReasonPlannerSized = "slo-planner"

// The sources of the decode line a planner sizing prices
// (PlannerSizing.Source).
const (
	// PlannerLineOnline is the online learner's ITL line, its slope
	// identified.
	PlannerLineOnline = "online"
	// PlannerLineOwn is this analyzer's ITL line, its intercept measured.
	PlannerLineOwn = "line"
	// PlannerLinePrior is a slope not identified now, read at the upper end
	// of its band.
	PlannerLinePrior = "prior"
)

// plannerSizeBound is the most replicas of a role the search tries, unless
// the fleet runs more: the planner's default bound for a size.
const plannerSizeBound = whatifapi.DefaultSizeBound

// PlannerSizing is one model's last planner sizing (SwitchSizesThroughPlanner).
type PlannerSizing struct {
	At time.Time
	// Rate is the cycle's arrival rate and Sized the rate sized for.
	Rate, Sized float64
	// Decode and Prefill are the counts asked, 0 where a role was not sized.
	Decode, Prefill int
	// Source is where the decode line came from (PlannerLine*), "" with
	// none; Anchored says it was shifted to the measured TPOT.
	Source   string
	Anchored bool
	// Line is the decode line priced, ITL(k) = A*k + B in seconds on the
	// KV fill, after the anchor; Shift is what the anchor added to B.
	Line  itl.Model
	Shift float64
	// OwnB is this analyzer's own line's intercept as fitted, and OwnAtFloor
	// says it was pinned through the floor below the band.
	OwnB       float64
	OwnAtFloor bool
	// TTFT says prefill was priced on its TTFT.
	TTFT bool
	// Unmet names why nothing was sized, "" where something was.
	Unmet string
	// Cost is the time the sizing took.
	Cost time.Duration
	// Fit is the fitter's answer under SwitchSizesOnPlannerFit, zero
	// otherwise.
	Fit PlannerFitAnswer
	// Lookup is the fitter's decode count before the memory floor, and
	// MemoryFloor the decode replicas the KV cache needs at the sized rate
	// (memoryFloorCount), under SwitchSizesOnPlannerFit; Decode is the larger.
	Lookup, MemoryFloor int
}

// Trusted says the decode count rests on a line identified now, not a prior.
func (p PlannerSizing) Trusted() bool {
	return p.Decode > 0 && (p.Source == PlannerLineOnline || p.Source == PlannerLineOwn)
}

// The reasons a planner sizing sized nothing (PlannerSizing.Unmet).
const (
	plannerUnmetNoRate    = "no-rate"
	plannerUnmetNoTPOT    = "no-tpot-target"
	plannerUnmetNoVariant = "no-single-decode-variant"
	plannerUnmetNoLine    = "no-line"
	plannerUnmetNoFleet   = "no-fleet-within-bound"
	plannerUnmetNoDemand  = "no-demand"
)

// generatingLine is a generating variant as its pricing left it.
type generatingLine struct {
	state  domain.VariantReplicaState
	detail pricingDetail
}

// sizeThroughPlanner sizes the model through the planner's search
// (SwitchSizesThroughPlanner), writes the counts into result, and returns
// what it did; nil with the switch off. gen is every generating variant's
// pricing, ttft each prefill variant's TTFT inputs where its TTFT priced.
func (a *Analyzer) sizeThroughPlanner(input domain.AnalyzerInput, cfg *config.ScalingPolicy, fleet fleetReading,
	gen []generatingLine, ttft map[string]ttftInputs, result *domain.AnalyzerResult, now time.Time) *PlannerSizing {
	if !a.sizesThroughPlanner {
		return nil
	}
	start := time.Now()
	out := &PlannerSizing{At: now}
	defer func() {
		out.Cost = time.Since(start)
		a.mu.Lock()
		a.plannerSizings[reportModel(input.Namespace, input.ModelID)] = *out
		a.mu.Unlock()
	}()
	// Nothing this analyzer priced on its own sizes under the switch: only
	// the roles the search sizes below.
	for i := range result.VariantCapacities {
		vc := &result.VariantCapacities[i]
		vc.PerReplicaCapacity, vc.Utilization, vc.Reason = 0, 0, domain.ReasonNoData
	}
	arrival := modelArrival(input, fleet)
	if !(arrival > 0) || !whatif.Finite(arrival) {
		out.Unmet = plannerUnmetNoRate
		return out
	}
	out.Rate = arrival
	key := reportModel(input.Namespace, input.ModelID)
	a.mu.Lock()
	m := a.online[key]
	if m == nil {
		m = newOnlineModel()
		a.online[key] = m
	}
	out.Sized = m.rates.Note(now, arrival, input.ArrivalRate > 0)
	a.mu.Unlock()
	if !(out.Sized > 0) {
		out.Unmet = plannerUnmetNoRate
		return out
	}
	if cfg.SLO == nil || cfg.SLO.TPOT == nil {
		out.Unmet = plannerUnmetNoTPOT
		return out
	}
	if len(gen) != 1 {
		out.Unmet = plannerUnmetNoVariant
		return out
	}
	dv := gen[0].state.VariantName
	scaleUp, _ := cfg.AnalyzerThresholds(domain.SaturationAnalyzerName)
	if !(scaleUp > 0 && scaleUp <= 1) {
		scaleUp = 1
	}
	dec, ok := a.plannerDecode(input, fleet, gen[0], m, out, now)
	if !ok {
		out.Unmet = plannerUnmetNoLine
		return out
	}
	tpot := whatif.RateQuery{Target: whatif.TPOTTarget{Seconds: cfg.SLO.TPOT.Target.Seconds()}, Headroom: scaleUp}
	rate := out.Sized
	decodeMeets := func(n whatifapi.FleetCounts) bool {
		d := dec
		d.Replicas = n.Decode
		r, ok := whatif.RateForTPOT(d, tpot).(whatif.Answer)
		return ok && r.Value >= rate
	}
	decodeHolds := func(n whatifapi.FleetCounts) (bool, error) { return decodeMeets(n), nil }
	// Prefill on its TTFT where one prefill variant's TTFT priced.
	var pv string
	var pin ttftInputs
	if fleet.disaggregated && cfg.SLO.TTFT != nil && len(ttft) == 1 {
		for v, in := range ttft {
			pv, pin = v, in
		}
	}
	bound := whatifapi.FleetCounts{Prefill: plannerSizeBound, Decode: max(plannerSizeBound, 2*fleet.ready[dv])}
	var n whatifapi.FleetCounts
	if pv != "" {
		bound.Prefill = max(plannerSizeBound, 2*fleet.ready[pv])
		target := whatif.TTFTTarget{Seconds: cfg.SLO.TTFT.Target.Seconds(), Percentile: float64(cfg.SLO.TTFTPercentile()) / 100}
		holds := func(c whatifapi.FleetCounts) (bool, error) {
			if !decodeMeets(c) {
				return false, nil
			}
			fl, _ := ttftFleet(pin, c.Prefill)
			met, known := whatif.TTFTMeets(whatif.TTFTAt(fl, rate, target.Percentile), target)
			return known && met, nil
		}
		cost, _ := whatifapi.ReplicaCost(whatifapi.FleetCounts{Prefill: gpusOf(fleet, pv), Decode: gpusOf(fleet, dv)})
		var unmet string
		n, unmet, _ = whatifapi.SmallestFleet(bound, cost, decodeHolds, holds)
		if unmet == "" {
			out.TTFT = true
		} else {
			// The fleet's limit falls short where decode's own does not:
			// decode is sized alone, as the day plan does a bucket whose
			// prefill is not priced.
			n = whatifapi.FleetCounts{}
		}
	}
	if n.Decode == 0 {
		d, ok, _ := whatifapi.SmallestCount(1, bound.Decode, func(d int) (bool, error) {
			return decodeMeets(whatifapi.FleetCounts{Prefill: 1, Decode: d}), nil
		})
		if !ok {
			out.Unmet = plannerUnmetNoFleet
			return out
		}
		n.Decode = d
	}
	out.Decode = n.Decode
	if out.TTFT {
		out.Prefill = n.Prefill
	}
	if !plannerApply(result, dv, out.Decode, 0) {
		out.Decode, out.Prefill, out.TTFT, out.Unmet = 0, 0, false, plannerUnmetNoDemand
		return out
	}
	if out.Prefill > 0 && !plannerApply(result, pv, out.Prefill, arrival) {
		out.Prefill, out.TTFT = 0, false
	}
	return out
}

// gpusOf is variant v's GPUs per replica, 0 where unknown.
func gpusOf(fleet fleetReading, v string) int {
	for _, vs := range fleet.variants {
		if vs.VariantName == v {
			return vs.GPUsPerReplica
		}
	}
	return 0
}

// plannerApply enters variant v of result at n replicas, a count
// (SizedReplicas): the composite scales the variant to n, adding no headroom
// of its own and holding it above n with no scale-down band, and its
// per-replica capacity is its role's demand over n. A prefill variant's
// demand is the arrival rate, as sizePrefill sets it (arrival above 0); a
// generating variant's is its role's. false where the role has no demand
// above 0.
func plannerApply(result *domain.AnalyzerResult, v string, n int, arrival float64) bool {
	for i := range result.VariantCapacities {
		vc := &result.VariantCapacities[i]
		if vc.VariantName != v {
			continue
		}
		if arrival > 0 {
			vc.TotalDemand = arrival
			if result.RoleDemand == nil {
				result.RoleDemand = map[string]float64{}
			}
			result.RoleDemand[domain.RolePrefill] = arrival
		}
		demand, ok := aggregation.DemandForRole(result, domain.RoleOfVC(*vc))
		if !ok || !(demand > 0) || !whatif.Finite(demand) || n < 1 {
			return false
		}
		vc.PerReplicaCapacity = demand / float64(n)
		vc.SizedReplicas = n
		vc.Reason = ReasonPlannerSized
		if vc.ObservedReplicas > 0 {
			vc.Utilization = vc.TotalDemand / (float64(vc.ObservedReplicas) * vc.PerReplicaCapacity)
		}
		return true
	}
	return false
}

// plannerDecode is the decode the sizing prices, its line chosen and anchored
// as SwitchSizesThroughPlanner says, and out's Source and Anchored set;
// false with no line to price.
func (a *Analyzer) plannerDecode(input domain.AnalyzerInput, fleet fleetReading, g generatingLine, m *onlineModel,
	out *PlannerSizing, now time.Time) (whatif.Decode, bool) {
	dec := a.decodeOf(input, fleet, g.state.VariantName, g.detail)
	if !(dec.CapacityTokens > 0) || !(dec.KVPerRequest > 0) {
		return dec, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// The online line reads ITL on the batch per pod, the planner's on the KV
	// fill. They meet at the operating point: the batch per pod the online
	// learner read, over the fill the pods hold now, is the requests a unit
	// of fill holds, whatever the shape's KV per request says.
	perFill, perFillOK := 0.0, false
	if bv, ok := m.batch.Value(); ok && bv > 0 && now.Sub(m.batch.At()) <= onlinePointMaxAge {
		if f0, ok := lineFill(fleet.rows, g.state.VariantName); ok && f0 >= plannerMinFill {
			perFill, perFillOK = bv/f0, true
		}
	}
	own := g.detail.line.Model
	out.OwnB, out.OwnAtFloor = own.B, g.detail.line.PinnedAtFloor
	ownMeasured := g.detail.line.Tier != "" && itl.ValidModel(own.A, own.B) && !whatif.OnDefaultB(dec.Tier, own)
	switch f, ok := m.itl.Fit(now, onlineMinEff, onlineMinSpread); {
	case perFillOK && ok && f.Identified && f.Slope > 0 && f.Intercept > 0:
		dec.Line = itl.Model{A: f.Slope * perFill, B: f.Intercept}
		dec.Tier, out.Source = whatif.TierOLS, PlannerLineOnline
	case ownMeasured:
		out.Source = PlannerLineOwn
	case perFillOK && m.slopePrior > 0 && now.Sub(m.slopePriorAt) <= onlineParamTau && itl.ValidModel(own.A, own.B):
		dec.Line = itl.Model{A: m.slopePrior * (1 + whatif.OnlineZ80) * perFill, B: own.B}
		dec.AssumedB, out.Source = true, PlannerLinePrior
	case g.detail.line.Tier != "" && itl.ValidModel(own.A, own.B):
		dec.Line = itl.Model{A: own.A * (1 + whatif.OnlineZ80), B: own.B}
		dec.AssumedB, out.Source = true, PlannerLinePrior
	default:
		return dec, false
	}
	// The level from the router's measured TPOT at the running fleet, read
	// on it; the slope stays the learned one.
	if an := m.anchors[m.anchorKey(constants.SLOObjectiveTPOT, constants.SLOStatisticMean)]; an != nil &&
		m.anchorFleet[m.anchorKey(constants.SLOObjectiveTPOT, constants.SLOStatisticMean)] == fleet.ready[g.state.VariantName] {
		if v, ok := an.Value(); ok && now.Sub(an.At()) <= onlineAnchorMaxAge {
			if k0, ok := currentFill(fleet.rows, g.state.VariantName); ok {
				d := dec
				d.Replicas = max(fleet.ready[g.state.VariantName], 1)
				if at := d.MeanTPOT(k0); whatif.Finite(at) {
					if b := dec.Line.B + v - at; b > 0 && !math.IsInf(b, 0) {
						out.Shift = v - at
						dec.Line.B, out.Anchored = b, true
					}
				}
			}
		}
	}
	out.Line = dec.Line
	// A line on the default intercept, unanchored, prices nothing.
	if out.Source == PlannerLinePrior && !out.Anchored && whatif.OnDefaultB(g.detail.line.Tier, own) {
		return dec, false
	}
	return dec, true
}

// plannerMinFill is the least KV fill the batch per pod is read against
// (plannerDecode): under it the fill is a few blocks, and their ratio noise.
const plannerMinFill = 0.02

// lineFill is the mean KV fill the variant's serving rows hold as the ITL
// line reads it (domain.ReplicaMetrics.KvUsageForITL), false with none.
func lineFill(rows []domain.ReplicaMetrics, variant string) (float64, bool) {
	var sum float64
	n := 0
	for i := range rows {
		rm := &rows[i]
		if rm.VariantName != variant || !prefill.Serving(*rm) {
			continue
		}
		if k := rm.KvUsageForITL(); k >= 0 && whatif.Finite(k) {
			sum += k
			n++
		}
	}
	if n == 0 {
		return 0, false
	}
	return sum / float64(n), true
}

// SizesThroughPlanner reports SwitchSizesThroughPlanner.
func (a *Analyzer) SizesThroughPlanner() bool {
	return a.sizesThroughPlanner
}

// PlannerSizings is each model's last planner sizing, keyed
// namespace|model (SwitchSizesThroughPlanner); empty with it off.
func (a *Analyzer) PlannerSizings() map[string]PlannerSizing {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]PlannerSizing, len(a.plannerSizings))
	for k, v := range a.plannerSizings {
		out[k] = v
	}
	return out
}

// logPlannerSizing is the planner sizing's line in the cycle log.
func logPlannerSizing(logger logr.Logger, input domain.AnalyzerInput, p *PlannerSizing) {
	log := logger.V(logging.VERBOSE)
	if p == nil || !log.Enabled() {
		return
	}
	log.Info("slo-planner-sizing",
		"modelID", input.ModelID, "namespace", input.Namespace, "rate", p.Rate, "sizedRate", p.Sized,
		"decode", p.Decode, "prefill", p.Prefill, "lineSource", p.Source, "anchored", p.Anchored,
		"ttftPriced", p.TTFT, "unmet", p.Unmet, "costMicroseconds", p.Cost.Microseconds())
}
