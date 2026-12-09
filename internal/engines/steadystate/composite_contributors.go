package steadystate

import (
	"context"
	"maps"
	"slices"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/allocation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils"
)

// Which listed analyzers sized a model's composite. The composite's decision
// path and contributors were in its VERBOSE log line alone, so a listed
// analyzer that dropped out after its staleness grace left the composite
// sizing on saturation alone (C1-single) with nothing at the default
// verbosity, in a metric or in the result to say so. This publishes
// llmsm_composite_contributor per variant and listed analyzer, and logs at
// Info each listed analyzer that stops sizing the model, and each that sizes
// it again.

// compositeContributorState is what reportCompositeContributors keeps for one
// model between cycles.
type compositeContributorState struct {
	// sizing is the listed analyzers that sized the model last cycle.
	sizing map[string]bool
	// published is the (variant, analyzer) series published last cycle.
	published map[[2]string]struct{}
}

// listedSizers is the analyzers the policy lists to size the model, sorted:
// every enabled entry's effective type, the slo analyzer only where it sizes
// (sloSizes, slo.SwitchSLOSizes), and saturation only where it is listed
// (config.ScalingPolicy.SaturationListed).
func listedSizers(policy config.ScalingPolicy, sloSizes bool) []string {
	set := map[string]bool{}
	if policy.SaturationListed() {
		set[domain.SaturationAnalyzerName] = true
	}
	for _, a := range policy.Analyzers {
		name := a.EffectiveType()
		if name == domain.SaturationAnalyzerName || name == domain.SLOAnalyzerName && !sloSizes || !policy.AnalyzerEnabled(name) {
			continue
		}
		set[name] = true
	}
	return slices.Sorted(maps.Keys(set))
}

// notSizingReason is why the listed analyzer name sized nothing this cycle,
// as eligible (the composite's eligible entries, grace entries included)
// holds it.
func notSizingReason(name string, eligible []allocation.NamedAnalyzerResult) string {
	i := slices.IndexFunc(eligible, func(e allocation.NamedAnalyzerResult) bool { return e.Name == name })
	switch {
	case i < 0:
		return "no informative result within its staleness grace"
	case eligible[i].Result == nil && eligible[i].Live:
		return "no result this cycle, inside its staleness grace: it holds scale-down only"
	case !eligible[i].Live:
		return "its last informative result is past its staleness grace"
	default:
		return "no figure for any variant this cycle"
	}
}

// reportCompositeContributors publishes, for each variant of the composite
// and each analyzer the policy lists to size the model, whether the
// analyzer's need was among those the composite chose the variant's need
// from (domain.VariantCapacity.Contributors), and deletes the series of a
// variant or analyzer no longer there. A listed analyzer that sized the model
// last cycle and sizes no variant of it now is logged at Info, with why, and
// so is one that sizes it again. sloSizes is slo.SwitchSLOSizes: on, the
// slo analyzer is one of the listed sizers where the policy lists it.
func (e *Engine) reportCompositeContributors(ctx context.Context, namespace, modelID string, policy config.ScalingPolicy,
	eligible []allocation.NamedAnalyzerResult, composite allocation.NamedAnalyzerResult, sloSizes bool) {
	if e.compositeContributors == nil {
		e.compositeContributors = map[string]*compositeContributorState{}
	}
	key := utils.GetNamespacedKey(namespace, modelID)
	state := e.compositeContributors[key]
	first := state == nil
	if first {
		state = &compositeContributorState{sizing: map[string]bool{}, published: map[[2]string]struct{}{}}
		e.compositeContributors[key] = state
	}
	listed := listedSizers(policy, sloSizes)
	sizing := map[string]bool{}
	published := map[[2]string]struct{}{}
	if composite.Result != nil {
		for _, vc := range composite.Result.VariantCapacities {
			for _, name := range listed {
				on := slices.Contains(vc.Contributors, name)
				sizing[name] = sizing[name] || on
				e.metricsEmitter.RecordCompositeContributor(namespace, modelID, vc.VariantName, name, on)
				published[[2]string{vc.VariantName, name}] = struct{}{}
			}
		}
	}
	for s := range state.published {
		if _, still := published[s]; !still {
			e.metricsEmitter.DeleteCompositeContributor(namespace, modelID, s[0], s[1])
		}
	}
	logger := ctrl.LoggerFrom(ctx)
	for _, name := range listed {
		switch {
		case !sizing[name] && (state.sizing[name] || first):
			logger.Info("a listed analyzer sizes no variant of the model: the composite sizes it on the others",
				"modelID", modelID, "namespace", namespace, "analyzer", name,
				"reason", notSizingReason(name, eligible), "sizedBy", sizers(sizing))
		case sizing[name] && !state.sizing[name] && !first:
			logger.Info("a listed analyzer sizes the model again",
				"modelID", modelID, "namespace", namespace, "analyzer", name)
		}
	}
	state.sizing, state.published = sizing, published
}

// sizers is the names sizing holds true, sorted.
func sizers(sizing map[string]bool) []string {
	var out []string
	for name, on := range sizing {
		if on {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// forgetCompositeContributors deletes one model's contributor series and
// state: the model was not priced this cycle (onNothingObserved).
func (e *Engine) forgetCompositeContributors(namespace, modelID string) {
	key := utils.GetNamespacedKey(namespace, modelID)
	if _, ok := e.compositeContributors[key]; !ok {
		return
	}
	e.metricsEmitter.DeleteCompositeContributorsForModel(namespace, modelID)
	delete(e.compositeContributors, key)
}
