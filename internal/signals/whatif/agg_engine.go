package whatif

import "github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"

// AggEngineOf is the aggregated pods' engine flags as p states them, for
// QueueRankMixtureAgg: nil where p is nil or states neither max-num-seqs
// nor max-num-batched-tokens. A default the flags did not state is not
// read, K and the step budget being then the fit's, but for the chunked
// form's budget (AggEngine.DefaultBudget), the engine's own default where
// chunked prefill is on. The capacity planner and the slo analyzer read
// the flags with this one call.
func AggEngineOf(p *capacity.EngineParams) *AggEngine {
	if p == nil || (!p.MaxNumSeqsSet && p.MaxNumBatchedTokens <= 0) {
		return nil
	}
	e := &AggEngine{Read: true, Slots: p.PrefillSlots(), Chunked: p.ChunkedPrefillEnabled, Budget: max(p.MaxNumBatchedTokens, 0),
		DataParallel: p.DataParallelSize, ExpertParallel: p.ExpertParallel, DraftTokens: p.SpeculativeTokens()}
	if p.MaxNumBatchedTokens <= 0 && p.ChunkedPrefillEnabled {
		e.DefaultBudget = max(p.EffectiveMaxBatchedTokens, 0)
	}
	return e
}
