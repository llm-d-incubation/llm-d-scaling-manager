package whatif

import (
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// The CPU KV tier's hit from the tier's own holding time
// (prefill.TierHold, issue llm-d-incubation/llm-d-scaling-manager#654),
// behind slo.SwitchPlannerKVTierHold. The window reads every input of the
// law from the fleet it serves:
//
//   - the tier's bytes a pod, vllm:kv_offload_config_info (TierSizes);
//   - the store bytes a second a pod against a pod's request rate, the
//     tier row's use fit (FitUse over the store rate), so T_tier at any
//     load is the tier's bytes over that line;
//   - the reuse gaps of the prefixes the tier would serve: first the gaps
//     the pods past the prefill record (NoteSessionGaps: in P/D the decode
//     pods, whose GPU holds a session's history across its turns, so their
//     vllm:kv_block_reuse_gap_seconds is the session's gap,
//     GapSourceSession); where none was read, the tier pod's own GPU
//     reuse gaps (GapSourceTierPod), which see only the gaps under the
//     GPU's own horizon, so they read the gaps short and the hit high;
//     with neither, no law;
//   - the reusable share, the median tier hit over the cycles whose T_tier
//     held nearly every gap (prefill.FitTierHold);
//   - the GPU's share, the GPU residency law's where it closes (HitModel),
//     else the window's (TierLoad).
//
// No figure of a lab run is a default here: a fleet with no gap histogram,
// no store rate rising with its load, or no cycle where the tier held its
// gaps prices no law.

// The gap histogram's sources (prefill.TierHold.GapSource).
const (
	// GapSourceSession is the reuse gaps of the pods past the prefill that
	// hold a session's prefix (NoteSessionGaps).
	GapSourceSession = "session reuse gaps (decode pods' vllm:kv_block_reuse_gap_seconds)"
	// GapSourceTierPod is the tier pod's own GPU reuse gaps, read short:
	// only the gaps under the GPU's own horizon are seen.
	GapSourceTierPod = "the tier pod's own GPU reuse gaps (vllm:kv_block_reuse_gap_seconds), censored at the GPU's horizon: gaps read short, hit read high"
)

// TierHoldWindowCycles is how many of a prefill variant's latest cycles
// that stated a tier the hold law is read over: a day at the default 15 s
// cycle, so a day's load cycle spans the store line. Stated, not measured.
const TierHoldWindowCycles = 5760

// holdSample is one cycle of the hold law's history: the fleet's request
// rate and its pods, a pod's store bytes a second (storeOK with a store
// read), the tier's bytes a pod, the tier's hit out of the tokens the GPU
// did not hold (tierHitOK with a split by tier read), the total hit (1 -
// computed / whole prompt; hitOK with a whole prompt), and the reuse-gap
// histograms, upper bound to rate: the session's (NoteSessionGaps) and the
// tier pod's own. No field holds a NaN, so two histories read from the same
// cycles compare equal.
type holdSample struct {
	cycle                          int
	rate                           float64
	pods                           int
	store, tierBytes, tierHit, hit float64
	storeOK, tierHitOK, hitOK      bool
	sessionGap, ownGap             map[float64]float64
}

// noteHold keeps s's tier readings in the hold history, where its rows
// stated a tier's bytes: a fleet with no tier keeps nothing.
func (w *PromptWindow) noteHold(s promptSample) {
	k, t := s.kvTier, s.tiers
	if k.sizedRows == 0 || !(k.tierBytes > 0) || s.pods < 1 {
		return
	}
	h := holdSample{cycle: s.cycle, rate: s.request, pods: s.pods, tierBytes: k.tierBytes / float64(k.sizedRows), ownGap: s.reuseGap}
	if k.storeRows > 0 {
		h.store, h.storeOK = k.storeBytes/float64(k.storeRows), true
	}
	if s.whole > 0 && s.wholeComputed > 0 {
		h.hit, h.hitOK = min(max(1-s.wholeComputed/s.whole, 0), math.Nextafter(1, 0)), true
	}
	if notGPU := t.whole - t.cached[SourceDevice]; t.whole > 0 && notGPU > 0 {
		var outer float64
		for src, v := range t.cached {
			if src != SourceDevice {
				outer += v
			}
		}
		h.tierHit, h.tierHitOK = min(max(outer/notGPU, 0), 1), true
	}
	w.hold = append(w.hold, h)
	if len(w.hold) > TierHoldWindowCycles {
		w.hold = w.hold[len(w.hold)-TierHoldWindowCycles:]
	}
}

// NoteSessionGaps adds the reuse-gap histograms of rows, the pods past the
// prefill that hold a session's prefix (in P/D, the decode pods), to the
// hold history's cycle. A cycle the history did not keep, or rows with no
// histogram, leave the window as it is. The histogram is a new map, so a
// clone taken before keeps its own.
func (w *PromptWindow) NoteSessionGaps(cycle int, rows []domain.ReplicaMetrics) {
	if w == nil || len(w.hold) == 0 {
		return
	}
	h := &w.hold[len(w.hold)-1]
	if h.cycle != cycle {
		return
	}
	var add map[float64]float64
	for _, rm := range rows {
		add = addLatencyBuckets(add, rm.KVReuseGapBuckets)
	}
	if len(add) == 0 {
		return
	}
	for le, r := range h.sessionGap {
		add[le] += r
	}
	h.sessionGap = add
}

// holdGap is the history's gap histogram for the law and its source: the
// session gaps where any were read, else the tier pod's own; nil with
// neither.
func (w *PromptWindow) holdGap() ([]prefill.ReuseBucket, string) {
	session, own := map[float64]float64{}, map[float64]float64{}
	for _, h := range w.hold {
		for le, r := range h.sessionGap {
			session[le] += r
		}
		for le, r := range h.ownGap {
			own[le] += r
		}
	}
	if b := reuseBuckets(session); len(b) > 0 {
		return b, GapSourceSession
	}
	if b := reuseBuckets(own); len(b) > 0 {
		return b, GapSourceTierPod
	}
	return nil, ""
}

// HoldPoints is the hold history's cycles as the law reads them: each
// cycle's T_tier, the tier's bytes a pod over the store bytes a second a pod
// it read, and its tier hit. A cycle with no store or no split by tier read
// is left out.
func (w *PromptWindow) HoldPoints() []prefill.HoldPoint {
	if w == nil {
		return nil
	}
	var out []prefill.HoldPoint
	for _, h := range w.hold {
		if !h.storeOK || !(h.store > 0) || !h.tierHitOK {
			continue
		}
		out = append(out, prefill.HoldPoint{HoldSeconds: h.tierBytes / h.store, TierHit: h.tierHit})
	}
	return out
}

// holdUsePoints is the history as the store line and the onset read it:
// Use a pod's store bytes a second, Rate a pod's requests a second, Cost the
// share of the prompt computed.
func (w *PromptWindow) holdUsePoints() []UsePoint {
	out := make([]UsePoint, 0, len(w.hold))
	for _, h := range w.hold {
		if !h.hitOK {
			continue
		}
		use := math.NaN()
		if h.storeOK {
			use = h.store
		}
		out = append(out, UsePoint{Use: use, Rate: h.rate / float64(h.pods), Cost: 1 - h.hit})
	}
	return out
}

// TierHoldHit is TierHit with the hold law (prefill.TierHold) in place of
// the reuse-gap law's tier mode, read over the hold history: nil where no
// cycle stated a tier's bytes, the store rate did not rise with a pod's
// rate (FitUse), or the law does not close (prefill.FitTierHold). FitRate
// is the history's mean rate; PromptRate and Hit the prompt window's, the
// rate and the hit the priced prompt was read at. Model is the GPU
// residency law over the prompt window where it closes (it prices the
// GPU's share), nil otherwise; the GPU's share is the prompt window's
// otherwise. Measured, as in TierHit, where the computed share rose with the
// store rate a pod across the history (OnsetOf): only there does the knee it
// gives bind.
func (w *PromptWindow) TierHoldHit(fitCount int) *TierHit {
	if w == nil || len(w.hold) == 0 {
		return nil
	}
	ups := w.holdUsePoints()
	fit := FitUse(ups)
	gap, source := w.holdGap()
	if !fit.OK || gap == nil {
		return nil
	}
	var rates, bytes float64
	for _, h := range w.hold {
		rates += h.rate
		bytes += h.tierBytes
	}
	fitRate, bytesPerPod := rates/float64(len(w.hold)), bytes/float64(len(w.hold))
	var prompt float64
	pts := w.TierPoints()
	for _, p := range pts {
		prompt += p.Rate
	}
	h, okH := w.ComputedHit()
	if len(pts) == 0 || !(prompt > 0) || !okH || !(fitRate > 0) {
		return nil
	}
	tiers, _, _ := w.TierSizes()
	m := w.hitModel(fitCount, tiers)
	gpu := 0.0
	if tl, ok := w.TierLoad(); ok {
		gpu = tl.Shares[SourceDevice]
	}
	hold, ok := prefill.FitTierHold(prefill.TierHoldInputs{Gap: gap, GapSource: source, TierBytes: bytesPerPod,
		StoreBase: fit.Base, StorePerRate: fit.PerRate, Points: w.HoldPoints(), GPUHit: min(max(gpu, 0), math.Nextafter(1, 0)),
		GPU: m, FitCount: max(fitCount, 1), FitRate: fitRate})
	if !ok {
		return nil
	}
	t := &TierHit{Model: m, Hold: &hold, FitRate: fitRate, PromptRate: prompt / float64(len(pts)), Hit: h, Onset: OnsetOf(ups)}
	t.Measured = t.Onset.Reached
	return t
}

// TierHitPriced is the hold law's figures at one fleet rate on count
// prefill pods (TierHit.PricedAt): T_tier, the tier's hit, the GPU's share,
// the total, and the computed tokens a request, computed (the prompt's at
// the rate it was read) times the law's scale to rate.
type TierHitPriced struct {
	HoldSeconds, TierHit, GPUHit, TotalHit, ComputedTokens float64
}

// PricedAt is t's hold law at the fleet rate on count pods, computed the
// computed tokens a request at the rate the prompt was read; false with no
// hold law or a rate it does not price.
func (t *TierHit) PricedAt(count int, rate, computed float64) (TierHitPriced, bool) {
	if t == nil || t.Hold == nil || count < 1 {
		return TierHitPriced{}, false
	}
	gpu, tier, total, ok := t.Hold.HitAt(count, rate)
	if !ok {
		return TierHitPriced{}, false
	}
	s, ok := t.computedScale(count, t.promptFrom(), rate/t.FitRate)
	if !ok {
		return TierHitPriced{}, false
	}
	return TierHitPriced{HoldSeconds: t.Hold.HoldSeconds(rate / float64(count)), TierHit: tier, GPUHit: gpu, TotalHit: total,
		ComputedTokens: computed * s}, true
}

// promptFrom is the rate the priced prompt was read at, over FitRate: 1 for
// the window's mean.
func (t *TierHit) promptFrom() float64 {
	if Finite(t.PromptRate) && t.PromptRate > 0 {
		return t.PromptRate / t.FitRate
	}
	return 1
}

// computedScale is the computed tokens a request at to times FitRate on
// count pods over those at from times it, by the hold law where t has one,
// else the reuse-gap law's tier mode.
func (t *TierHit) computedScale(count int, from, to float64) (float64, bool) {
	if t.Hold != nil {
		return t.Hold.ComputedScaleAtRate(count, from*t.FitRate, to*t.FitRate, t.Hit)
	}
	if t.Model == nil {
		return 0, false
	}
	return t.Model.ComputedScaleAtRate(count, from, to, t.Hit)
}
