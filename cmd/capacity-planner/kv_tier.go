package main

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// The CPU KV tier's limit on the prefill knee (slo.SwitchPlannerKVTier,
// docs/proposals/shared-knee.md, step 4): with the switch on, a prefill
// variant whose rows state a KV offload tier's size beside their GPU KV
// prices its knee with the tier's hit at the rate priced
// (whatif.PromptWindow.TierHit on the prompt window the replay keeps as the
// slo analyzer keeps it, set on whatif.Prefill.Tier). The knee falls only
// where the window read the share of the prompt computed rising with the
// tier's store rate; elsewhere the tier is a lower bound and the knee is as
// before, to the bit.

// priceKVTier sets the tier's law on the fleet's prefill, with the switch on
// and a tier stated. The hit is the one the prompt is priced at
// (pricedComputedHit), so a hit moved to another count is moved by the rate
// from there.
func (pf *pricedFleet) priceKVTier(ps *learnreplay.PrefillState) {
	if ps == nil || !ps.KVTier {
		return
	}
	t := pf.promptWindow.TierHit(pf.promptWindow.HitFitCount(ps.Pods))
	if t == nil {
		return
	}
	if h, ok := pf.pricedComputedHit(); ok {
		t.Hit = h
	}
	pf.fleet.Prefill.Tier = t
	if t.Measured {
		pf.assume("prefill knee priced with the CPU KV tier's hit at the rate priced: its miss rose with the store rate from "+
			"%s bytes/s a pod, and the reuse gaps' elasticity read %.2f (%s)", num(round(t.Onset.Value)), t.Model.A, slo.SwitchPlannerKVTier)
	}
}

// hitModelOf is the prompt window's reuse-gap law on fitCount pods, with the
// tier's stated size where the switch is on (whatif.PromptWindow
// .HitModelWithTiers).
func hitModelOf(ps *learnreplay.PrefillState, fitCount int) *prefill.HitModel {
	if ps.KVTier {
		return ps.PromptWindow.HitModelWithTiers(fitCount)
	}
	return ps.PromptWindow.HitModel(fitCount)
}
