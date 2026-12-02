package whatif

import (
	"cmp"
	"math"
	"slices"
	"sync"
)

// This file reads a weighted quantile of a rank mixture's draws
// (RankMixtureDraws.Stats). The figure is defined by a sort: order the draws
// by TTFT, add their weights in that order, and read the first draw at which
// the running sum reaches q times the total (sortedQuantiles). A fit reads
// one quantile of tens of thousands of draws on every step at every spread it
// tries, so it finds that draw by selection instead (weightedQuantile), in
// linear time, and keeps the sort for the cases selection cannot prove.
//
// Selection adds the weights in another order than the sort, so its sums
// differ from the sort's in their last bits. Selection decides only where its
// sum clears the target by selectTolerance, a bound on that difference;
// nearer than that, the sort decides. Equal TTFTs are one group: the sort may
// order them either way, but every order reads the same value where they are
// one bit pattern, and the sort decides where they are not (0 and -0). A NaN
// TTFT, or a weight below 0, leaves it to the sort as well. An infinite
// weight needs no guard of its own: the total, and so the margin, is then
// infinite or NaN, and selection refuses.

// drawPoint is one draw's TTFT and weight.
type drawPoint struct{ y, w float64 }

// drawPointPool holds Stats' work buffers, so the calls of a fit reuse them.
var drawPointPool = sync.Pool{New: func() any { return new([]drawPoint) }}

// maxSelectRounds bounds weightedQuantile's partitions; past it the sort
// decides.
const maxSelectRounds = 200

// selectTolerance is how far a sum selection decides on must be from the
// target: 2 (n+1) u tw, u = 2^-53 the unit round-off.
//
// The bound, for n non-negative weights in the normal range and n under
// 2^26. Selection's sum below a pivot (base plus wl, round after round) adds
// the weights of the draws below it in some tree; the sort's running sum
// adds the same weights in TTFT order. A sum of m non-negative terms, in any
// tree of m-1 adds, is within g S of the exact sum S, g = (m-1)u/(1-(m-1)u),
// and S is at most the exact total T, so the two differ by at most 2 g T.
// tw, Stats' own sum of all n weights, is at least T(1-g), so 2 g T is at
// most 2(n-1)u tw/(1-2(n-1)u). Rounding target+tol and target-tol moves the
// comparison by at most u tw (1+2u), the target being at most about tw
// wherever selection can decide, and rounding tol itself by u tol. So the
// margin needs tol (1-u) >= 2(n-1)u tw (1+2(n-1)u) + u tw (1+2u); 2(n+1)u tw
// clears it by 3u tw less terms in (n u)^2 u tw, which holds for n under
// 2^26. The target q tw is the same number on both sides.
//
// No input reaches the bound itself: per draw, the two sums can round in
// opposite directions only in adjacent binades, so the worst difference
// built is about half of it (TestWeightedQuantile_ToleranceEdge).
func selectTolerance(n int, tw float64) float64 {
	return float64(n+1) * 0x1p-52 * tw
}

// weightedQuantile is the TTFT sortedQuantiles reads at target, found by
// three-way partitioning (ps is reordered); ok is false where the sums it
// decides on come within tol of target, or the draw found shares its TTFT
// with draws of other bits, and the sort must decide.
func weightedQuantile(ps []drawPoint, target, tol float64) (float64, bool) {
	if !(tol > 0) || math.IsInf(tol, 1) {
		return 0, false
	}
	lo, hi := 0, len(ps)
	// base is the sum of the weights of ps[:lo], every draw below ps[lo:hi].
	base := 0.0
	seed := selectSeed
	for range maxSelectRounds {
		if lo >= hi {
			return 0, false
		}
		var v float64
		v, seed = selectPivot(ps[lo:hi], seed)
		// ps[lo:lt] is below v, ps[lt:gt] at it, ps[gt:hi] above it.
		lt, i, gt := lo, lo, hi
		var wl, we float64
		for i < gt {
			switch y := ps[i].y; {
			case y < v:
				wl += ps[i].w
				ps[lt], ps[i] = ps[i], ps[lt]
				lt++
				i++
			case y > v:
				gt--
				ps[gt], ps[i] = ps[i], ps[gt]
			default:
				we += ps[i].w
				i++
			}
		}
		below := base + wl
		through := below + we
		switch {
		case below >= target+tol:
			// The sort's sum reaches the target below v.
			hi = lt
		case below < target-tol && through >= target+tol:
			// It reaches it among the draws at v.
			bits := math.Float64bits(ps[lt].y)
			for _, p := range ps[lt+1 : gt] {
				if math.Float64bits(p.y) != bits {
					return 0, false
				}
			}
			return ps[lt].y, true
		case through < target-tol:
			// It reaches it above v, if at all.
			base, lo = through, gt
		default:
			return 0, false
		}
	}
	return 0, false
}

// selectSeed is the state of the sequence that picks the pivots.
const selectSeed uint64 = 0x9e3779b97f4a7c15

// pivotIndex is the next position, of n, the pivot sequence picks, and its
// next state.
func pivotIndex(seed uint64, n int) (int, uint64) {
	seed = seed*6364136223846793005 + 1442695040888963407
	return int((seed >> 33) % uint64(n)), seed
}

// selectPivot is the median of three of ps's TTFTs, at positions a fixed
// sequence picks, and the sequence's next state.
func selectPivot(ps []drawPoint, seed uint64) (float64, uint64) {
	var y [3]float64
	for k := range y {
		var i int
		i, seed = pivotIndex(seed, len(ps))
		y[k] = ps[i].y
	}
	a, b, c := y[0], y[1], y[2]
	if a > b {
		a, b = b, a
	}
	if b > c {
		b = c
	}
	if a > b {
		b = a
	}
	return b, seed
}

// sortedQuantiles is each quantile of qs of ps, whose weights sum to tw, by
// the sort that defines it, into out (ps is sorted).
func sortedQuantiles(ps []drawPoint, tw float64, qs []float64, out []float64) {
	slices.SortFunc(ps, func(a, b drawPoint) int { return cmp.Compare(a.y, b.y) })
	for k, q := range qs {
		target, acc := q*tw, 0.0
		out[k] = ps[len(ps)-1].y
		for _, p := range ps {
			acc += p.w
			if acc >= target {
				out[k] = p.y
				break
			}
		}
	}
}
