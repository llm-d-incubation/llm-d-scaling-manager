package whatif

import (
	"math"
	"strings"
)

// StepBudgetCap is the most sequences one engine rank runs in a decode step:
// its batch cap, perRank, never more than its step token budget holds.
//
// vLLM's Scheduler.schedule() takes 1 + k tokens of max_num_batched_tokens
// for each running request, k the speculative tokens a step proposes
// (num_speculative_tokens). The last request it reaches is cut to what is
// left, its draft tokens trimmed, and the requests after it wait for the next
// step. So a rank with budget B runs at most ceil(B / (1 + k)) sequences a
// step, whatever its max_num_seqs: a wide-EP decode with the batched
// all-to-all's default budget of 256 and MTP k = 3 runs 64, against a cap of
// 256 (issue llm-d-incubation/llm-d-scaling-manager#302).
//
// k is what the flags state. The rule is exact for drafters that always
// propose k tokens (MTP, EAGLE, a draft model); an n-gram or suffix drafter
// often proposes fewer, so for it the batch is a floor, the safe side.
//
// The accepted draft tokens do not enter: they set how many tokens a running
// sequence emits a step, which the measured ITL (seconds per emitted token)
// already carries, not how many sequences run.
//
// A budget of 0 or below is unknown and caps nothing; a perRank of 0 or below
// is no cap and stays no cap. k below 0 is read as 0.
func StepBudgetCap(perRank, budget int64, specTokens int) int64 {
	if budget <= 0 || perRank <= 0 {
		return perRank
	}
	step := int64(1 + max(specTokens, 0))
	return min(perRank, (budget+step-1)/step)
}

// StepBudgetMix is what a running request spends of a step's token budget
// beside its 1 + k decode tokens (StepBudgetCapMix): the slots a draft model
// takes and the prefill a running request carries a step.
type StepBudgetMix struct {
	// DraftSlots is d, the new slots a drafter takes a step: 1 for a draft
	// model (vLLM v0.34, max_num_new_slots_for_drafting), 0 for EAGLE, MTP
	// and the n-gram drafters.
	DraftSlots int
	// ComputedPrompt is P, the prompt tokens the engine computes a request
	// (cached ones excluded; 0 on a P/D decode, whose prompt was computed by
	// prefill), OutputTokens O, and Accepted a, the drafts accepted a step.
	ComputedPrompt, OutputTokens, Accepted float64
}

// prefillPerStep is P x (1 + a) / O: the prompt tokens a running request
// carries a step, its computed prompt over the steps its output takes; 0
// where any term is unread.
func (m StepBudgetMix) prefillPerStep() float64 {
	if !(m.ComputedPrompt > 0) || !(m.OutputTokens > 0) || !Finite(m.ComputedPrompt) || !Finite(m.OutputTokens) {
		return 0
	}
	a := m.Accepted
	if !(a > 0) || !Finite(a) {
		a = 0
	}
	return m.ComputedPrompt * (1 + a) / m.OutputTokens
}

// StepBudgetCapMix is StepBudgetCap with the rest of what a running request
// spends of the budget a step: B / ((1 + k) + d + P x (1 + a) / O), rounded
// up as StepBudgetCap is, never above perRank. Every term is the engine's
// arguments or the learned mix; nothing is fitted. With the zero mix it is
// StepBudgetCap. On a lab staircase (three budgeted arms, EAGLE k 3 and 1,
// a draft model k 3) the plateau of running requests read within 2% of it,
// where ceil(B / (1 + k)) read 17% to 50% high.
func StepBudgetCapMix(perRank, budget int64, specTokens int, mix StepBudgetMix) int64 {
	if budget <= 0 || perRank <= 0 {
		return perRank
	}
	step := int64(1 + max(specTokens, 0) + max(mix.DraftSlots, 0))
	prefill := mix.prefillPerStep()
	if prefill == 0 {
		// Whole tokens a request: the integer rounding StepBudgetCap takes.
		return min(perRank, (budget+step-1)/step)
	}
	return min(perRank, int64(math.Ceil(float64(budget)/(float64(step)+prefill))))
}

// DraftSlotsOf is StepBudgetMix.DraftSlots for a vLLM speculative config,
// --speculative-config's JSON as the flags state it: 1 where its method is
// a draft model (vLLM v0.34, max_num_new_slots_for_drafting), 0 for any
// other method or none.
func DraftSlotsOf(speculativeConfig string) int {
	if strings.Contains(speculativeConfig, `"draft_model"`) {
		return 1
	}
	return 0
}
