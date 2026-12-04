package prefill

import (
	"math"
	"slices"
)

// The CPU KV tier's hit from the tier's own holding time (issue
// llm-d-incubation/llm-d-scaling-manager#654). The reuse-gap law
// (HitModel) reads its horizon from the GPU's residency histograms, and a
// GPU pool too small to hold a block across one reuse gap records no reuse
// at all: exactly where a tier serves all of it, that law does not close.
// This law reads the tier's horizon from the tier:
//
//	T_tier = tier bytes a pod / store bytes a second a pod
//
// the time a block written into the tier stays there before the tier has
// been written over once (vllm:kv_offload_config_info over the
// vllm:kv_offload_store_bytes_total rate). The tier serves a reuse whose
// gap is under T_tier, so its hit, out of the tokens the GPU did not hold,
// is
//
//	tier hit = reusable * G(T_tier)
//
// with G the share of the reuse gaps at or under a horizon, read from a
// histogram of the gaps of the prefixes the tier would serve (TierHold.Gap,
// its source in GapSource), and reusable the share of those tokens ever
// reused, read where the tier held nearly every gap (FitTierHold). The
// store rate at another load is a line in a pod's request rate, the tier
// row's use fit (whatif.FitUse), so T_tier falls with the load and the hit
// with it. The GPU's own hit stays the GPU residency law's where that
// closes (TierHold.GPU), else the share read at the fit.

// HoldReusableMinCDF is the least share of the reuse gaps a cycle's T_tier
// must hold for the cycle to read the reusable share: there the tier held
// nearly every gap, so its hit is the share ever reused. Stated, not
// measured: nine in ten.
const HoldReusableMinCDF = 0.9

// MinHoldReusableCycles is the fewest cycles the reusable share is read
// from. Stated, not measured: three, so one cycle's noise is not the share.
const MinHoldReusableCycles = 3

// HoldPoint is one cycle's tier reading: its holding time, T_tier, seconds,
// and the tier's hit out of the tokens the GPU did not hold.
type HoldPoint struct {
	HoldSeconds, TierHit float64
}

// TierHoldInputs is what FitTierHold fits from.
type TierHoldInputs struct {
	// Gap is the reuse-gap histogram of the prefixes the tier would serve,
	// cumulative, edges ascending, and GapSource where it was read.
	Gap       []ReuseBucket
	GapSource string
	// TierBytes is the tier's stated bytes a pod.
	TierBytes float64
	// StoreBase and StorePerRate are the store bytes a second a pod against
	// a pod's request rate: Base + PerRate * rate.
	StoreBase, StorePerRate float64
	// Points are the window's cycles, for the reusable share.
	Points []HoldPoint
	// GPUHit is the GPU's share of the whole prompt at the fit, GPU the GPU
	// residency law where it closed (nil holds GPUHit at every load), on
	// FitCount pods at FitRate, the fleet's requests a second.
	GPUHit   float64
	GPU      *HitModel
	FitCount int
	FitRate  float64
}

// TierHold is the tier hit law from the tier's holding time (FitTierHold).
type TierHold struct {
	Gap       []ReuseBucket `json:"gap"`
	GapSource string        `json:"gapSource"`
	// Reusable is the share of the tokens the GPU did not hold that are ever
	// reused, the median over ReusableCycles cycles whose T_tier held at
	// least HoldReusableMinCDF of the gaps.
	Reusable       float64   `json:"reusable"`
	ReusableCycles int       `json:"reusableCycles"`
	TierBytes      float64   `json:"tierBytes"`
	StoreBase      float64   `json:"storeBase"`
	StorePerRate   float64   `json:"storePerRate"`
	GPUHit         float64   `json:"gpuHit"`
	GPU            *HitModel `json:"gpu,omitempty"`
	FitCount       int       `json:"fitCount"`
	FitRate        float64   `json:"fitRate"`
	gap            reuseHist
}

// FitTierHold fits the law, false where the inputs do not close it: a gap
// histogram newReuseHist refuses, no tier bytes, a store line that does not
// rise with the rate, a GPU share not in [0, 1), a fit count or rate that is
// not positive, or fewer than MinHoldReusableCycles cycles whose T_tier held
// HoldReusableMinCDF of the gaps.
func FitTierHold(in TierHoldInputs) (TierHold, bool) {
	gap, ok := newReuseHist(in.Gap)
	if !ok || !finitePositive(in.TierBytes) || !finitePositive(in.StorePerRate) || math.IsInf(in.StoreBase, 0) ||
		math.IsNaN(in.StoreBase) || !(in.GPUHit >= 0 && in.GPUHit < 1) || in.FitCount < 1 || !finitePositive(in.FitRate) {
		return TierHold{}, false
	}
	var shares []float64
	for _, p := range in.Points {
		if !(p.HoldSeconds > 0) || math.IsNaN(p.TierHit) || p.TierHit < 0 || p.TierHit > 1 {
			continue
		}
		g := gap.cdf(p.HoldSeconds)
		if g >= HoldReusableMinCDF {
			shares = append(shares, min(p.TierHit/g, 1))
		}
	}
	if len(shares) < MinHoldReusableCycles {
		return TierHold{}, false
	}
	slices.Sort(shares)
	reusable := shares[len(shares)/2]
	if len(shares)%2 == 0 {
		reusable = (shares[len(shares)/2-1] + shares[len(shares)/2]) / 2
	}
	return TierHold{Gap: slices.Clone(in.Gap), GapSource: in.GapSource, Reusable: reusable, ReusableCycles: len(shares),
		TierBytes: in.TierBytes, StoreBase: in.StoreBase, StorePerRate: in.StorePerRate, GPUHit: in.GPUHit, GPU: in.GPU,
		FitCount: in.FitCount, FitRate: in.FitRate, gap: gap}, true
}

// GapCDF is G(g), the share of the reuse gaps at or under g seconds.
func (h TierHold) GapCDF(g float64) float64 {
	if len(h.gap.edges) == 0 {
		hist, ok := newReuseHist(h.Gap)
		if !ok {
			return 0
		}
		h.gap = hist
	}
	return h.gap.cdf(g)
}

// HoldSeconds is T_tier at podRate, a pod's requests a second: the tier's
// bytes over the store line there, +Inf where the line stores nothing.
func (h TierHold) HoldSeconds(podRate float64) float64 {
	s := h.StoreBase + h.StorePerRate*podRate
	if !(s > 0) {
		return math.Inf(1)
	}
	return h.TierBytes / s
}

// TierHitAt is the tier's hit out of the tokens the GPU did not hold at
// podRate: reusable * G(T_tier).
func (h TierHold) TierHitAt(podRate float64) float64 {
	return h.Reusable * h.GapCDF(h.HoldSeconds(podRate))
}

// HitAt is the GPU's share of the whole prompt, the tier's hit and the
// total on count prefill pods at the fleet rate rate: gpu + (1 - gpu) * tier.
// The GPU share is the GPU residency law's where it closed, else the fit's.
// false with a count under 1 or a rate that is not a positive finite number.
func (h TierHold) HitAt(count int, rate float64) (gpu, tier, total float64, ok bool) {
	if count < 1 || !finitePositive(rate) || !finitePositive(h.FitRate) {
		return 0, 0, 0, false
	}
	gpu = h.GPUHit
	if h.GPU != nil {
		if g, _, okG := h.GPU.HitAt(count, rate/h.FitRate); okG {
			gpu = g
		}
	}
	tier = h.TierHitAt(rate / float64(count))
	return gpu, tier, gpu + (1-gpu)*tier, true
}

// ComputedScaleAtRate is the computed tokens a request at the fleet rate to
// on count pods over those at the fleet rate from, h the hit the caller's
// prompt was read at, at from: as HitModel.ComputedScaleAtRate, the law's
// total moving h (hitMove.move). 1 where the law holds the hit, and where h
// is not in [0, 1); false where the law does not price both rates.
func (h TierHold) ComputedScaleAtRate(count int, from, to, hit float64) (float64, bool) {
	_, _, t0, ok0 := h.HitAt(count, from)
	_, _, t1, ok1 := h.HitAt(count, to)
	if !ok0 || !ok1 {
		return 0, false
	}
	if !(hit >= 0 && hit < 1) || !(t0 > 0) || !(t0 < 1) || t1 == t0 {
		return 1, true
	}
	hp := min(max(hitMove{t0: t0, t1: t1}.move(hit), 0), math.Nextafter(1, 0))
	return (1 - hp) / (1 - hit), true
}

// cdf is the share of the observations at or under x, interpolated in its
// bucket as quantile is; the mass past the last finite edge is above every
// finite x.
func (h reuseHist) cdf(x float64) float64 {
	if !(x > 0) || len(h.counts) == 0 || !(h.total() > 0) {
		return 0
	}
	if math.IsInf(x, 1) {
		return 1
	}
	below := 0.0
	for i, c := range h.counts {
		lo := 0.0
		if i > 0 {
			lo = h.edges[i-1]
		}
		hi := h.edges[i]
		if math.IsInf(hi, 1) {
			return below / h.total()
		}
		if x < hi {
			return (below + (c-below)*(x-lo)/(hi-lo)) / h.total()
		}
		below = c
	}
	return below / h.total()
}
