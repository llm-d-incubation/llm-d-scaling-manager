package itl

import "math"

// The two-regime decode step (C38, docs/plans/engine/model-port-1208.md §7):
// a busy step that runs ONE sequence reads the weights with matrix-vector
// kernels, a batched step with matrix-matrix kernels at a lower HBM
// efficiency, so the intercept steps from a_1 to the batched a between one
// sequence and a few. Per busy step
//
//	tau = a (1 - eps pi1(n)) + (the per-sequence and per-token terms),
//
// a the batched intercept, pi1(n) the share of busy steps that run one
// sequence at a mean batch n (SingleStepFraction), and eps = (a - a_1)/a
// the single-sequence intercept share. The line by fill and the line by
// sequences are fitted on batched readings; eps is what a reading at one
// sequence saves of their intercept.

// The identification gates of SingleStepShare: a window identifies eps only
// where it spans both regimes.
const (
	// StepShareMinReadings is the fewest readings a window is fitted on.
	StepShareMinReadings = 13
	// StepShareMinSingle is the fewest readings whose pi1 is over one half
	// (a mean batch under about 1.6).
	StepShareMinSingle = 3
	// StepShareMinBatched is the fewest readings at a batch of
	// StepShareBatched sequences or more.
	StepShareMinBatched = 10
	// StepShareBatched is the batch a reading counts as batched from.
	StepShareBatched = 20.0
)

// SingleStepFraction is pi1(n): the share of busy steps that run one
// sequence when a replica runs n sequences on average, the batch taken
// Poisson(mu) conditioned on at least one sequence, so n = mu/(1 - e^-mu)
// and pi1 = mu e^-mu/(1 - e^-mu). It is 1 at n <= 1 (and for NaN), falls to
// 0.03 at n = 5 and to 0 for an infinite n. mu is bisected, as the C38
// reference does (dmean c38_pi1), so the two agree to the last digits.
func SingleStepFraction(n float64) float64 {
	if !(n > 1+1e-9) {
		return 1
	}
	if math.IsInf(n, 1) {
		return 0
	}
	lo, hi := 1e-9, max(2*n, 1)
	for range 60 {
		mu := 0.5 * (lo + hi)
		if mu/(1-math.Exp(-mu)) < n {
			lo = mu
		} else {
			hi = mu
		}
	}
	mu := 0.5 * (lo + hi)
	return mu * math.Exp(-mu) / (1 - math.Exp(-mu))
}

// SingleStepShare is one window's eps from its own readings: the least
// squares fit of each reading's ITL on (1, -pi1(n), n), n its sequences
// held at 1 or more, and eps the second coefficient over the first. ok is
// false where the window does not identify it: fewer than
// StepShareMinReadings readings, fewer than StepShareMinSingle with pi1 over
// one half or StepShareMinBatched at StepShareBatched sequences or more, a
// singular fit, or an intercept that is not positive.
//
// A window's own eps is not the eps it is priced on: that is pooled over
// other runs on the same hardware and model (PooledStepShare in the what-if
// package), since one window rarely spans both regimes.
func (s *SequenceReadings) SingleStepShare() (eps float64, ok bool) {
	if len(s.readings) < StepShareMinReadings {
		return 0, false
	}
	var single, batched int
	// The normal equations X'X beta = X'y over x = (1, -pi1, n).
	var xx [3][3]float64
	var xy [3]float64
	for _, r := range s.readings {
		n := max(r.Sequences, 1)
		p1 := SingleStepFraction(n)
		if p1 > 0.5 {
			single++
		}
		if n >= StepShareBatched {
			batched++
		}
		x := [3]float64{1, -p1, n}
		for i := range 3 {
			for j := range 3 {
				xx[i][j] += x[i] * x[j]
			}
			xy[i] += x[i] * r.ITLSec
		}
	}
	if single < StepShareMinSingle || batched < StepShareMinBatched {
		return 0, false
	}
	beta, ok := solve3(xx, xy)
	if !ok || !(beta[0] > 0) {
		return 0, false
	}
	eps = beta[1] / beta[0]
	if math.IsNaN(eps) || math.IsInf(eps, 0) {
		return 0, false
	}
	return eps, true
}

// solve3 solves a x = b by Gaussian elimination with partial pivoting; ok is
// false where a is singular.
func solve3(a [3][3]float64, b [3]float64) (x [3]float64, ok bool) {
	for c := range 3 {
		p := c
		for r := c + 1; r < 3; r++ {
			if math.Abs(a[r][c]) > math.Abs(a[p][c]) {
				p = r
			}
		}
		if !(math.Abs(a[p][c]) > 1e-300) {
			return x, false
		}
		a[c], a[p] = a[p], a[c]
		b[c], b[p] = b[p], b[c]
		for r := c + 1; r < 3; r++ {
			f := a[r][c] / a[c][c]
			for j := c; j < 3; j++ {
				a[r][j] -= f * a[c][j]
			}
			b[r] -= f * b[c]
		}
	}
	for r := 2; r >= 0; r-- {
		v := b[r]
		for j := r + 1; j < 3; j++ {
			v -= a[r][j] * x[j]
		}
		x[r] = v / a[r][r]
	}
	return x, true
}
