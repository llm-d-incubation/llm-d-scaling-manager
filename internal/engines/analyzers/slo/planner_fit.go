package slo

import (
	"context"
	"time"

	"github.com/go-logr/logr"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
)

// SwitchSizesOnPlannerFit is the replay switch for the controller sizing a
// model on the capacity planner's own fitted model, so that for the same
// inputs the controller and the planner's day plan give the same count by
// construction (issue llm-d-incubation/llm-d-scaling-manager#169, v0.14.1).
//
// On, each cycle the analyzer asks its PlannerFitter for the model's count:
// the fitter fits the planner's models (the replay the planner reads a
// recording with) on the controller's own trailing cycles, periodically and
// more often while its fit is not trusted, and sizes the trailing five
// minutes of cycles as the day plan sizes a bucket (whatifapi.DayPlanFit),
// at the policy's targets. Each role the fitter sized is entered at exactly
// that count (ReasonPlannerSized), every other variant no-data; the engine
// then adds this analyzer to the composite and holds saturation to its
// memory floor on the roles sized (steadystate.memoryFloorSaturation), so
// saturation raises a count only where the KV cache would run out. A cycle
// the fitter gives no count for (no fit yet, or a fit that sizes nothing)
// leaves saturation's own count standing: the prior, labelled so.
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
	ans, ok := fitter.SizeOnFit(ctx, PlannerFitQuery{Namespace: input.Namespace, ModelID: input.ModelID, Now: now, Decode: dv, Prefill: pv})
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
	if !plannerApply(result, dv, ans.Decode, scaleUp, 0) {
		out.Unmet = plannerUnmetNoDemand
		return out
	}
	out.Decode = ans.Decode
	if pv != "" && ans.Prefill > 0 && arrival > 0 && plannerApply(result, pv, ans.Prefill, scaleUp, arrival) {
		out.Prefill, out.TTFT = ans.Prefill, true
	}
	return out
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
		"decode", p.Decode, "prefill", p.Prefill, "source", p.Source, "trusted", p.Fit.Trusted,
		"band", p.Fit.Band, "fitAt", p.Fit.FitAt, "fitFrom", p.Fit.From, "fitCycles", p.Fit.Cycles,
		"unmet", p.Unmet, "costMicroseconds", p.Cost.Microseconds())
}
