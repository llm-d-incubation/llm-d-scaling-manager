package saturation

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchMuAtStepBudget is the replay switch for the batch the derived mu is
// priced at (issue llm-d-incubation/llm-d-scaling-manager#302).
//
// On, the cap the derived mu prices one vLLM engine rank at is held to what
// its step token budget runs: ceil(budget / (1 + k)) sequences with k
// speculative tokens (whatif.StepBudgetCap). vLLM's scheduler takes 1 + k
// tokens of the budget per running request until it is spent, so a rank
// priced at its max_num_seqs above that batch is priced at a
// throughput it cannot run. Off, as before, at the batch cap alone.
//
// On from the constructor and in the planner (learnreplay.PlannerSwitches),
// since v0.14.1: the planner's replay of the controller prices the batch its
// knee does (docs/proposals/shared-knee.md, step 2), at the corrected cap
// B / ((1 + k) + d + P (1 + a) / O) with the live accepted drafts a
// (whatif.StepBudgetCapMix). On a lab staircase that cap read three arms
// within 2% and a held-out arm, predicted before its data, at +2.9% (43.6
// running against 42.4 at the measured a = 0.892); ceil(B / (1 + k)) read
// 17% to 50% high. The expected effect on: nothing on a dense engine
// with the default budget (8192 tokens against a cap of 256 or 1024, k up to
// 7); a wide-EP decode with the batched all-to-all's budget of 256 and MTP
// k = 3 is priced at 64 sequences a rank where it was priced at 256, so its
// derived mu, and the capacity it sells, falls up to four times (two times at
// k = 1) where the KV would have held the larger batch. That is the safe
// direction, but no recording holds an MTP or a wide-EP engine to check it
// on: the evidence is synthetic (the unit tests, from the scheduler's rule).
const SwitchMuAtStepBudget = "mu-at-step-budget"

// stepMixOf is a replica's step-budget mix (atStepBudget): the computed
// prompt a request on its role (none on a P/D decode, whose prompt prefill
// computed), the output, and the accepted drafts a step the replica read
// live; an unread acceptance reads 0, the lenient side (a higher cap).
func stepMixOf(role string, computedPrompt, outputTokens float64, rm domain.ReplicaMetrics) whatif.StepBudgetMix {
	mix := whatif.StepBudgetMix{ComputedPrompt: computedPrompt, OutputTokens: outputTokens}
	if domain.CanonicalRole(role) == domain.RoleDecode {
		mix.ComputedPrompt = 0
	}
	if rm.SpecAcceptedPerStepKnown {
		mix.Accepted = rm.SpecAcceptedPerStep
	}
	return mix
}

// SwitchPlannerCapAtStepBudget is SwitchMuAtStepBudget for the capacity
// planner: the batch cap per rank the planner reads (PricingBatchCap), and so
// its decode knee, held to the step budget's batch. Planner-only and off from
// the constructor; the planner's replay turns it on
// (learnreplay.PlannerSwitches): it only lowers the cap, and moves no
// committed recording, whose budgets all run their caps.
//
// The cap is not gated on the measured step-budget class
// (capacity.StepBudgetBinding, issue
// llm-d-incubation/llm-d-scaling-manager#557). The two answer different
// questions. The cap lowers only where ceil(budget / (1 + k)) is under the
// batch cap, and there the arithmetic is the proof: a step of that batch
// asks for more tokens than the scheduler grants, at any load. The class
// reads whether prompts were chunked at the load recorded, and its
// iterations cannot show a full decode step at all (a decode pool reads
// unknown, capacity.StepBudgetDecodeSteps). Its "does not bind" on an
// aggregated pod says no prompt outran the budget, not that the batch the
// knee is priced at fits in a step: a pod of budget 2048, k = 3 and cap 1024
// reads does-not-bind on short prompts, and still runs at most 512
// sequences a step. Skipping the cap there would price a batch the engine
// cannot step.
const SwitchPlannerCapAtStepBudget = "planner-cap-at-step-budget"

// SwitchStepBudgetPromptReading is the replay switch for the reading the
// step-budget class adds to the iteration share (capacity.BindingOptions,
// issue llm-d-incubation/llm-d-scaling-manager#533): the computed prompts
// longer than the budget, which an aggregated pod's decode iterations do not
// dilute. The analyzer accepts the switch and does
// nothing with it: the class is the planner's report alone
// (learnreplay.VariantState.StepBudgetBinding), and nothing in the controller
// reads it. Planner-only: off from the constructor, on in the planner
// (learnreplay.PlannerSwitches). No committed recording carries the
// tokens-per-iteration series, so no golden moves; the evidence is synthetic
// (the unit tests).
const SwitchStepBudgetPromptReading = "step-budget-prompt-reading"

// SwitchStepBudgetDecodeReading is the replay switch for the step-budget
// class's reading of a decode pool by the tokens its steps scheduled
// (capacity.BindingOptions.Scheduled, issue
// llm-d-incubation/llm-d-scaling-manager#533 item 2): the requests a step ran
// (generated tokens over 1 + the accepted drafts a step) times 1 + k, plus
// the prompt it computed, over the budget. Without it a decode pool reads
// unknown, since its iterations never count past the budget; a speculating
// one emits 1 + alpha of the 1 + k it schedules a request, so its
// iterations read even further under it. The analyzer accepts the switch and
// does nothing with it: the class is the planner's report alone, and nothing
// in the controller reads it. Planner-only: off from the constructor, on in
// the planner (learnreplay.PlannerSwitches). No committed recording carries
// the tokens-per-iteration series, so no golden moves; the evidence is
// synthetic (the unit tests) and the lab staircase its threshold cites.
const SwitchStepBudgetDecodeReading = "step-budget-decode-reading"

// atStepBudget is p held to the batch params' step budget runs, with its
// source batchCapStepBudget where that lowers it; p itself with on false, on
// an engine other than vLLM (SGLang's chunked prefill size is not a decode
// step budget), where the budget is unknown, or where p is no cap (a zero
// perRank stays zero: the budget alone is not a cap any reader prices).
//
// k is num_speculative_tokens as the flags state it; an MTP engine that
// leaves it to the model's default reads k = 0 and is held to the budget
// alone, the lenient side.
//
// mix is what else a running request spends of the budget a step
// (whatif.StepBudgetCapMix): its computed prompt over its output, at the
// accepted drafts a step the engine reads live. The draft model's slot is
// read here from the flags. The zero mix is ceil(budget / (1 + k)).
func atStepBudget(p pricedBatchCap, params *capacity.EngineParams, on bool, mix whatif.StepBudgetMix) pricedBatchCap {
	if !on || params == nil || params.Engine == inferenceengine.EngineSGLang {
		return p
	}
	mix.DraftSlots = whatif.DraftSlotsOf(params.SpeculativeConfig)
	// The resolved budget, as every other reader of it (steadyBatch, the
	// k2 ITL bound): 0, unknown, caps nothing.
	capped := whatif.StepBudgetCapMix(p.perRank, params.EffectiveMaxBatchedTokens, params.SpeculativeTokens(), mix)
	if p.perRank > 0 && capped < p.perRank {
		p.perRank, p.source = capped, batchCapStepBudget
	}
	return p
}
