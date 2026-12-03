package steadystate

import (
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/allocation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
)

// sloSizesThroughPlanner reports whether the engine's slo analyzer runs
// slo.SwitchSizesThroughPlanner: the cycle's input then asks saturation for
// its memory floor (domain.AnalyzerInput.MemoryFloor).
func (e *Engine) sloSizesThroughPlanner() bool {
	for _, en := range e.analyzers.builtins() {
		if a, ok := en.analyzer.(*slo.Analyzer); ok && (a.SizesThroughPlanner() || a.SizesOnPlannerFit()) {
			return true
		}
	}
	return false
}

// sloSizes reports whether the slo analyzer sized a variant of the model this
// cycle through the planner's search (slo.SwitchSizesThroughPlanner): an
// entry of its carries slo.ReasonPlannerSized. Only then is it eligible for
// the composite, and only then is saturation held to its memory floor
// (memoryFloorSaturation). Read off the entries, not the analyzer, so a
// learner replay that rebuilds a recorded composite decides as the engine
// did.
func sloSizes(namedResults []allocation.NamedAnalyzerResult) bool {
	for _, nr := range namedResults {
		if nr.Name != domain.SLOAnalyzerName || nr.Result == nil {
			continue
		}
		for _, vc := range nr.Result.VariantCapacities {
			if vc.Reason == slo.ReasonPlannerSized || vc.Reason == slo.ReasonPlannerFitSized {
				return true
			}
		}
	}
	return false
}

// memoryFloorSaturation is namedResults with saturation's entry priced at its
// memory floor on every variant the slo analyzer sized through the planner's
// search: its per-replica capacity the KV cache's alone
// (domain.VariantCapacity.MemoryPerReplicaCapacity), where that is higher.
// Saturation then asks only for the replicas the KV cache would run out
// without, and the slo analyzer's count, priced on the latency targets, sizes
// the role; a variant the slo analyzer did not size keeps saturation's own
// price. namedResults is returned as it is when the slo analyzer sized
// nothing; otherwise saturation's entry is a copy, so its published series
// stay its own.
// pricedOutFactor is how far over its demand a variant saturation is priced
// out of is priced: one replica holds it, whatever the thresholds.
const pricedOutFactor = 1e3

func memoryFloorSaturation(namedResults []allocation.NamedAnalyzerResult) []allocation.NamedAnalyzerResult {
	sized := map[string]bool{}
	// onFit is each variant sized on the planner's fit
	// (slo.ReasonPlannerFitSized), its memory floor already in its count:
	// saturation is priced out of it, so the composite reads that count.
	onFit := map[string]bool{}
	for _, nr := range namedResults {
		if nr.Name != domain.SLOAnalyzerName || nr.Result == nil {
			continue
		}
		for _, vc := range nr.Result.VariantCapacities {
			switch vc.Reason {
			case slo.ReasonPlannerSized:
				sized[vc.VariantName] = true
			case slo.ReasonPlannerFitSized:
				sized[vc.VariantName], onFit[vc.VariantName] = true, true
			}
		}
	}
	if len(sized) == 0 {
		return namedResults
	}
	out := slices.Clone(namedResults)
	for i, nr := range out {
		if nr.Name != domain.SaturationAnalyzerName || nr.Result == nil {
			continue
		}
		res := *nr.Result
		res.VariantCapacities = slices.Clone(nr.Result.VariantCapacities)
		for j := range res.VariantCapacities {
			vc := &res.VariantCapacities[j]
			if onFit[vc.VariantName] && vc.TotalDemand > 0 {
				// Priced out: one replica holds all of its demand.
				vc.PerReplicaCapacity = max(vc.PerReplicaCapacity, vc.MemoryPerReplicaCapacity, pricedOutFactor*vc.TotalDemand)
				if vc.ReplicaCount > 0 {
					vc.Utilization = vc.TotalDemand / (float64(vc.ReplicaCount) * vc.PerReplicaCapacity)
				}
				continue
			}
			if !sized[vc.VariantName] || !(vc.MemoryPerReplicaCapacity > vc.PerReplicaCapacity) {
				continue
			}
			vc.PerReplicaCapacity = vc.MemoryPerReplicaCapacity
			if vc.ReplicaCount > 0 {
				vc.Utilization = vc.TotalDemand / (float64(vc.ReplicaCount) * vc.PerReplicaCapacity)
			}
		}
		out[i].Result = &res
	}
	return out
}
