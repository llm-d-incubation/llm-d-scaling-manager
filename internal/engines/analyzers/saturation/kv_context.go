package saturation

import (
	"maps"
	"slices"

	"github.com/go-logr/logr"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A replica whose KV cache cannot hold one request at the context window
// (issue llm-d-incubation/llm-d-scaling-manager#634, whatif.ContextFit).
//
// vLLM does not start such an engine, so the controller can read one only
// from a simulator, or where the context window or the KV capacity was read
// wrong. It is flagged, not held: the reading the variant is scaled on is the
// one it reports, and the scale decisions are made as before. A hold would
// stop scaling a fleet whose figure was misread, the direction that
// under-serves, and the e2e suite's simulator runs exactly such a cache (one
// block of eight tokens under a 512-token window) to reach full KV under
// light load. A configuration vLLM refuses never becomes Ready, which the
// engine already reports (ReplicasNotArriving). The capacity planner, which
// prices figures from a reading, refuses them (whatif.KVBelowContext).

// contextFitOf is rm's whatif.ContextFit under params: its KV capacity (the
// engine's own reading, else the stated override, whatif.CapacityTokens) over
// its engine ranks against the max_model_len the arguments state. Unknown
// with no parameters, a window not stated or not read, or a model whose
// config does not read full attention or MLA
// (capacity.AttentionKind.HoldsContext): a sliding-window or hybrid model's
// request holds less KV than its context, and with no config read the model
// may be either.
func contextFitOf(rm domain.ReplicaMetrics, params *capacity.EngineParams) whatif.ContextFit {
	if params == nil || params.MaxModelLen <= 0 || !params.AttentionKind().HoldsContext() ||
		slices.Contains(params.Unresolved, "max_model_len") || slices.Contains(params.Unresolved, "context_length") {
		return whatif.ContextFit{}
	}
	ranks := rm.Ranks()
	return whatif.ContextFitOf(whatif.CapacityTokens(params, ranks, rm.TotalKvCapacityTokens), ranks, params.MaxModelLen)
}

// noteKVBelowContext logs, once per change, each variant of the model with a
// replica whose engine rank cannot hold one request at its max_model_len
// (contextFitOf), and once when no replica of it reads so any longer. It
// returns the variants flagged this cycle, sorted. It changes no figure.
func (a *SaturationAnalyzer) noteKVBelowContext(namespace, modelID string, rows []domain.ReplicaMetrics,
	logger logr.Logger) []string {
	below := map[string]whatif.ContextFit{}
	read := map[string]bool{}
	params := map[string]*capacity.EngineParams{}
	for _, rm := range rows {
		p, seen := params[rm.VariantName]
		if !seen {
			p = engineParamsFor(a, namespace, modelID, rm.VariantName)
			params[rm.VariantName] = p
		}
		fit := contextFitOf(rm, p)
		if !fit.Known() {
			continue
		}
		read[rm.VariantName] = true
		if worst, ok := below[rm.VariantName]; fit.Refused() && (!ok || fit.KVTokensPerRank < worst.KVTokensPerRank) {
			below[rm.VariantName] = fit
		}
	}
	var flagged []string
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, variant := range slices.Sorted(maps.Keys(read)) {
		key := namespace + "/" + variant
		fit, now := below[variant]
		was := a.kvContextLogged[key]
		switch {
		case now && !was:
			logger.V(logging.DEFAULT).Info("kv-below-context",
				"namespace", namespace, "modelID", modelID, "variant", variant,
				"kvTokensPerRank", int64(fit.KVTokensPerRank), "maxModelLen", fit.MaxModelLen,
				"reason", "an engine rank's KV cache holds less than one request at max_model_len, which vLLM does not start: "+
					"a simulator, or the context window or the KV capacity read wrong; scaled on the reading as before")
			a.kvContextLogged[key] = true
		case !now && was:
			logger.V(logging.DEFAULT).Info("kv-below-context-ended",
				"namespace", namespace, "modelID", modelID, "variant", variant)
			delete(a.kvContextLogged, key)
		}
		if now {
			flagged = append(flagged, variant)
		}
	}
	return flagged
}
