package learnreplay

import (
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// stepTokensWindow is the window the collector takes the tokens-per-iteration
// rates over (registration.TTFTInputWindow, [1m]): the most seconds one row
// stands for, and what the first cycle's rows stand for.
const stepTokensWindow = time.Minute

// noteStepTokens adds a cycle's rows' tokens-per-iteration histograms into
// steps, by variant (VariantState.StepTokens), each standing for since, the
// time since the cycle before (stepTokensWindow at the first), at most
// stepTokensWindow. A row with no series adds nothing, so a recording made
// before the series was recorded leaves steps empty.
//
// With prompts (saturation.SwitchStepBudgetPromptReading), a row also adds
// its computed-prompt histogram (capacity.StepTokens.AddPrompts), over the
// same [1m] window. vLLM observes that histogram once per request, when it
// finishes, not when its prefill ran: a minute's prompts are those that
// finished in it, and a request that was aborted is not counted. Pooled over
// the whole replay that is the same set of prompts, a few seconds late. A row
// with prompts and no iteration series pools its prompts, but the class is
// still reported only where an iteration series was read
// (cmd/capacity-planner, stepBudgetBindingOf).
//
// With kOf (saturation.SwitchStepBudgetDecodeReading; nil where off), a row
// with an iteration series also pools what its steps scheduled
// (capacity.StepTokens.AddScheduled), its acceptance read against its
// variant's k.
func noteStepTokens(steps map[string]*capacity.StepTokens, rows []domain.ReplicaMetrics, since time.Duration, prompts bool,
	kOf whatif.MaxAccepted) {
	seconds := min(since, stepTokensWindow).Seconds()
	for _, rm := range rows {
		if len(rm.IterationTokensBuckets) == 0 && (!prompts || len(rm.ComputedTokensBuckets) == 0) {
			continue
		}
		s := steps[rm.VariantName]
		if s == nil {
			s = &capacity.StepTokens{}
			steps[rm.VariantName] = s
		}
		s.Add(rm.IterationTokensBuckets, seconds)
		if prompts {
			s.AddPrompts(rm.ComputedTokensBuckets, seconds)
		}
		if kOf != nil && len(rm.IterationTokensBuckets) > 0 {
			s.AddScheduled(rm, kOf(rm.VariantName), seconds)
		}
	}
}

// scheduledK is the k noteStepTokens reads each variant's acceptance
// against, where on (saturation.SwitchStepBudgetDecodeReading): its engine
// flags' num_speculative_tokens in store, as maxAccepted reads it, under no
// other switch, since a step's budget is set by k whatever reads the
// acceptance. Nil where off.
func scheduledK(store *capacity.Store, in domain.AnalyzerInput, on bool) whatif.MaxAccepted {
	if !on {
		return nil
	}
	return maxAccepted(store, in, true)
}

// StepBudgetBinding is whether the variant's step budget binds: its engine
// parameters' budget (capacity.EngineParams.StepBudget) against its pooled
// iterations (StepTokens). It is the engine class the queue model's prior
// (issue llm-d-incubation/llm-d-scaling-manager#387) and the aggregated TTFT
// model will key on; no figure reads it yet.
//
// With saturation.SwitchStepBudgetPromptReading on in the replay, it adds the
// reading of capacity.BindingOptions: the computed prompts above the budget.
// A P/D decode variant is read as one (capacity.BindingOptions.Decode): with
// no chunked prompt seen it reads unknown, not does-not-bind, since its
// decode steps never count past the budget (issue #533). With
// saturation.SwitchStepBudgetDecodeReading it reads such a pool by the tokens
// its steps scheduled (capacity.BindingOptions.Scheduled): k and a draft
// model's slot from the engine's flags.
func (v *VariantState) StepBudgetBinding() capacity.StepBudgetBinding {
	o := capacity.BindingOptions{Prompts: v.stepBudgetPrompts,
		Decode: domain.CanonicalRole(v.Role) == domain.RoleDecode, Scheduled: v.stepBudgetScheduled}
	if v.Params != nil {
		o.SpecTokens, o.DraftSlots = v.Params.SpeculativeTokens(), whatif.DraftSlotsOf(v.Params.SpeculativeConfig)
	}
	return v.StepTokens.BindingWith(v.Params.StepBudget(), o)
}
