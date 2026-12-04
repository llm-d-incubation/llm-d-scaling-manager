package saturation

import (
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// ITLTier is the what-if tier (whatif.TierOLS and the rest) of the line a
// variant was priced on, from the source its ITL learner report names and
// whether the line was borrowed (domain.BorrowedITLLine): "" when the
// variant held no line.
func ITLTier(source learn.Source, borrowed bool) string {
	switch {
	case source == itlSourceOLS:
		return whatif.TierOLS
	case source == itlSourceHeld:
		return whatif.TierHeld
	case source == itlSourcePinned:
		return whatif.TierPinnedB
	case borrowed:
		return whatif.TierBorrowed
	}
	return ""
}

// Read-only views of the analyzer's learned state for the what-if planner
// (docs/proposals/slo-capacity-planner.md, "Packaging": accessors). A replay
// stopped at a cycle reads them (learnreplay.StateAt); none changes what the
// analyzer decides next.

// ITLReadings is a copy of the ITL readings filed under key, a pricing key
// as the ITL learner's report names it (learn.Report.PricingKey): the main
// and steady windows, and the above-band fallback's.
func (a *SaturationAnalyzer) ITLReadings(key string) itl.KeyReadings {
	return a.itlTracker.Readings(key)
}

// ITLSlopeFittedAt is when the slope the tracker holds for key, a pricing
// key, was fitted, zero with none: a cycle whose time it is fitted the slope
// a later hold of the key holds (itl.Tracker.Slopes). A full fit resting
// between the tier's clear and set values fits none.
func (a *SaturationAnalyzer) ITLSlopeFittedAt(key string) time.Time {
	return a.itlTracker.Slopes()[key].FittedAt
}

// ITLWindowKey is the key a variant's own ITL readings are filed under, the
// one the analyzer reads its window by, whether or not a line was fitted
// from it: the capacity planner's decode fallback reads the readings of a
// variant whose report names no pricing key (SwitchDecodeFallbackLine).
func (a *SaturationAnalyzer) ITLWindowKey(namespace, modelID, variant, accelerator string, gpus int) string {
	return a.itlWindowKey(namespace, modelID, variant, accelerator, gpus)
}

// ITLOneSided is how the analyzer last priced the line filed under key
// one-sided at the sequence cap (SwitchITLOneSidedAtCap): the admission's
// one-sided fields, at its pricing k and its prior on B, for itl.Refit, and
// raised, whether that line was priced at the prior
// (itl.Reading.PinnedAtBPrior). The zero Admission and false for a key it
// has not priced so, or with the switch off.
func (a *SaturationAnalyzer) ITLOneSided(key string) (adm itl.Admission, raised bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rec := a.itlOneSidedLast[key]
	return rec.adm, rec.raised
}

// PricingBatchCap is the batch cap per engine rank the analyzer prices a
// variant at and its source ("flags", "declared", "learned", "default",
// "step-budget", or "" with none), in pricingBatchCap's order. learning is
// the policy's enableBatchCapLearning. A learned cap read here is not stamped
// as used. With SwitchPlannerCapAtStepBudget on, the cap is held to the batch
// the step budget runs, source "step-budget" where that lowers it
// (atStepBudget).
func (a *SaturationAnalyzer) PricingBatchCap(namespace, modelID, variant string,
	params *capacity.EngineParams, learning bool) (perRank int64, source string) {
	return a.PricingBatchCapAt(namespace, modelID, variant, params, learning, whatif.StepBudgetMix{})
}

// PricingBatchCapAt is PricingBatchCap at the step-budget mix the variant
// served (whatif.StepBudgetCapMix): its computed prompt, output and the
// accepted drafts a step its rows read.
func (a *SaturationAnalyzer) PricingBatchCapAt(namespace, modelID, variant string,
	params *capacity.EngineParams, learning bool, mix whatif.StepBudgetMix) (perRank int64, source string) {
	p := a.pricingBatchCapFor(namespace, modelID, variant, params, learning, false)
	p = atStepBudget(p, params, a.plannerCapAtStepBudget, mix)
	return p.perRank, p.source
}
