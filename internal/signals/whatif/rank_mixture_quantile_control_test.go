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

// These tests cover what real data does not reach. Run in-process over the
// 20 DEV backtests of the review (every v2 mode, 67 604 quantiles), selection
// decided every quantile itself: no real input reached the sort fallback or
// the near-target margin. The inputs below are built to reach them: weights
// per draw from wide and heavy-tailed laws, one dominant draw, targets on or
// within a few ulps of a running sum of the sort, and the model's own draws at
// round shares, whose running sums land on the target exactly.
//
// They also keep the negative controls. Each mutation of the selection below
// must fail a test here or in rank_mixture_quantile_test.go:
//
//   - a margin under half of selectTolerance: TestWeightedQuantile_ToleranceEdge;
//   - a margin 2^-20 of selectTolerance: TestWeightedQuantile_MarginIsLoadBearing;
//   - no margin at all: the same test and TestStats_SelectionMatchesTheSort_NearTies;
//   - no NaN guard in Stats: TestWeightedQuantile_NaNGuardIsLoadBearing;
//   - no negative-weight guard in Stats: TestStats_NegativeWeightsGoToTheSort;
//   - no bit check on the group read: TestWeightedQuantile_SignedZeroGroupIsAmbiguous;
//   - the sort fed selection's order, not the draws':
//     TestSortedQuantiles_DrawOrderIsLoadBearing.
//
// The controls call weightedQuantile and sortedQuantiles as Stats does, with
// the step Stats takes left out or weakened, and require a wrong figure: the
// inputs are proven able to catch the mutation, not only to pass without it.

// sortRead is the TTFT the sort reads at target from sorted, draws in TTFT
// order: the first draw at which the running sum of the weights reaches
// target, or the last draw.
func sortRead(sorted []drawPoint, target float64) float64 {
	acc := 0.0
	for _, p := range sorted {
		acc += p.w
		if acc >= target {
			return p.y
		}
	}
	return sorted[len(sorted)-1].y
}

// weightLaws are per-draw weight laws, from narrow to heavy-tailed and with
// one draw holding most of the total.
var weightLaws = []struct {
	name string
	w    func(rng *rand.Rand, i, n int) float64
}{
	{"exponential", func(rng *rand.Rand, _, _ int) float64 { return rng.ExpFloat64() }},
	{"lognormal sigma 3", func(rng *rand.Rand, _, _ int) float64 { return math.Exp(3 * rng.NormFloat64()) }},
	{"pareto alpha 0.7", func(rng *rand.Rand, _, _ int) float64 { return math.Pow(1-rng.Float64(), -1/0.7) }},
	{"one dominant draw", func(rng *rand.Rand, i, n int) float64 {
		if i == n/3 {
			return 1e6 * float64(n)
		}
		return rng.Float64()
	}},
	{"tenths", func(_ *rand.Rand, _, _ int) float64 { return 0.1 }},
	{"integers", func(rng *rand.Rand, _, _ int) float64 { return float64(1 + rng.IntN(4)) }},
	{"2^-500 to 2^500", func(rng *rand.Rand, _, _ int) float64 { return math.Ldexp(1+rng.Float64(), rng.IntN(1001)-500) }},
	{"tiny beside unit", func(rng *rand.Rand, i, _ int) float64 {
		if i%2 == 0 {
			return 0x1p-60 * rng.Float64()
		}
		return 1 + rng.Float64()
	}},
}

// variedDraws is n draws at TTFT y(i) with weights by law; L is 0, so Stats
// reads y at a0 0 and sb 0.
func variedDraws(rng *rand.Rand, n int, y func(i int) float64, w func(rng *rand.Rand, i, n int) float64) RankMixtureDraws {
	d := RankMixtureDraws{QP: make([]float64, n), L: make([]float64, n), W: make([]float64, n)}
	for i := range n {
		d.QP[i], d.W[i] = y(i), w(rng, i, n)
	}
	return d
}

// nearTieQuantiles are quantiles whose targets q tw sit on or a few ulps from
// running sums of the sort over d's draws, at k picked positions.
func nearTieQuantiles(rng *rand.Rand, d RankMixtureDraws, k int) []float64 {
	ps := make([]drawPoint, len(d.QP))
	tw := 0.0
	for i := range d.QP {
		ps[i] = drawPoint{d.QP[i], d.W[i]}
		tw += d.W[i]
	}
	slices.SortStableFunc(ps, func(a, b drawPoint) int { return cmp.Compare(a.y, b.y) })
	prefix := make([]float64, len(ps))
	acc := 0.0
	for i, p := range ps {
		acc += p.w
		prefix[i] = acc
	}
	qs := make([]float64, 0, 5*k)
	for range k {
		q := prefix[rng.IntN(len(prefix))] / tw
		qs = append(qs, q, math.Nextafter(q, 0), math.Nextafter(q, 2),
			math.Nextafter(math.Nextafter(q, 0), 0), math.Nextafter(math.Nextafter(q, 2), 2))
	}
	return qs
}

// Selection reads the bits the sort read with weights varied per draw, at the
// pinned quantiles and at quantiles on the sort's running sums, with ties and
// without.
func TestStats_SelectionMatchesTheSort_NearTies(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 8))
	for _, law := range weightLaws {
		for _, n := range []int{2, 10, 333, 4000, 65520} {
			for _, ties := range []bool{false, true} {
				y := func(int) float64 { return rng.ExpFloat64() }
				if ties {
					y = func(int) float64 { return float64(rng.IntN(7)) * 0.125 }
				}
				d := variedDraws(rng, n, y, law.w)
				name := fmt.Sprintf("%s, n %d, ties %v", law.name, n, ties)
				requireSameStats(t, name, d, 0, 0, pinnedQuantiles...)
				for _, q := range nearTieQuantiles(rng, d, 8) {
					requireSameStats(t, fmt.Sprintf("%s, q %v", name, q), d, 0, 0, q)
				}
			}
		}
	}
}

// pointsAt is d's draws as Stats reads them at a0 0 and sb 0, and their total.
func pointsAt(d RankMixtureDraws) ([]drawPoint, float64) {
	ps := make([]drawPoint, len(d.QP))
	tw := 0.0
	for i := range d.QP {
		ps[i] = drawPoint{d.QP[i], d.W[i]}
		tw += d.W[i]
	}
	return ps, tw
}

// The margin decides: at targets on the sort's running sums, selection with
// selectTolerance refuses (the margin branch) and is never wrong where it
// decides, while the same selection with a margin 2^-20 as wide, or none,
// decides some of them wrongly. A thinner margin is the likelier regression,
// and this is the test that catches it. The pinned quantiles, away from the
// running sums, show selection still decides there.
func TestWeightedQuantile_MarginIsLoadBearing(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 10))
	var refused, decided int
	wrong := map[string]int{}
	for _, law := range weightLaws {
		for _, n := range []int{1000, 65520} {
			d := variedDraws(rng, n, func(int) float64 { return rng.Float64() }, law.w)
			ps, tw := pointsAt(d)
			sorted := slices.Clone(ps)
			slices.SortFunc(sorted, func(a, b drawPoint) int { return cmp.Compare(a.y, b.y) })
			tol := selectTolerance(n, tw)
			for _, q := range append(nearTieQuantiles(rng, d, 20), pinnedQuantiles...) {
				target := q * tw
				want := sortRead(sorted, target)
				got, ok := weightedQuantile(slices.Clone(ps), target, tol)
				if !ok {
					refused++
				} else {
					decided++
					require.Equal(t, math.Float64bits(want), math.Float64bits(got), "%s n %d q %v", law.name, n, q)
				}
				for name, thin := range map[string]float64{"2^-20 margin": tol * 0x1p-20, "no margin": math.SmallestNonzeroFloat64} {
					if got, ok := weightedQuantile(slices.Clone(ps), target, thin); ok && math.Float64bits(got) != math.Float64bits(want) {
						wrong[name]++
					}
				}
			}
		}
	}
	t.Logf("selectTolerance: %d decided, %d refused; thinner margins wrong: %v", decided, refused, wrong)
	assert.Positive(t, refused, "no target reached the margin branch")
	assert.Positive(t, decided, "selection decided nothing")
	assert.Positive(t, wrong["2^-20 margin"], "a margin 2^-20 as wide was never wrong: the inputs cannot catch it")
	assert.Positive(t, wrong["no margin"], "no margin was never wrong: the inputs cannot catch it")
}

// The model's own draws at round shares put running sums on the target
// exactly: selection refuses there, and Stats falls back to the sort and
// reads its bits.
func TestStats_RoundSharesReachTheFallback(t *testing.T) {
	m := RankMixture{S0: 0.05, V: 20000, Shares: []float64{0.25, 0.25, 0.25, 0.25}, Stratified: true}
	d, u := m.Draws(10, expHist(3000), expHist(60000), DefaultMixtureDraws)
	require.Nil(t, u)
	qs := []float64{0.25, 0.5, 0.75, 0.9}
	refused := 0
	for s := 0.0; s <= MaxSpread; s += MaxSpread / 16 {
		ps := make([]drawPoint, len(d.QP))
		tw := 0.0
		for i := range d.QP {
			ps[i] = drawPoint{0.0266 + d.QP[i] + s*2e-6*d.L[i], d.W[i]}
			tw += d.W[i]
		}
		for _, q := range qs {
			if _, ok := weightedQuantile(slices.Clone(ps), q*tw, selectTolerance(len(ps), tw)); !ok {
				refused++
			}
		}
		requireSameStats(t, fmt.Sprintf("spread %g", s), d, 0.0266, s*2e-6, qs...)
	}
	assert.Positive(t, refused, "round shares never reached the fallback")
}

// The NaN guard in Stats decides: given draws with NaN TTFTs, selection alone
// reads a figure the sort does not.
func TestWeightedQuantile_NaNGuardIsLoadBearing(t *testing.T) {
	rng := rand.New(rand.NewPCG(11, 12))
	wrong := 0
	for trial := range 200 {
		n := 5 + trial
		ps := make([]drawPoint, n)
		tw := 0.0
		for i := range ps {
			y := rng.Float64()
			if rng.IntN(4) == 0 {
				y = math.NaN()
			}
			ps[i] = drawPoint{y, rng.ExpFloat64()}
			tw += ps[i].w
		}
		for _, q := range pinnedQuantiles {
			want := make([]float64, 1)
			sortedQuantiles(slices.Clone(ps), tw, []float64{q}, want)
			if got, ok := weightedQuantile(slices.Clone(ps), q*tw, selectTolerance(n, tw)); ok && math.Float64bits(got) != math.Float64bits(want[0]) {
				wrong++
			}
		}
	}
	assert.Positive(t, wrong, "selection never misread NaN draws: the NaN guard is untested")
}

// The bit check on the group read decides: a group of 0 and -0 at the
// quantile reads 0 in some draw orders and -0 in others, so any one member
// returned without the check is the wrong sign somewhere.
func TestWeightedQuantile_SignedZeroGroupIsAmbiguous(t *testing.T) {
	signs := map[uint64]int{}
	for big := 1; big <= 6; big++ {
		for zeros := 2; zeros <= 5; zeros++ {
			for first := range 2 {
				ps := make([]drawPoint, 0, big+zeros)
				for range big {
					ps = append(ps, drawPoint{1, 0.1})
				}
				for z := range zeros {
					ps = append(ps, drawPoint{math.Copysign(0, float64((z+first)%2)-0.5), 0.3})
				}
				tw := 0.1*float64(big) + 0.3*float64(zeros)
				_, ok := weightedQuantile(slices.Clone(ps), 0.1*tw, selectTolerance(len(ps), tw))
				require.False(t, ok, "big %d zeros %d first %d: a group of 0 and -0 must go to the sort", big, zeros, first)
				want := make([]float64, 1)
				sortedQuantiles(slices.Clone(ps), tw, []float64{0.1}, want)
				signs[math.Float64bits(want[0])]++
			}
		}
	}
	assert.Len(t, signs, 2, "the sort read one sign only: the bit check is untested")
}

// Rebuilding the draws in their order before the sort decides: fed the order
// selection left, the sort reads the other sign of zero for some inputs.
func TestSortedQuantiles_DrawOrderIsLoadBearing(t *testing.T) {
	differ := 0
	for big := 1; big <= 6; big++ {
		for zeros := 2; zeros <= 5; zeros++ {
			ps := make([]drawPoint, 0, big+zeros)
			for range big {
				ps = append(ps, drawPoint{1, 0.1})
			}
			for z := range zeros {
				ps = append(ps, drawPoint{math.Copysign(0, float64(z%2)-0.5), 0.3})
			}
			tw := 0.1*float64(big) + 0.3*float64(zeros)
			moved := slices.Clone(ps)
			for _, q := range pinnedQuantiles {
				weightedQuantile(moved, q*tw, selectTolerance(len(ps), tw))
			}
			want, got := make([]float64, len(pinnedQuantiles)), make([]float64, len(pinnedQuantiles))
			sortedQuantiles(slices.Clone(ps), tw, pinnedQuantiles, want)
			sortedQuantiles(moved, tw, pinnedQuantiles, got)
			if !slices.Equal(bitsOf(want...), bitsOf(got...)) {
				differ++
			}
		}
	}
	assert.Positive(t, differ, "the sort read the same bits from selection's order: the rebuild is untested")
}

// Stats leaves draws with a weight below 0 to the sort: their running sums go
// down as well as up, and selection's partitions assume they do not. On these
// inputs selection alone reads figures the sort does not, so Stats keeps the
// sort's bits only through its guard.
func TestStats_NegativeWeightsGoToTheSort(t *testing.T) {
	rng := rand.New(rand.NewPCG(13, 14))
	wrong, priced := 0, 0
	for trial := range 400 {
		n := 3 + trial%40
		d := variedDraws(rng, n, func(int) float64 { return rng.Float64() },
			func(rng *rand.Rand, _, _ int) float64 { return rng.NormFloat64() + 0.3 })
		ps, tw := pointsAt(d)
		if !(tw > 0) {
			continue
		}
		priced++
		requireSameStats(t, fmt.Sprintf("trial %d", trial), d, 0, 0, pinnedQuantiles...)
		for _, q := range pinnedQuantiles {
			want := make([]float64, 1)
			sortedQuantiles(slices.Clone(ps), tw, []float64{q}, want)
			if got, ok := weightedQuantile(slices.Clone(ps), q*tw, selectTolerance(n, tw)); ok && math.Float64bits(got) != math.Float64bits(want[0]) {
				wrong++
			}
		}
	}
	require.Positive(t, priced, "no trial had a positive total")
	assert.Positive(t, wrong, "selection never misread negative weights: the guard is untested")
}

// The margin is pinned from below. The draws are built for the widest gap
// between the two sums: a draw of weight 1 at TTFT 1, k draws of weight 1.5u
// at 2, one of weight 1 at 3, and the pivot's draws at 4. The sort adds each
// 1.5u to a sum near 1 and rounds it up to 2u; selection, whose first
// partition is at 4, adds them after both draws of weight 1 and rounds each
// to nothing. At a target on the sort's sum through 3, a margin under half of
// selectTolerance reads 4, where the sort reads 3; selectTolerance refuses.
// Half is the widest gap such inputs give (selectTolerance's comment), so
// this catches any margin cut below half of the bound, not one cut less.
func TestWeightedQuantile_ToleranceEdge(t *testing.T) {
	const u = 0x1p-53
	for _, k := range []int{65514, 1 << 20} {
		n := k + 5
		pivots := map[int]bool{}
		seed := selectSeed
		for range 3 {
			var i int
			i, seed = pivotIndex(seed, n)
			pivots[i] = true
		}
		ps := make([]drawPoint, 0, n)
		ones := []float64{1, 3}
		for i := range n {
			switch {
			case pivots[i]:
				ps = append(ps, drawPoint{4, 4 * float64(k) * u})
			case len(ones) > 0:
				ps = append(ps, drawPoint{ones[0], 1})
				ones = ones[1:]
			default:
				ps = append(ps, drawPoint{2, 1.5 * u})
			}
		}
		tw := 0.0
		for _, p := range ps {
			tw += p.w
		}
		sorted := slices.Clone(ps)
		slices.SortFunc(sorted, func(a, b drawPoint) int { return cmp.Compare(a.y, b.y) })
		// The target is the sort's sum through 3, about 2 + 2 k u; selection's
		// is 2.
		target := 0.0
		for _, p := range sorted {
			if p.y <= 3 {
				target += p.w
			}
		}
		require.Equal(t, 3.0, sortRead(sorted, target), "k %d: the sort must read the draw at 3", k)
		require.Greater(t, target, 2+float64(k)*u, "k %d: the sort's sum must round up", k)

		tol := selectTolerance(n, tw)
		if got, ok := weightedQuantile(slices.Clone(ps), target, tol); ok {
			require.Equal(t, 3.0, got, "k %d: selectTolerance read the wrong draw", k)
		}
		got, ok := weightedQuantile(slices.Clone(ps), target, 0.4999*tol)
		require.True(t, ok, "k %d: a margin 0.4999 of selectTolerance refused: the inputs no longer reach the edge", k)
		require.Equal(t, 4.0, got, "k %d: a margin 0.4999 of selectTolerance read the sort's draw: the inputs no longer reach the edge", k)
	}
}
