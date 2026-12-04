package whatif

import (
	"fmt"
	"math"
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// The CPU KV tier's limit on the prefill knee (docs/proposals/shared-knee.md,
// "3. KV storage tier", and its order of work, step 4). A full tier has no
// knee of its own: when it is too small for the working set, the faster the
// fleet writes into it the sooner a block is overwritten, its hit falls, the
// computed tokens a request rise, and the prefill knee falls:
//
//	knee_prefill,tier = V_P / computed tokens per request at hit(tier, rate, N)
//
// The hit is the reuse-gap law's (prefill.HitModel) in its tier mode: a
// tier of Ratio times one pod's GPU KV, the ratio read from the sizes the
// engines state (vllm:kv_offload_config_info beside cache_config_info,
// domain.ReplicaMetrics.KVTierTokens); a tier with no stated size (a peer
// tier) stays unsized. How the hit moves with the rate is the law's
// elasticity a, read from the fleet's own readings (prefill.FitHitElasticity)
// only where its miss rose with the tier's store rate (OnsetOf, Use the
// store bytes a second, Cost the share of the prompt computed): the
// measured point the proposal asks for. The knee is then the fixed point of
// the rate in the knee priced at the hit at that rate (TierKnee), derived.
// Without that rise the tier never saturated: its limit is a lower bound at
// today's knee, which never sets the shared knee (FloorOf); with no sized
// tier, or no law, it is not seen.
//
// One window holds the learned state, the prompt window the slo analyzer and
// the capacity planner keep per prefill variant (PromptWindow), and one
// function prices it (TierKnee, through Prefill.Tier), so the controller and
// the planner read one limit from one traffic. Both behind
// slo.SwitchPlannerKVTier.

// kvTierSample is one cycle's tier readings over the counted rows of a
// PromptWindow sample: the tiers' stated sizes beside the GPU's, over the
// rows that state both, and the tier's store rate, over the rows that read
// it.
type kvTierSample struct {
	// tierTokens and tierBytes are the sized tiers' tokens and bytes,
	// summed over sizedRows rows that also state their GPU KV (gpuTokens,
	// summed over the same rows).
	tierTokens float64
	tierBytes  float64
	gpuTokens  float64
	sizedRows  int
	// storeBytes is the bytes a second the rows stored into their offload
	// tier (domain.KVTransferOffloadStore), over storeRows rows.
	storeBytes float64
	storeRows  int
}

// note folds one counted row into the sample.
func (s *kvTierSample) note(rm domain.ReplicaMetrics) {
	if gpu := float64(rm.TotalKvCapacityTokens); gpu > 0 && Finite(rm.KVTierTokens) && rm.KVTierTokens > 0 {
		s.tierTokens += rm.KVTierTokens
		if Finite(rm.KVTierBytes) && rm.KVTierBytes > 0 {
			s.tierBytes += rm.KVTierBytes
		}
		s.gpuTokens += gpu
		s.sizedRows++
	}
	for _, t := range rm.KVTransferRates {
		if t.Kind == domain.KVTransferOffloadStore && Finite(t.ByteRate) && t.ByteRate >= 0 {
			s.storeBytes += t.ByteRate
			s.storeRows++
		}
	}
}

// TierPoint is one cycle of a window as the tier reads it: the fleet's
// request rate, a pod's request rate and store bytes a second (NaN where no
// row read a store), and the total prefix hit, 1 - computed / whole prompt.
type TierPoint struct {
	Rate, PodRate, StoreBytes, Hit float64
	Pods                           int
}

// TierPoints is the window's cycles that read a whole prompt, oldest first.
func (w *PromptWindow) TierPoints() []TierPoint {
	if w == nil {
		return nil
	}
	var out []TierPoint
	for _, s := range w.samples {
		if !(s.whole > 0) || !(s.wholeComputed > 0) || s.pods < 1 {
			continue
		}
		p := TierPoint{Rate: s.request, PodRate: s.request / float64(s.pods), StoreBytes: math.NaN(), Pods: s.pods,
			Hit: min(max(1-s.wholeComputed/s.whole, 0), math.Nextafter(1, 0))}
		if k := s.kvTier; k.storeRows > 0 {
			p.StoreBytes = k.storeBytes / float64(k.storeRows)
		}
		out = append(out, p)
	}
	return out
}

// TierSizes is the tiers past the GPU whose sizes the window's rows state, as
// the law's tier mode reads them: one per-pod tier, of Ratio their tokens
// over the GPU KV of the same rows (the law sums a pod's tiers, so one
// holds them), and their bytes a pod. false where no row stated a tier's
// tokens beside its GPU KV.
func (w *PromptWindow) TierSizes() (tiers []prefill.HitTier, bytesPerPod float64, ok bool) {
	if w == nil {
		return nil, 0, false
	}
	var tokens, gpu, bytes float64
	rows := 0
	for _, s := range w.samples {
		tokens += s.kvTier.tierTokens
		gpu += s.kvTier.gpuTokens
		bytes += s.kvTier.tierBytes
		rows += s.kvTier.sizedRows
	}
	if !(gpu > 0) || !(tokens > 0) {
		return nil, 0, false
	}
	return []prefill.HitTier{{Ratio: tokens / gpu}}, bytes / float64(rows), true
}

// TierHit is the law of the hit at another rate on a prefill variant with a
// sized CPU KV tier (Prefill.Tier, TierKnee).
type TierHit struct {
	// Model is the law fitted with the tier's stated size, its A the
	// elasticity read where Measured. Under the hold law it is the GPU
	// residency law, nil where that does not close.
	Model *prefill.HitModel
	// Hold is the tier's hit from its own holding time (TierHoldHit,
	// slo.SwitchPlannerKVTierHold); where set it prices the hit at another
	// rate in place of Model's tier mode.
	Hold *prefill.TierHold
	// FitRate is the fleet's request rate the law was fitted at, the mean
	// over the window's cycles; PromptRate the fleet rate the priced prompt
	// was read at, 0 for FitRate (the window's mean prompt), and Hit the
	// total hit it was read at.
	FitRate, PromptRate, Hit float64
	// Measured says the miss rose with the tier's store rate (Onset reached)
	// and the elasticity was fitted from the window's cycles: the knee it
	// gives is derived. Otherwise it is a lower bound at today's knee.
	Measured bool
	// Onset is the store rate a pod at which the miss started rising
	// (OnsetOf, Use store bytes a second a pod, Cost the computed share).
	Onset Onset
}

// TierHit is the window's tier law on fitCount prefill pods: nil where no
// row stated a tier's size beside its GPU KV, or the law does not close
// (HitModel). Measured where the computed share rose with the store rate a
// pod across the window (OnsetOf) and the elasticity fitted on the cycles at
// fitCount pods; the law's A is then that elasticity, else 1, as HitModel
// reads it.
func (w *PromptWindow) TierHit(fitCount int) *TierHit {
	tiers, _, ok := w.TierSizes()
	if !ok {
		return nil
	}
	m := w.hitModel(fitCount, tiers)
	if m == nil {
		return nil
	}
	pts := w.TierPoints()
	var sum float64
	for _, p := range pts {
		sum += p.Rate
	}
	if len(pts) == 0 || !(sum > 0) {
		return nil
	}
	h, _ := w.ComputedHit()
	t := &TierHit{Model: m, FitRate: sum / float64(len(pts)), Hit: h, Onset: OnsetOf(tierUsePoints(pts))}
	if !t.Onset.Reached {
		return t
	}
	var rh []prefill.RateHit
	for _, p := range pts {
		if p.Pods == m.FitCount {
			rh = append(rh, prefill.RateHit{RateRatio: p.Rate / t.FitRate, Hit: p.Hit})
		}
	}
	if a, ok := prefill.FitHitElasticity(*m, rh); ok && a < 1 {
		mm := *m
		mm.A = a
		t.Model, t.Measured = &mm, true
	}
	return t
}

// tierUsePoints is pts as the onset and the use fit read them: Use the
// store bytes a second a pod, Rate a pod's requests a second, Cost the
// share of the prompt computed.
func tierUsePoints(pts []TierPoint) []UsePoint {
	out := make([]UsePoint, 0, len(pts))
	for _, p := range pts {
		out = append(out, UsePoint{Use: p.StoreBytes, Rate: p.PodRate, Cost: 1 - p.Hit})
	}
	return out
}

// sizedTier reports whether m prices a tier past the GPU of a known size.
func sizedTier(m *prefill.HitModel) bool {
	return m != nil && slices.ContainsFunc(m.Tiers, func(t prefill.HitTier) bool { return t.Ratio > 0 })
}

// TierKnee is the prefill knee as the CPU KV tier's hit leaves it, in the
// knee's unit (requests a second over the fleet), on count prefill pods:
// the fixed point r = knee / s(r), s(r) the computed tokens a request at r
// over those at the rate the prompt was read at (TierHit.PromptRate,
// prefill.HitModel.ComputedScaleAtRate), knee the prefill knee at that
// prompt. Every form of the knee is V_P over the
// computed tokens a request times a factor the prompt does not touch, so
// the knee at r is knee / s(r), and r s(r) rises with r where the hit falls
// with it: one root, bisected. Derived where t is Measured; a lower bound
// at knee where the tier was never seen to lose its hit with the rate; not
// seen with no sized tier, no law, or a knee or fit rate that is not a
// positive number.
func TierKnee(knee float64, count int, t *TierHit) Limit {
	if t == nil || (t.Hold == nil && !sizedTier(t.Model)) || !Finite(knee) || !(knee > 0) || !Finite(t.FitRate) || !(t.FitRate > 0) || count < 1 {
		return NotSeen(BoundKVTier)
	}
	if !t.Measured {
		return Limit{By: BoundKVTier, Value: knee, Source: LimitLowerBound}
	}
	from := t.promptFrom()
	excess := func(r float64) (float64, bool) {
		s, ok := t.computedScale(count, from, r/t.FitRate)
		return r*s - knee, ok && Finite(s) && s > 0
	}
	if e, ok := excess(knee); ok && e == 0 {
		// The hit does not move with the rate (a = 1, or a tier that
		// holds every reused block): today's knee, to the bit.
		return Limit{By: BoundKVTier, Value: knee, Source: LimitDerived}
	}
	lo, hi := 0.0, knee
	for range 60 {
		e, ok := excess(hi)
		if !ok {
			return NotSeen(BoundKVTier)
		}
		if e >= 0 {
			break
		}
		lo, hi = hi, hi*2
	}
	if e, _ := excess(hi); e < 0 {
		return NotSeen(BoundKVTier)
	}
	for range 200 {
		mid := lo + (hi-lo)/2
		if e, _ := excess(mid); e < 0 {
			lo = mid
		} else {
			hi = mid
		}
		if hi-lo <= 1e-12*hi {
			break
		}
	}
	// The lower edge: the side that prices fewer requests a pod.
	if lo <= 0 {
		lo = hi
	}
	return Limit{By: BoundKVTier, Value: lo, Source: LimitDerived}
}

// KVTierUnit is the unit of the tier's resource row: its use is the bytes a
// second a pod stores into it.
const KVTierUnit = "bytes/s"

// KVTierRow is the CPU KV tier's resource row (ResourceRow) for the prefill
// fleet p (its Replicas, and its Tier, which the caller sets from the
// window, as Prefill.Tier) at rate, the fleet's requests a second:
//
//   - Use is the store bytes a second a pod at rate / Replicas, by the use
//     fit over the window's cycles (FitUse), else the latest read; NaN with
//     no store read.
//   - Full is the tier's stated bytes a pod (TierSizes), stated; not seen
//     with no size stated. Use is a rate and Full a size, so Utilization is
//     NaN; the basis gives the horizon Full / Use, T_tier, how long a block
//     stays before it is overwritten.
//   - Onset is the store rate a pod at which the computed share started
//     rising (TierHit.Onset): measured where reached, a lower bound where
//     not.
//   - Knee is the tier's limit on the knee a replica: TierKnee over
//     Replicas where it is derived, else the rate at which the use fit
//     reaches the onset, of the onset's source (a lower bound where it was
//     not reached).
//
// The controller and the planner call it with the same window and Prefill,
// so one row reads one traffic.
func KVTierRow(w *PromptWindow, p Prefill, rate float64) ResourceRow {
	pts := w.TierPoints()
	ups := tierUsePoints(pts)
	fit := FitUse(ups)
	full := NotSeen(BoundKVTier)
	if _, bytes, ok := w.TierSizes(); ok && bytes > 0 {
		full = Limit{By: BoundKVTier, Value: bytes, Source: LimitStated}
	}
	onset := NotSeen(BoundKVTier)
	if p.Tier != nil {
		onset = p.Tier.Onset.Limit(BoundKVTier)
	}
	use := math.NaN()
	replicas := max(p.Replicas, 1)
	switch {
	case fit.OK && Finite(rate) && rate >= 0:
		use = fit.At(rate / float64(replicas))
	default:
		for i := len(pts) - 1; i >= 0; i-- {
			if Finite(pts[i].StoreBytes) {
				use = pts[i].StoreBytes
				break
			}
		}
	}
	basis := "no store rate read"
	if Finite(use) && use > 0 && full.seen() {
		basis = fmt.Sprintf("T_tier %.0f s: %.4g bytes a pod over %.4g bytes/s stored", full.Value/use, full.Value, use)
	}
	r := NewResourceRow(ComponentEngine, BoundKVTier, KVTierUnit, use, full, onset, fit, basis)
	r.Utilization = math.NaN()
	if pl, u := p.check(); u == nil {
		if k := TierKnee(pl.baseKnee(), p.Replicas, p.Tier); k.Source == LimitDerived {
			r.Knee = Limit{By: BoundKVTier, Value: k.Value / float64(replicas), Source: LimitDerived}
		}
	}
	return r
}
