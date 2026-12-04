package slo

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchPlannerKVTier is the replay switch for the CPU KV tier's limit on
// the prefill knee (docs/proposals/shared-knee.md, step 4, "3. KV storage
// tier"). On, a prefill variant whose rows state a KV offload tier's size
// beside their GPU KV (domain.ReplicaMetrics.KVTierTokens) prices its knee
// with the tier's hit at the rate priced: the reuse-gap law in its tier mode
// over the variant's prompt window (whatif.PromptWindow.TierHit), the knee
// the fixed point of the rate at that hit (whatif.TierKnee, set on
// whatif.Prefill.Tier), named whatif.BoundKVTier where it binds. It binds
// only where the window read the share of the prompt computed rising with
// the tier's store rate: elsewhere the tier's limit is a lower bound, which
// never sets the knee, so a fleet whose tier never saturated prices as
// before, to the bit.
//
// The window is the one this analyzer keeps per prefill variant (promptSpread)
// and the capacity planner keeps the same way (learnreplay's ttftSamples), and
// both price it through the same whatif function, so the two read one limit.
// Planner-only: off from the constructor, on in the planner
// (learnreplay.PlannerSwitches), where it also prices the prefix hit at
// another count with the tier's size (whatif.PromptWindow.HitModelWithTiers).
const SwitchPlannerKVTier = "planner-kv-tier"

// SwitchPlannerKVTierHold is the replay switch for the tier's hit from its
// own holding time (issue llm-d-incubation/llm-d-scaling-manager#654,
// whatif.PromptWindow.TierHoldHit): with SwitchPlannerKVTier on, the tier's
// hit at a rate is the reusable share times the share of the session reuse
// gaps under T_tier, the tier's bytes over its store rate, in place of the
// GPU residency law's tier mode, which does not close where the GPU holds no
// block across a reuse gap. The gaps are the decode pods' (noted into the
// prefill's prompt window each cycle), else the tier pod's own. Off from the
// constructor and, until its pre-registered score passes, in the planner.
const SwitchPlannerKVTierHold = "planner-kv-tier-hold"

// tierHit is the variant's tier law over its prompt window at pods prefill
// pods, read at the cycle the window last noted: the rate and the hit this
// cycle's prompt was read at (whatif.TierHit.PromptRate, Hit). With
// SwitchPlannerKVTierHold on, decodeRows' reuse gaps are noted into the
// window first and the law is the hold law. nil with the switch off, no
// window, or no stated tier.
func (a *Analyzer) tierHit(key string, pods int, decodeRows []domain.ReplicaMetrics) *whatif.TierHit {
	if !a.plannerKVTier {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.prompts[key]
	if w == nil {
		return nil
	}
	var t *whatif.TierHit
	if a.plannerKVTierHold {
		w.window.NoteSessionGaps(int(a.cycle), decodeRows)
		t = w.window.TierHoldHit(w.window.HitFitCount(pods))
	} else {
		t = w.window.TierHit(w.window.HitFitCount(pods))
	}
	if pts := w.window.TierPoints(); t != nil && len(pts) > 0 {
		last := pts[len(pts)-1]
		t.PromptRate, t.Hit = last.Rate, last.Hit
	}
	return t
}
