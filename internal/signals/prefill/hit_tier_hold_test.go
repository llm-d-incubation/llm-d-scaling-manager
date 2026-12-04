package prefill

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sessionGaps is a cumulative reuse-gap histogram with every gap between 40
// and 60 s, evenly: a session's next turn 40 s after its last answer.
func sessionGaps() []ReuseBucket {
	return []ReuseBucket{{UpperEdge: 20, Count: 0}, {UpperEdge: 40, Count: 0}, {UpperEdge: 60, Count: 100},
		{UpperEdge: 120, Count: 100}, {UpperEdge: math.Inf(1), Count: 100}}
}

// holdInputs is a 6e9-byte tier whose store line is 5e8 bytes a second per
// request a second, so T_tier is 12 / rate s, and cycles at the rates given
// whose tier hit is 0.7 G(T_tier): the law's own shape, so the fit must give
// it back.
func holdInputs(rates ...float64) TierHoldInputs {
	in := TierHoldInputs{Gap: sessionGaps(), GapSource: "test", TierBytes: 6e9, StorePerRate: 5e8, GPUHit: 0.01,
		FitCount: 1, FitRate: 1}
	h, _ := newReuseHist(in.Gap)
	for _, r := range rates {
		hold := in.TierBytes / (in.StorePerRate * r)
		in.Points = append(in.Points, HoldPoint{HoldSeconds: hold, TierHit: 0.7 * h.cdf(hold)})
	}
	return in
}

// The collapse: the tier holds every gap while T_tier is past 60 s (rates
// under 0.2 r/s), loses them as T_tier falls through 60-40 s, and serves
// none once T_tier is under the 40 s gap (0.3 r/s and up). The reusable
// share is read where the tier held the gaps.
func TestTierHold_HitFallsWhenTheHoldDropsUnderTheGap(t *testing.T) {
	h, ok := FitTierHold(holdInputs(0.05, 0.1, 0.15, 0.2, 0.25, 0.3, 0.4, 0.6, 1, 2))
	require.True(t, ok)
	assert.InDelta(t, 0.7, h.Reusable, 1e-12)
	assert.Equal(t, 4, h.ReusableCycles, "0.05-0.2 r/s: T_tier 240-60 s holds every gap")
	assert.InDelta(t, 120, h.HoldSeconds(0.1), 1e-9)
	assert.InDelta(t, 0.7, h.TierHitAt(0.1), 1e-12)
	assert.InDelta(t, 0.7*0.5, h.TierHitAt(12.0/50), 1e-12, "T_tier 50 s: half the gaps")
	assert.Equal(t, 0.0, h.TierHitAt(0.4), "T_tier 30 s, under every gap")

	gpu, tier, total, ok := h.HitAt(1, 0.1)
	require.True(t, ok)
	assert.Equal(t, 0.01, gpu, "no GPU law: the fit's share held")
	assert.InDelta(t, 0.01+0.99*0.7, total, 1e-12)
	assert.InDelta(t, 0.7, tier, 1e-12)
	_, _, total2, _ := h.HitAt(2, 0.2)
	assert.InDelta(t, total, total2, 1e-12, "two pods at twice the rate: one pod's rate")

	s, ok := h.ComputedScaleAtRate(1, 0.1, 1, total)
	require.True(t, ok)
	assert.InDelta(t, (1-0.01)/(1-total), s, 1e-9, "the collapse multiplies the computed tokens a request")
}

// The control: a tier sixteen times larger holds every gap at every rate
// staircased, so its hit is the reusable share throughout and the computed
// tokens do not move.
func TestTierHold_LargeTierHoldsItsHit(t *testing.T) {
	in := holdInputs(0.1, 0.5, 1, 2, 3)
	in.TierBytes *= 16
	h, _ := newReuseHist(in.Gap)
	for i := range in.Points {
		in.Points[i].HoldSeconds *= 16
		in.Points[i].TierHit = 0.7 * h.cdf(in.Points[i].HoldSeconds)
	}
	law, ok := FitTierHold(in)
	require.True(t, ok)
	for _, r := range []float64{0.1, 1, 3} {
		assert.InDelta(t, 0.7, law.TierHitAt(r), 1e-12, "rate %v", r)
	}
	s, ok := law.ComputedScaleAtRate(1, 0.1, 3, 0.5)
	require.True(t, ok)
	assert.Equal(t, 1.0, s)
}

// Negative controls: each missing input closes no law.
func TestFitTierHold_RefusesWhatItCannotRead(t *testing.T) {
	_, ok := FitTierHold(holdInputs(0.05, 0.1, 0.15, 0.2))
	require.True(t, ok, "the base case closes")
	for name, mut := range map[string]func(*TierHoldInputs){
		"no gap histogram":        func(in *TierHoldInputs) { in.Gap = nil },
		"an empty gap histogram":  func(in *TierHoldInputs) { in.Gap = []ReuseBucket{{UpperEdge: 10, Count: 0}} },
		"no tier bytes":           func(in *TierHoldInputs) { in.TierBytes = 0 },
		"a store line that falls": func(in *TierHoldInputs) { in.StorePerRate = -1 },
		"a NaN store base":        func(in *TierHoldInputs) { in.StoreBase = math.NaN() },
		"a GPU share of 1":        func(in *TierHoldInputs) { in.GPUHit = 1 },
		"no fit rate":             func(in *TierHoldInputs) { in.FitRate = 0 },
		"no fit count":            func(in *TierHoldInputs) { in.FitCount = 0 },
		"no cycle held the gaps": func(in *TierHoldInputs) {
			for i := range in.Points {
				in.Points[i].HoldSeconds = 45
			}
		},
		"two cycles held the gaps": func(in *TierHoldInputs) { in.Points = in.Points[:2] },
	} {
		in := holdInputs(0.05, 0.1, 0.15, 0.2)
		mut(&in)
		_, ok := FitTierHold(in)
		assert.False(t, ok, name)
	}
}

// The GPU's share is the GPU residency law's where it closed: a law that
// prices the GPU hit lower at more load moves the total with it.
func TestTierHold_GPUShareFromTheResidencyLaw(t *testing.T) {
	in := holdInputs(0.05, 0.1, 0.15, 0.2)
	gpuLaw, ok := FitHitModel(HitModelInputs{TotalHit: 0.5, GPUHit: 0.3, FitCount: 1, A: 0,
		Reuse: &ReuseHistograms{Gap: []ReuseBucket{{UpperEdge: 5, Count: 10}, {UpperEdge: 10, Count: 20}},
			Idle: []ReuseBucket{{UpperEdge: 20, Count: 0}, {UpperEdge: 40, Count: 10}}}})
	require.True(t, ok)
	in.GPU, in.GPUHit = &gpuLaw, 0.3
	h, ok := FitTierHold(in)
	require.True(t, ok)
	g1, _, _, _ := h.HitAt(1, 1)
	g2, _, _, _ := h.HitAt(1, 4)
	assert.InDelta(t, 0.3, g1, 1e-9, "the fit's GPU hit at the fit's rate")
	assert.Less(t, g2, g1, "a = 0: more load, a shorter GPU horizon")
}

// cdf is quantile's inverse inside the histogram, 0 under its first edge
// and the finite mass's share past its last.
func TestReuseHistCDF_InvertsTheQuantile(t *testing.T) {
	h, ok := newReuseHist([]ReuseBucket{{UpperEdge: 10, Count: 10}, {UpperEdge: 30, Count: 50}, {UpperEdge: 60, Count: 80},
		{UpperEdge: math.Inf(1), Count: 100}})
	require.True(t, ok)
	for _, q := range []float64{0.05, 0.1, 0.3, 0.5, 0.7, 0.79} {
		assert.InDelta(t, q, h.cdf(h.quantile(q)), 1e-12, "q %v", q)
	}
	assert.Equal(t, 0.0, h.cdf(0))
	assert.InDelta(t, 0.05, h.cdf(5), 1e-12)
	assert.InDelta(t, 0.8, h.cdf(1e6), 1e-12, "the +Inf bucket's gaps are past every horizon")
	assert.Equal(t, 1.0, h.cdf(math.Inf(1)))
}

// The reusable share is the median of the cycles that held the gaps, not
// their least or their mean: one low cycle (a warm-up) does not set it.
func TestFitTierHold_ReusableIsTheMedian(t *testing.T) {
	in := holdInputs(0.05, 0.06, 0.07, 0.08, 0.1)
	for i, h := range []float64{0.2, 0.6, 0.7, 0.75, 0.8} {
		in.Points[i].TierHit = h
	}
	law, ok := FitTierHold(in)
	require.True(t, ok)
	assert.Equal(t, 0.7, law.Reusable)
	in.Points = in.Points[1:]
	law, ok = FitTierHold(in)
	require.True(t, ok)
	assert.InDelta(t, 0.725, law.Reusable, 1e-12, "an even count: the middle two's mean")
}
