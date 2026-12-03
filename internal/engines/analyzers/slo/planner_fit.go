package slo

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/go-logr/logr"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchSizesOnPlannerFit is the replay switch for the controller sizing a
// model on the capacity planner's own fitted model, so that for the same
// inputs the controller and the planner's day plan give the same count by
// construction (issue llm-d-incubation/llm-d-scaling-manager#169, v0.14.1).
//
// On, each cycle the analyzer asks its PlannerFitter for the model's count.
// Off the cycle path the fitter fits the planner's models (the replay the
// planner reads a recording with) on the controller's own trailing cycles
// every five minutes, at the day plan's bucket boundaries, and makes the
// current bucket's limit curve on that fit, at the bucket's shape so far
// (whatifapi.LimitCurve). On the cycle it looks up the bucket's sized rate
// so far (the day plan's statistic over the same aligned bucket) on the
// last curve: at a bucket's last cycle, the day plan's count for that
// bucket. The memory floor comes after the count, and only as a memory
// bound (memoryFloorCount: the KV held at the sized rate over k1). Each role
// sized is entered at that count (ReasonPlannerFitSized), every other
// variant no-data; the engine adds this analyzer to the composite and
// prices saturation out of the roles sized
// (steadystate.memoryFloorSaturation). A cycle the fitter gives no count
// for (no fit yet, or a curve that sizes nothing) leaves saturation's own
// count standing: the prior, labelled so.
//
// Off from the constructor and in the planner; with no fitter set it sizes
// nothing. It replaces SwitchSizesThroughPlanner's own estimators: the two
// are not run together.
const SwitchSizesOnPlannerFit = "slo-sizes-on-planner-fit"

// PlannerFitQuery is what the analyzer asks its PlannerFitter for one model
// on one cycle.
type PlannerFitQuery struct {
	Namespace, ModelID string
	Now                time.Time
	// Decode and Prefill are the variants the cycle sizes, Prefill "" on a
	// fleet with no prefill role.
	Decode, Prefill string
	// Rate is the cycle's arrival rate as the planner's series reads it
	// (whatif.ArrivalOf), RateKnown whether it is the scheduler's.
	Rate      float64
	RateKnown bool
}

// PlannerFitAnswer is a fitter's count for one model on one cycle.
type PlannerFitAnswer struct {
	// Decode and Prefill are the counts asked, 0 where a role is not sized.
	Decode, Prefill int
	// Sized is the rate the bucket was sized for.
	Sized float64
	// Source names what priced the count: the fit's decode line
	// (PlannerFitFull, PlannerFitFallback).
	Source string
	// Trusted says the count rests on a fit that priced a full line, not a
	// fallback or a prior.
	Trusted bool
	// Band is the decode figure's band factor where the planner gave one
	// (the fallback line's), 0 otherwise.
	Band float64
	// FitAt is when the fit sized on was made, From the first cycle it read
	// and Cycles how many; FitCost what that fit took.
	FitAt, From time.Time
	Cycles      int
	FitCost     time.Duration
	// Status is the bucket's status as the day plan gives it.
	Status string
	// CurveStart is the aligned start of the bucket whose shape the limit
	// curve looked up was read at, CurveCycles how many of its cycles it
	// read. Miss says the curve could not place the rate, and the count is
	// the last one placed. Lookup is what the lookup took, the job aside.
	CurveStart  time.Time
	CurveCycles int
	Miss        bool
	Lookup      time.Duration
	// Job is the time a replay spent running the fitter's job inline on
	// this cycle, which a controller runs on its own goroutine: not part of
	// the cycle's cost. 0 outside a replay.
	Job time.Duration
}

// The sources of a planner-fit count (PlannerFitAnswer.Source).
const (
	// PlannerFitFull is a count priced on the planner's full decode line.
	PlannerFitFull = "fit"
	// PlannerFitFallback is a count priced on the planner's decode
	// fallback line, its band wide.
	PlannerFitFallback = "fit-fallback"
	// PlannerFitPrior is a cycle the fitter gave no count for: saturation's
	// own count stands.
	PlannerFitPrior = "prior-saturation"
)

// PlannerFitter sizes a model on the planner's fit of the controller's own
// trailing cycles (SwitchSizesOnPlannerFit). The capacity planner's code
// builds the fit; the analyzer only asks it. false where it has no count.
type PlannerFitter interface {
	SizeOnFit(ctx context.Context, q PlannerFitQuery) (PlannerFitAnswer, bool)
}

// SetPlannerFitter sets the fitter SwitchSizesOnPlannerFit asks; nil asks
// none.
func (a *Analyzer) SetPlannerFitter(f PlannerFitter) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.plannerFitter = f
}

// SizesOnPlannerFit reports SwitchSizesOnPlannerFit.
func (a *Analyzer) SizesOnPlannerFit() bool {
	return a.sizesOnPlannerFit
}

// sizeOnPlannerFit sizes the model on the planner's fit
// (SwitchSizesOnPlannerFit), writes the counts into result, and returns what
// it did; nil with the switch off.
func (a *Analyzer) sizeOnPlannerFit(ctx context.Context, input domain.AnalyzerInput, cfg *config.ScalingPolicy, fleet fleetReading,
	gen []generatingLine, result *domain.AnalyzerResult, now time.Time) *PlannerSizing {
	if !a.sizesOnPlannerFit {
		return nil
	}
	start := time.Now()
	out := &PlannerSizing{At: now, Source: PlannerFitPrior}
	defer func() {
		out.Cost = time.Since(start)
		a.mu.Lock()
		a.plannerSizings[reportModel(input.Namespace, input.ModelID)] = *out
		a.mu.Unlock()
	}()
	for i := range result.VariantCapacities {
		vc := &result.VariantCapacities[i]
		vc.PerReplicaCapacity, vc.Utilization, vc.Reason = 0, 0, domain.ReasonNoData
	}
	arrival := modelArrival(input, fleet)
	out.Rate = arrival
	if len(gen) != 1 {
		out.Unmet = plannerUnmetNoVariant
		return out
	}
	a.mu.Lock()
	fitter := a.plannerFitter
	a.mu.Unlock()
	if fitter == nil {
		out.Unmet = plannerUnmetNoFitter
		return out
	}
	dv := gen[0].state.VariantName
	pv := ""
	if fleet.disaggregated {
		n := 0
		for _, vc := range result.VariantCapacities {
			if domain.RoleOfVC(vc) == domain.RolePrefill {
				pv = vc.VariantName
				n++
			}
		}
		if n != 1 {
			pv = ""
		}
	}
	rate, known, _ := whatif.ArrivalOf(input)
	ans, ok := fitter.SizeOnFit(ctx, PlannerFitQuery{Namespace: input.Namespace, ModelID: input.ModelID, Now: now, Decode: dv, Prefill: pv,
		Rate: rate, RateKnown: known})
	out.Fit = ans
	if !ok || ans.Decode < 1 {
		out.Unmet = plannerUnmetNoFit
		return out
	}
	scaleUp, _ := cfg.AnalyzerThresholds(domain.SaturationAnalyzerName)
	if !(scaleUp > 0 && scaleUp <= 1) {
		scaleUp = 1
	}
	if !(arrival > 0) {
		// The demand a count is entered at: the bucket's own rate where the
		// cycle read none.
		arrival = ans.Sized
	}
	out.Sized, out.Source = ans.Sized, ans.Source
	if !(result.TotalDemand > 0) && arrival > 0 {
		// No output length read yet: the count is the fitter's, and the
		// demand it is entered at is the arrival rate, in requests per
		// second, so that the composite reads exactly that count.
		result.TotalDemand = arrival
		if fleet.disaggregated {
			result.RoleDemand = map[string]float64{domain.RoleDecode: arrival}
		}
		for i := range result.VariantCapacities {
			if vc := &result.VariantCapacities[i]; vc.VariantName == dv && !(vc.TotalDemand > 0) {
				vc.TotalDemand = arrival
			}
		}
	}
	// The memory floor after the lookup: only where the KV cache would run
	// out at the sized rate.
	out.Lookup = ans.Decode
	out.MemoryFloor = memoryFloorCount(input, dv, cfg, ans.Sized, rate)
	n := max(ans.Decode, out.MemoryFloor)
	if !plannerApply(result, dv, n, scaleUp, 0) {
		out.Unmet = plannerUnmetNoDemand
		return out
	}
	out.Decode = n
	if pv != "" && ans.Prefill > 0 && arrival > 0 && plannerApply(result, pv, ans.Prefill, scaleUp, arrival) {
		out.Prefill, out.TTFT = ans.Prefill, true
	}
	for i := range result.VariantCapacities {
		if vc := &result.VariantCapacities[i]; vc.Reason == ReasonPlannerSized {
			vc.Reason = ReasonPlannerFitSized
		}
	}
	return out
}

// ReasonPlannerFitSized is the Reason of a variant sized on the planner's
// fit (SwitchSizesOnPlannerFit), its memory floor applied: the engine adds
// the analyzer to the composite, and leaves saturation out of the roles it
// sized (steadystate.memoryFloorSaturation), so the count is this one.
const ReasonPlannerFitSized = "slo-planner-fit"

// memoryFloorCount is the decode replicas variant v's KV cache needs at the
// sized rate: the KV its ready replicas hold now (their minute-mean fill,
// domain.ReplicaMetrics.KvUsageForITL), scaled from this cycle's rate to the
// sized one where that is higher, over k1, the KV a replica holds at the
// policy's kvCacheThreshold (the median replica's). Only a bound the memory
// sets: no compute or step-budget estimate. 0 where nothing was read.
func memoryFloorCount(input domain.AnalyzerInput, v string, cfg *config.ScalingPolicy, sized, rate float64) int {
	kv := config.DefaultKvCacheThreshold
	if cfg != nil && cfg.KvCacheThreshold > 0 {
		kv = cfg.KvCacheThreshold
	}
	var held float64
	var caps []float64
	for _, rm := range input.ReplicaMetrics {
		if rm.VariantName != v || !rm.Ready || rm.TotalKvCapacityTokens <= 0 {
			continue
		}
		c := float64(rm.TotalKvCapacityTokens)
		held += rm.KvUsageForITL() * c
		caps = append(caps, c)
	}
	if len(caps) == 0 || !(held > 0) {
		return 0
	}
	if f := sized / rate; f > 1 && whatif.Finite(f) {
		held *= f
	}
	slices.Sort(caps)
	k1 := kv * caps[(len(caps)-1)/2]
	if !(k1 > 0) {
		return 0
	}
	return int(math.Ceil(held / k1))
}

// The reasons a planner-fit sizing sized nothing (PlannerSizing.Unmet).
const (
	plannerUnmetNoFitter = "no-fitter"
	plannerUnmetNoFit    = "no-fit-count"
)

// logPlannerFit is the planner-fit sizing's line in the cycle log.
func logPlannerFit(logger logr.Logger, input domain.AnalyzerInput, p *PlannerSizing) {
	log := logger.V(logging.VERBOSE)
	if p == nil || !log.Enabled() {
		return
	}
	log.Info("slo-planner-fit",
		"modelID", input.ModelID, "namespace", input.Namespace, "rate", p.Rate, "sizedRate", p.Sized,
		"decode", p.Decode, "lookup", p.Lookup, "memoryFloor", p.MemoryFloor, "prefill", p.Prefill, "source", p.Source,
		"trusted", p.Fit.Trusted, "miss", p.Fit.Miss, "curveStart", p.Fit.CurveStart, "curveCycles", p.Fit.CurveCycles,
		"lookupMicroseconds", p.Fit.Lookup.Microseconds(),
		"band", p.Fit.Band, "fitAt", p.Fit.FitAt, "fitFrom", p.Fit.From, "fitCycles", p.Fit.Cycles,
		"unmet", p.Unmet, "costMicroseconds", p.Cost.Microseconds())
}
