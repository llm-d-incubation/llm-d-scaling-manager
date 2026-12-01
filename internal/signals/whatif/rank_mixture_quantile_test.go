package whatif

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// statsBySort is Stats as it read every quantile before selection: the
// draws sorted, their weights added in that order. It is the reference the
// selection is pinned to, bit for bit.
func statsBySort(d RankMixtureDraws, a0, sb float64, qs ...float64) (mean float64, quantiles []float64) {
	type pt struct{ y, w float64 }
	ps := make([]pt, len(d.QP))
	var tw float64
	for i := range d.QP {
		y := a0 + d.QP[i] + sb*d.L[i]
		if d.Z != nil {
			y = d.QP[i] + d.Z[i]
		}
		ps[i] = pt{y, d.W[i]}
		mean += y * d.W[i]
		tw += d.W[i]
	}
	if !(tw > 0) {
		return math.NaN(), nil
	}
	mean /= tw
	if len(qs) == 0 {
		return mean, nil
	}
	slices.SortFunc(ps, func(a, b pt) int { return cmp.Compare(a.y, b.y) })
	quantiles = make([]float64, len(qs))
	for k, q := range qs {
		target, acc := q*tw, 0.0
		quantiles[k] = ps[len(ps)-1].y
		for _, p := range ps {
			acc += p.w
			if acc >= target {
				quantiles[k] = p.y
				break
			}
		}
	}
	return mean, quantiles
}

// bitsOf is xs as bit patterns, so NaN, -0 and 0 compare as the bits they are.
func bitsOf(xs ...float64) []uint64 {
	out := make([]uint64, len(xs))
	for i, x := range xs {
		out[i] = math.Float64bits(x)
	}
	return out
}

// requireSameStats checks Stats against statsBySort, bit for bit.
func requireSameStats(t *testing.T, name string, d RankMixtureDraws, a0, sb float64, qs ...float64) {
	t.Helper()
	wm, wq := statsBySort(d, a0, sb, qs...)
	gm, gq := d.Stats(a0, sb, qs...)
	require.Equal(t, bitsOf(wm), bitsOf(gm), "%s: mean", name)
	require.Equal(t, len(wq), len(gq), "%s: quantiles", name)
	require.Equal(t, bitsOf(wq...), bitsOf(gq...), "%s: quantiles %v, sort read %v", name, gq, wq)
}

// blockDraws is n draws on ranks blocks of equal size, each block's weight
// its share over its size, as Draws lays them out.
func blockDraws(rng *rand.Rand, n, ranks int, y func(i int) float64) RankMixtureDraws {
	shares := make([]float64, ranks)
	var tot float64
	for i := range shares {
		shares[i] = 0.2 + rng.Float64()
		tot += shares[i]
	}
	per := max(n/ranks, 1)
	var d RankMixtureDraws
	for r := range ranks {
		w := shares[r] / tot / float64(per)
		for range per {
			i := len(d.QP)
			d.QP = append(d.QP, y(i))
			d.L = append(d.L, 1000+rng.Float64()*50000)
			d.W = append(d.W, w)
		}
	}
	return d
}

var pinnedQuantiles = []float64{0.5, 0.9, 0.95, 0.99}

// Selection reads the bits the sort read on random draws: every size,
// rank count and spread, the location and the per-token term both moving
// the order.
func TestStats_SelectionMatchesTheSort_Random(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for _, n := range []int{1, 2, 3, 7, 100, 1000, 16000, 65520} {
		for _, ranks := range []int{1, 2, 4, 20} {
			if ranks > n {
				continue
			}
			d := blockDraws(rng, n, ranks, func(int) float64 { return rng.ExpFloat64() * (0.1 + rng.Float64()) })
			for _, sb := range []float64{0, 1e-6, 3e-5, 8e-5} {
				for _, a0 := range []float64{0, 0.0266, -0.3, 1.7} {
					requireSameStats(t, fmt.Sprintf("n %d ranks %d a0 %g sb %g", n, ranks, a0, sb), d, a0, sb, pinnedQuantiles...)
				}
			}
		}
	}
}

// Selection reads the bits the sort read on the model's own draws, at the
// spreads a fit's bisection tries, stratified and not, and with Z drawn.
func TestStats_SelectionMatchesTheSort_Draws(t *testing.T) {
	kv := KVDeferral{P0: 0.05, P1: 0.4, M0: 0.2, M1: 1, RhoLo: 0, RhoHi: 1, Known: true}
	for _, stratified := range []bool{false, true} {
		m := RankMixture{S0: 0.05, V: 20000, Shares: []float64{0.09, 0.07, 0.06, 0.05, 0.05, 0.05, 0.05, 0.05, 0.05, 0.05,
			0.05, 0.05, 0.05, 0.04, 0.04, 0.04, 0.04, 0.04, 0.04, 0.04}, Slots: 4, KV: kv, Stratified: stratified}
		d, u := m.Draws(30, expHist(3000), expHist(60000), DefaultMixtureDraws)
		require.Nil(t, u)
		for s := 0.0; s <= MaxSpread; s += MaxSpread / 64 {
			requireSameStats(t, fmt.Sprintf("stratified %v spread %g", stratified, s), d, 0.0266, s*2e-6, pinnedQuantiles...)
		}
		d.Z = drawParts(d.L, []ZPart{{A: 0.1, B: 2e-6, Sigma: 0.4}})
		requireSameStats(t, fmt.Sprintf("stratified %v Z drawn", stratified), d, 0, 0, pinnedQuantiles...)
	}
}

// The cases selection must leave to the sort, or must get right where the
// sort's order is not unique: equal TTFTs over ranks of different weights,
// equal weights whose running sum lands on the target, 0 beside -0, NaN,
// infinities, weights of 0, below 0 and infinite, subnormal weights, and
// quantiles at and outside [0, 1].
func TestStats_SelectionMatchesTheSort_Adversarial(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	qs := []float64{0, 1e-9, 0.25, 0.5, 0.9, 0.95, 0.99, 1, -0.5, 1.5, math.NaN(), math.Inf(1)}
	type tc struct {
		name string
		d    RankMixtureDraws
	}
	var cases []tc
	add := func(name string, d RankMixtureDraws) { cases = append(cases, tc{name, d}) }

	for _, levels := range []int{1, 2, 5, 40} {
		add(fmt.Sprintf("ties on %d values over 20 ranks", levels), blockDraws(rng, 65520, 20, func(int) float64 {
			return float64(rng.IntN(levels)) * 0.25
		}))
	}
	for _, n := range []int{10, 16000, 65520} {
		d := blockDraws(rng, n, 1, func(int) float64 { return rng.Float64() })
		add(fmt.Sprintf("equal weights, n %d", n), d)
		e := blockDraws(rng, n, 1, func(int) float64 { return float64(rng.IntN(3)) })
		add(fmt.Sprintf("equal weights and ties, n %d", n), e)
	}
	// a0 + QP + sb L is never -0 at a0 0, so the signed zeros are drawn as
	// QP + Z with Z -0, which keeps QP's sign.
	negZ := func(d RankMixtureDraws) RankMixtureDraws {
		d.Z = make([]float64, len(d.QP))
		for i := range d.Z {
			d.Z[i] = math.Copysign(0, -1)
		}
		return d
	}
	add("0 beside -0", negZ(blockDraws(rng, 4000, 4, func(i int) float64 {
		switch i % 3 {
		case 0:
			return 0
		case 1:
			return math.Copysign(0, -1)
		}
		return rng.Float64() - 0.9
	})))
	// The quantile among 0 and -0 behind larger draws: selection moves the
	// draws, and the sort must order the group from the draws' own order.
	for big := 1; big <= 6; big++ {
		for zeros := 2; zeros <= 5; zeros++ {
			var d RankMixtureDraws
			for range big {
				d.QP, d.L, d.W = append(d.QP, 1), append(d.L, 0), append(d.W, 0.1)
			}
			for z := range zeros {
				d.QP, d.L, d.W = append(d.QP, math.Copysign(0, float64(z%2)-0.5)), append(d.L, 0), append(d.W, 0.3)
			}
			add(fmt.Sprintf("0 and -0 behind %d larger draws, %d zeros", big, zeros), negZ(d))
		}
	}
	add("NaN", blockDraws(rng, 4000, 4, func(i int) float64 {
		if i%97 == 0 {
			return math.NaN()
		}
		return rng.Float64()
	}))
	add("infinities", blockDraws(rng, 4000, 4, func(i int) float64 {
		switch i % 11 {
		case 0:
			return math.Inf(1)
		case 1:
			return math.Inf(-1)
		}
		return rng.Float64()
	}))
	withW := func(name string, f func(i int, w float64) float64) {
		d := blockDraws(rng, 4000, 4, func(int) float64 { return rng.Float64() })
		for i := range d.W {
			d.W[i] = f(i, d.W[i])
		}
		add(name, d)
	}
	withW("weights of 0", func(i int, w float64) float64 {
		if i%3 == 0 {
			return 0
		}
		return w
	})
	withW("a weight below 0", func(i int, w float64) float64 {
		if i == 17 {
			return -w
		}
		return w
	})
	withW("an infinite weight", func(i int, w float64) float64 {
		if i == 17 {
			return math.Inf(1)
		}
		return w
	})
	withW("a NaN weight", func(i int, w float64) float64 {
		if i == 17 {
			return math.NaN()
		}
		return w
	})
	withW("subnormal weights", func(_ int, w float64) float64 { return w * 0x1p-1060 })
	withW("huge weights", func(_ int, w float64) float64 { return w * 0x1p1000 })
	add("no draws", RankMixtureDraws{})

	for _, c := range cases {
		for _, sb := range []float64{0, 1e-5} {
			requireSameStats(t, c.name, c.d, 0.1, sb, qs...)
			for _, q := range qs {
				requireSameStats(t, fmt.Sprintf("%s, q %g alone", c.name, q), c.d, 0.1, sb, q)
			}
		}
	}
}

// The fast path is taken: on the model's draws at shares a fit reads (not
// round ones, whose running sums land on the target exactly and go to the
// sort) selection decides every quantile itself, and it refuses the group
// of 0 and -0 the sort must order. A selection that always refused would
// pass the tests above.
func TestWeightedQuantile_DecidesWhereItCan(t *testing.T) {
	m := RankMixture{S0: 0.05, V: 20000, Shares: []float64{0.3127, 0.2581, 0.2419, 0.1873}, Stratified: true}
	d, u := m.Draws(10, expHist(3000), expHist(60000), DefaultMixtureDraws)
	require.Nil(t, u)
	decided := 0
	for s := 0.0; s <= MaxSpread; s += MaxSpread / 64 {
		ps := make([]drawPoint, len(d.QP))
		var tw float64
		for i := range d.QP {
			ps[i] = drawPoint{0.0266 + d.QP[i] + s*2e-6*d.L[i], d.W[i]}
			tw += d.W[i]
		}
		for _, q := range pinnedQuantiles {
			if _, ok := weightedQuantile(ps, q*tw, selectTolerance(len(ps), tw)); ok {
				decided++
			}
		}
	}
	assert.Equal(t, 65*len(pinnedQuantiles), decided)

	signed := []drawPoint{{0, 0.25}, {math.Copysign(0, -1), 0.25}, {1, 0.5}}
	_, ok := weightedQuantile(signed, 0.25, selectTolerance(3, 1))
	assert.False(t, ok, "0 and -0 are one group the sort orders")
}

// ppf reads each bucket's logarithms once, at newCumHist: it gives the bits
// it gave taking them on every draw.
func TestCumHist_PPFMatchesTheLogsPerDraw(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	for _, b := range []map[float64]float64{expHist(3000), expHist(60000), pointHist(2000), pointHist(0.5),
		{1: 0.2, 64: 0.5, 4096: 0.9, math.Inf(1): 1}} {
		h, ok := newCumHist(b)
		require.True(t, ok)
		old := func(u float64) float64 {
			k, _ := slices.BinarySearch(h.cum, u)
			k = min(k, len(h.cum)-1)
			lo, hi := h.lo[k], h.hi[k]
			start := 0.0
			if k > 0 {
				start = h.cum[k-1]
			}
			v := min(max((u-start)/(h.cum[k]-start), 0), 1)
			if lo <= 1 {
				return lo + v*(hi-lo)
			}
			return math.Exp(math.Log(lo) + v*(math.Log(hi)-math.Log(lo)))
		}
		for range 20000 {
			u := rng.Float64()
			require.Equal(t, math.Float64bits(old(u)), math.Float64bits(h.ppf(u)), "u %v", u)
		}
		for _, u := range []float64{0, 1e-300, 0.5, 1 - 1e-16, 1} {
			require.Equal(t, math.Float64bits(old(u)), math.Float64bits(h.ppf(u)), "u %v", u)
		}
	}
}

// sameBits holds only for slices of the same length, not empty, with the
// same bits in every element: one bit off anywhere, 0 beside -0 or a shorter
// slice is not the same.
func TestSameBits(t *testing.T) {
	a := []float64{1, 0, math.NaN(), math.Inf(-1), 0x1p-1070}
	assert.True(t, sameBits(a, slices.Clone(a)))
	for i := range a {
		b := slices.Clone(a)
		b[i] = math.Float64frombits(math.Float64bits(b[i]) ^ 1)
		assert.False(t, sameBits(a, b), "bit 0 of element %d", i)
	}
	assert.False(t, sameBits(a, a[:len(a)-1]))
	assert.False(t, sameBits(a[:len(a)-1], a))
	assert.False(t, sameBits([]float64{0}, []float64{math.Copysign(0, -1)}))
	assert.False(t, sameBits(nil, nil))
	assert.False(t, sameBits([]float64{}, []float64{}))
}

// drawSteps shares a weight slice only between a step and the last step
// before it with weights, and only where their weights are the same bits:
// every step reads the weights its own Draws gives, a step whose shares move
// with the rate keeps its own, a refused step has none, and Stats leaves the
// shared slice as it was.
func TestDrawSteps_SharesOnlyEqualWeights(t *testing.T) {
	comp, prom := expHist(3000), expHist(60000)
	rows := make([]ShareRow, nearShareSteps+1)
	for i := range rows {
		rows[i] = ShareRow{Rate: float64(i + 1), Shares: []float64{0.4 + 0.02*float64(i), 0.6 - 0.02*float64(i)}}
	}
	m := RankMixture{S0: 0.05, V: 20000, Shares: []float64{0.5, 0.5}, ShareRows: rows}
	rates := []float64{1, 1.2, 1e4, 6, 6.1, 1}
	steps := make([]MixtureStep, len(rates))
	for i, r := range rates {
		steps[i] = MixtureStep{Rate: r, Computed: comp, Prompt: prom}
	}
	got := drawSteps(m, steps)
	require.Len(t, got, len(steps))
	fresh := make([][]float64, len(steps))
	for i, st := range steps {
		d, u := m.Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
		require.Equal(t, u != nil, got[i].priceError, "step %d", i)
		require.Equal(t, bitsOf(d.W...), bitsOf(got[i].d.W...), "step %d: its own weights", i)
		fresh[i] = d.W
	}
	require.True(t, got[2].priceError, "the step at 1e4 r/s must saturate")
	require.True(t, sameBits(fresh[0], fresh[1]), "rates 1 and 1.2 must give the same weights")
	require.False(t, sameBits(fresh[1], fresh[3]), "rates 1 and 6 must give other weights")
	shared := func(i, j int) bool { return &got[i].d.W[0] == &got[j].d.W[0] }
	assert.True(t, shared(0, 1), "equal weights are shared")
	assert.True(t, shared(3, 4), "equal weights are shared after a refused step")
	assert.False(t, shared(1, 3), "other weights are not shared")
	assert.False(t, shared(0, 5), "weights are shared only with the last step's")
	assert.False(t, shared(4, 5), "other weights are not shared")

	for _, p := range got {
		if !p.priceError {
			p.d.Stats(0.02, 1e-6, pinnedQuantiles...)
		}
	}
	for i := range steps {
		assert.Equal(t, bitsOf(fresh[i]...), bitsOf(got[i].d.W...), "step %d: Stats moved the shared weights", i)
	}
}
