package main

import (
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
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

// kvTierHoldFlag is --prefill-kv-tier-hold (slo.SwitchPlannerKVTierHold).
const kvTierHoldFlag = "prefill-kv-tier-hold"

// kvTierHoldUsage is the flag's help.
const kvTierHoldUsage = "provisional: price the CPU KV tier's hit from the tier's own holding time, T_tier = its bytes over its store " +
	"bytes a second, against the session reuse gaps (the decode pods' vllm:kv_block_reuse_gap_seconds, else the tier pod's own), " +
	"in place of the GPU residency law, which does not close where the GPU holds no block across a reuse gap. Each load's row " +
	"then states the tier's predicted hit and the computed tokens a request (prefillTier). Off by default"

// priceKVTier sets the tier's law on the fleet's prefill, with the switch on
// and a tier stated. The hit is the one the prompt is priced at
// (pricedComputedHit), so a hit moved to another count is moved by the rate
// from there.
func (pf *pricedFleet) priceKVTier(ps *learnreplay.PrefillState) {
	if ps == nil || !ps.KVTier {
		return
	}
	fit := pf.promptWindow.HitFitCount(ps.Pods)
	t := pf.promptWindow.TierHit(fit)
	if ps.KVTierHold {
		t = pf.promptWindow.TierHoldHit(fit)
	}
	if t == nil {
		return
	}
	if h, ok := pf.pricedComputedHit(); ok {
		t.Hit = h
	}
	pf.fleet.Prefill.Tier = t
	if t.Hold != nil {
		h := t.Hold
		pf.assume("CPU KV tier hit from its holding time (%s): T_tier = %s bytes a pod over the store line %s + %s x a pod's r/s bytes/s; "+
			"reusable share %.3f (median of %d cycles whose T_tier held %.0f%% of the gaps); gaps: %s",
			slo.SwitchPlannerKVTierHold, num(round(h.TierBytes)), num(round(h.StoreBase)), num(round(h.StorePerRate)), h.Reusable,
			h.ReusableCycles, 100*prefill.HoldReusableMinCDF, h.GapSource)
		if t.Measured {
			pf.assume("prefill knee priced with the CPU KV tier's hit at the rate priced: its miss rose with the store rate from "+
				"%s bytes/s a pod (%s)", num(round(t.Onset.Value)), slo.SwitchPlannerKVTierHold)
		}
		return
	}
	if t.Measured {
		pf.assume("prefill knee priced with the CPU KV tier's hit at the rate priced: its miss rose with the store rate from "+
			"%s bytes/s a pod, and the reuse gaps' elasticity read %.2f (%s)", num(round(t.Onset.Value)), t.Model.A, slo.SwitchPlannerKVTier)
	}
}

// tierHitAt is the CPU KV tier's hold law at the fleet rate on the fleet's
// prefill (whatif.TierHit.PricedAt), nil where the fleet prices none.
func (sf *servedFleet) tierHitAt(rate float64) *whatifapi.ReportTierHit {
	if sf == nil || sf.pf == nil {
		return nil
	}
	p := sf.pf.fleet.Prefill
	t := p.Tier
	if t == nil || t.Hold == nil {
		return nil
	}
	got, ok := t.PricedAt(max(p.Replicas, 1), rate, p.PromptTokens)
	if !ok {
		return nil
	}
	out := &whatifapi.ReportTierHit{TierHit: got.TierHit, GPUHit: got.GPUHit, TotalHit: got.TotalHit,
		ComputedTokens: got.ComputedTokens, Reusable: t.Hold.Reusable, GapSource: t.Hold.GapSource}
	if h := got.HoldSeconds; !math.IsInf(h, 0) && !math.IsNaN(h) {
		out.HoldSeconds = &h
	}
	return out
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
