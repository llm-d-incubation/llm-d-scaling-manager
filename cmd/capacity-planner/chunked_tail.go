package main

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// --prefill-chunked-tail-ps turns the prompt body at the step budget on for
// one answer: the replay switch slo.SwitchTTFTChunkedTailPS, which is not in
// learnreplay.PlannerSwitches, so it is off unless asked. The computed-prompt
// histogram is split at the prefill engines' max_num_batched_tokens (the
// release's default where the flag is unset, capacity.EngineParams.EffectiveMaxBatchedTokens):
// the first-come prefill wait is priced from the body's spread, and the
// prompts past the budget as processor sharing (whatif.Prefill.ChunkedTail).
// A backtest reads each step's body from its own histograms
// (whatifapi.ChunkedTailPricer). It is not validated, so the flag is in
// flagsOutside: set, every figure reads OUTSIDE VALIDATED REGION, and each
// priced with a body carries whatif.ChunkedTailShared.

// chunkedTailPSFlag is the flag's name.
const chunkedTailPSFlag = "prefill-chunked-tail-ps"

// chunkedTailPSUsage is the flag's help, on every command that takes it.
const chunkedTailPSUsage = "opt-in, not validated: split the computed prompts at the prefill engines' step budget " +
	"(max_num_batched_tokens), price the first-come prefill wait from the prompts up to it, and the longer ones, " +
	"computed a chunk a step, as processor sharing. Every figure reads OUTSIDE VALIDATED REGION. Off by default"

// PricesChunkedTail says the state was replayed with
// --prefill-chunked-tail-ps (whatifapi.ChunkedTailPricer).
func (s *servedState) PricesChunkedTail() bool { return s.chunkedTailPS }

// chunkedTail sets p's prompt body (whatif.Prefill.ChunkedTail) where the
// replay turned the switch on: the body a backtest step states with its cv,
// or the window's at the prefill engines' step budget; a cv typed with no
// body has none. Where no budget or no body is read, the whole mix's spread
// prices the wait, and the assumed line says so.
func (f *answerFlags) chunkedTail(pf *pricedFleet, st *learnreplay.State, ps *learnreplay.PrefillState, p *whatif.Prefill) {
	if !ps.ChunkedTailPS {
		return
	}
	if f.statedPromptBody != nil {
		p.ChunkedTail = *f.statedPromptBody
		pf.assume("prompt body to %s tokens: %s of the requests, %s of the computed tokens, cv %s (the step's histogram, --%s)",
			num(p.ChunkedTail.Cut), num(p.ChunkedTail.RequestShare), num(p.ChunkedTail.WorkShare), num(p.ChunkedTail.CV), chunkedTailPSFlag)
		return
	}
	if f.set["assume-prompt-cv"] {
		pf.assume("no prompt body with a typed prompt cv (--%s)", chunkedTailPSFlag)
		return
	}
	params := variantParams(st, ps.Variant)
	if params == nil || params.EffectiveMaxBatchedTokens <= 0 {
		pf.assume("no prompt body: the prefill engines' step budget is not known (--%s)", chunkedTailPSFlag)
		return
	}
	b, ok := ps.PromptWindow.BodyWithin(float64(params.EffectiveMaxBatchedTokens), pf.contextTokens)
	if !ok {
		pf.assume("no prompt body at a step budget of %d tokens: no tail past it, or no histogram (--%s)",
			params.EffectiveMaxBatchedTokens, chunkedTailPSFlag)
		return
	}
	p.ChunkedTail = b
	pf.assume("prompt body to %s tokens (step budget %d): %s of the requests, %s of the computed tokens, cv %s (--%s)",
		num(b.Cut), params.EffectiveMaxBatchedTokens, num(b.RequestShare), num(b.WorkShare), num(b.CV), chunkedTailPSFlag)
}
