package whatif

import (
	"fmt"
	"math"
)

// A KV cache that cannot hold one request at the context window (issue
// llm-d-incubation/llm-d-scaling-manager#634).
//
// vLLM refuses to start an engine whose KV cache, after the weights and the
// activations, holds fewer tokens than --max-model-len: one request of the
// full context must fit on one engine. A reading of such an engine is not one
// vLLM produces -- a simulator, or a context window or a capacity read wrong
// -- and figures priced from it describe no engine that runs. ContextFit is
// that check, in one place: the capacity planner refuses a decode figure on
// it (KVBelowContext) and flags a cache that holds few full-context requests
// (FewContextRequests), and the saturation analyzer logs a variant it reads.
//
// A model whose layers are not all full attention (sliding window, chunked
// local, Mamba or linear) is not judged: its KV a request is not its context,
// and vLLM sizes the check by each layer group's own need. Its callers leave
// such a model's ContextFit zero.

// KVBelowContext is a replica whose KV cache, on one engine rank, holds fewer
// tokens than the engine's context window (max_model_len): vLLM does not
// start such an engine, so the reading is not one of an engine that serves.
const KVBelowContext Reason = "KVBelowContext"

// FewContextRequests is the number of full-context requests one engine
// rank's KV must hold for its figures to carry no flag: under it the cache
// holds one request at max_model_len, and a second preempts.
const FewContextRequests = 2

// ContextFit is one engine rank's KV cache against its context window. The
// zero value is unknown and checks nothing: the controller's slo analyzer
// and the saturation analyzer's planner fill never set it on a Decode.
type ContextFit struct {
	// KVTokensPerRank is one engine rank's KV cache, in tokens: the
	// replica's capacity (CapacityTokens: the engine's own reading where it
	// ran) over its engine ranks.
	KVTokensPerRank float64
	// MaxModelLen is the engine's context window, in tokens, as its
	// arguments state it (--max-model-len, SGLang's --context-length).
	MaxModelLen int64
}

// ContextFitOf is a replica's ContextFit: capacityTokens, its whole KV cache
// in tokens, over ranks engine ranks (at least one), against maxModelLen. It
// is unknown (the zero value) when either figure is not positive and finite.
func ContextFitOf(capacityTokens float64, ranks int, maxModelLen int64) ContextFit {
	if !(capacityTokens > 0) || math.IsInf(capacityTokens, 1) || maxModelLen <= 0 {
		return ContextFit{}
	}
	return ContextFit{KVTokensPerRank: capacityTokens / float64(max(ranks, 1)), MaxModelLen: maxModelLen}
}

// Known reports whether both figures were read.
func (f ContextFit) Known() bool {
	return f.KVTokensPerRank > 0 && f.MaxModelLen > 0
}

// Requests is how many requests of MaxModelLen tokens one rank's KV holds,
// the engine's kv_cache_max_concurrency; 0 when unknown.
func (f ContextFit) Requests() float64 {
	if !f.Known() {
		return 0
	}
	return f.KVTokensPerRank / float64(f.MaxModelLen)
}

// Refused reports a rank that cannot hold one request at MaxModelLen: the
// configuration vLLM does not start.
func (f ContextFit) Refused() bool {
	return f.Known() && f.KVTokensPerRank < float64(f.MaxModelLen)
}

// Few reports a rank that holds at least one request at MaxModelLen and
// fewer than FewContextRequests.
func (f ContextFit) Few() bool {
	return f.Known() && !f.Refused() && f.Requests() < FewContextRequests
}

// String names both figures, for a refusal, a flag or a log line.
func (f ContextFit) String() string {
	return fmt.Sprintf("KV cache %.0f tokens an engine rank, max_model_len %d: %.2f requests of the full context",
		f.KVTokensPerRank, f.MaxModelLen, f.Requests())
}
