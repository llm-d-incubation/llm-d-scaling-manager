package steadystate

import (
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/allocation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
)

// sloSizingEntries is a P/D model's saturation and slo entries: saturation
// prices decode at a compute bound of 100 tokens a replica (its KV alone
// would hold 400), and the slo analyzer sized decode through the planner's
// search when sized is set, else priced nothing it may size on.
func sloSizingEntries(sized bool) []allocation.NamedAnalyzerResult {
	sat := &domain.AnalyzerResult{AnalyzerName: domain.SaturationAnalyzerName, RoleDemand: map[string]float64{
		domain.RoleDecode: 1000, domain.RolePrefill: 50}, VariantCapacities: []domain.VariantCapacity{
		{VariantName: "d", Role: domain.RoleDecode, ReplicaCount: 4, PerReplicaCapacity: 100, MemoryPerReplicaCapacity: 400, TotalDemand: 1000},
		{VariantName: "p", Role: domain.RolePrefill, ReplicaCount: 2, PerReplicaCapacity: 10, MemoryPerReplicaCapacity: 40, TotalDemand: 50}}}
	reason := domain.ReasonNoData
	if sized {
		reason = slo.ReasonPlannerSized
	}
	s := &domain.AnalyzerResult{AnalyzerName: domain.SLOAnalyzerName, RoleDemand: map[string]float64{domain.RoleDecode: 1000},
		VariantCapacities: []domain.VariantCapacity{
			{VariantName: "d", Role: domain.RoleDecode, ReplicaCount: 4, PerReplicaCapacity: 250, TotalDemand: 1000, Reason: reason},
			{VariantName: "p", Role: domain.RolePrefill, ReplicaCount: 2, Reason: domain.ReasonNoData}}}
	return []allocation.NamedAnalyzerResult{{Name: domain.SaturationAnalyzerName, Result: sat, Live: true}, {Name: domain.SLOAnalyzerName, Result: s, Live: true}}
}

// The slo analyzer joins the composite only on a cycle it sized a variant
// through the planner's search, and saturation is then held to its memory
// floor on that variant alone; its own entry is not touched.
func TestSLOSizing_JoinsTheCompositeAndHoldsSaturationToMemory(t *testing.T) {
	names := func(rs []allocation.NamedAnalyzerResult) map[string]bool {
		out := map[string]bool{}
		for _, r := range rs {
			out[r.Name] = true
		}
		return out
	}
	var policy config.ScalingPolicy

	off := sloSizingEntries(false)
	if sloSizes(off) {
		t.Fatal("sized nothing, read as sizing")
	}
	if names(eligibleEntries(off, policy))[domain.SLOAnalyzerName] {
		t.Error("an slo analyzer that sized nothing joined the composite")
	}
	if got := memoryFloorSaturation(off); got[0].Result != off[0].Result {
		t.Error("saturation was repriced with nothing sized through the planner")
	}

	on := sloSizingEntries(true)
	if !names(eligibleEntries(on, policy))[domain.SLOAnalyzerName] {
		t.Error("the slo analyzer sized decode and was left out of the composite")
	}
	floored := memoryFloorSaturation(on)
	d, _ := allocation.FindVariantCapacity(floored[0].Result, "d")
	p, _ := allocation.FindVariantCapacity(floored[0].Result, "p")
	if d.PerReplicaCapacity != 400 {
		t.Errorf("decode priced at %g, want its memory floor 400", d.PerReplicaCapacity)
	}
	if p.PerReplicaCapacity != 10 {
		t.Errorf("prefill, which the slo analyzer did not size, priced at %g, want its own 10", p.PerReplicaCapacity)
	}
	if orig, _ := allocation.FindVariantCapacity(on[0].Result, "d"); orig.PerReplicaCapacity != 100 {
		t.Errorf("saturation's own entry changed to %g", orig.PerReplicaCapacity)
	}

	// The composite takes the larger need: the slo analyzer's 4 against
	// saturation's 2.5 at its memory floor; at its compute bound, 10.
	dec := allocation.ResolveSO(eligibleEntries(floored, policy), &floored[0], "d")
	if !dec.OK || dec.N != 4 {
		t.Errorf("decode need %g (ok %v), want the slo analyzer's 4", dec.N, dec.OK)
	}
	shipped := allocation.ResolveSO(eligibleEntries(off, policy), &off[0], "d")
	if !shipped.OK || shipped.N != 10 {
		t.Errorf("negative control: shipped decode need %g, want saturation's 10", shipped.N)
	}
}

// Sized on the planner's fit, the memory floor is in the slo analyzer's
// count already: saturation is priced out of that variant, so the
// composite's need is the slo analyzer's even below saturation's memory
// floor, and a variant it did not size keeps saturation's own price.
func TestSLOSizing_OnFitPricesSaturationOut(t *testing.T) {
	var policy config.ScalingPolicy
	on := sloSizingEntries(true)
	for i := range on[1].Result.VariantCapacities {
		if vc := &on[1].Result.VariantCapacities[i]; vc.Reason == slo.ReasonPlannerSized {
			// The slo analyzer asks 2, under saturation's 2.5 at its memory floor.
			vc.Reason, vc.PerReplicaCapacity = slo.ReasonPlannerFitSized, 500
		}
	}
	if !sloSizes(on) {
		t.Fatal("sized on the fit, read as sizing nothing")
	}
	floored := memoryFloorSaturation(on)
	dec := allocation.ResolveSO(eligibleEntries(floored, policy), &floored[0], "d")
	if !dec.OK || dec.N != 2 {
		t.Errorf("decode need %g (ok %v), want the slo analyzer's 2", dec.N, dec.OK)
	}
	if p, _ := allocation.FindVariantCapacity(floored[0].Result, "p"); p.PerReplicaCapacity != 10 {
		t.Errorf("prefill, which the slo analyzer did not size, priced at %g, want its own 10", p.PerReplicaCapacity)
	}
	if orig, _ := allocation.FindVariantCapacity(on[0].Result, "d"); orig.PerReplicaCapacity != 100 {
		t.Errorf("saturation's own entry changed to %g", orig.PerReplicaCapacity)
	}
}
