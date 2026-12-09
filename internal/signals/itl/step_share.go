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

// StepMoments is what a line's least squares fit read, kept so the line can
// be fitted again once eps is known: the sums, over the points the line was
// drawn through, of w, w p, w p^2, w x, w x p, w x^2, w y, w y p and w x y,
// with w a point's weight, p its pi1 (SingleStepFraction at its sequences,
// the mean over a group's readings for a group mean), x its axis (fill or
// sequences) and y its ITL.
//
// The line is fitted without eps, since eps is pooled over other runs and
// known only where it is priced; priced as B (1 - eps pi1(n)) + A x, its
// intercept is then the blend of the batched and the single-sequence
// intercepts wherever its readings sit near one sequence, and the step is
// cut twice. LineAt fits B (1 - eps p) + A x at the eps priced, as the C38
// reference does (dmean jf_c39 negpost), so B is the batched intercept. The
// zero value is "not kept" (a line restored from a learned state written
// before the moments were): LineAt then gives the line as it stands.
type StepMoments struct {
	W, P, PP, X, XP, XX, Y, YP, XY float64
}

// IsZero reports that no moment was kept.
func (m StepMoments) IsZero() bool { return m == StepMoments{} }

// add sums one point at weight w.
func (m *StepMoments) add(x, p, y, w float64) {
	m.W += w
	m.P += w * p
	m.PP += w * p * p
	m.X += w * x
	m.XP += w * x * p
	m.XX += w * x * x
	m.Y += w * y
	m.YP += w * y * p
	m.XY += w * x * y
}

// LineAt is line fitted again with the single-sequence share eps known: the
// least squares B, A of y = B (1 - eps p) + A x over the points m summed.
// It is line itself, to the bit, where eps is 0, m is zero (not kept), m
// holds a non-finite sum, or the refit is singular or not a valid line
// (ValidModel).
func (m StepMoments) LineAt(line Model, eps float64) Model {
	if eps == 0 || !finite(eps) || m.IsZero() || !m.finite() {
		return line
	}
	suu := m.W - 2*eps*m.P + eps*eps*m.PP
	sux := m.X - eps*m.XP
	suy := m.Y - eps*m.YP
	det := suu*m.XX - sux*sux
	if !(det > 1e-12*math.Abs(suu*m.XX)) {
		return line
	}
	b := (suy*m.XX - sux*m.XY) / det
	a := (suu*m.XY - sux*suy) / det
	if !ValidModel(a, b) || !(b > 0) {
		return line
	}
	return Model{A: a, B: b}
}

// finite reports every sum of m finite.
func (m StepMoments) finite() bool {
	for _, v := range [...]float64{m.W, m.P, m.PP, m.X, m.XP, m.XX, m.Y, m.YP, m.XY} {
		if !finite(v) {
			return false
		}
	}
	return true
}

// finite reports x neither NaN nor infinite.
func finite(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }

// FitMoments is the StepMoments of the points the line by fill is fitted
// on (Fit): each observation at its fill, its ITL and the pi1 of the
// sequences its replica ran (Observation.Sequences), weighted as Fit weighs
// it (by its tokens where every observation carries them, else one). It is
// zero, not kept, where an observation did not read its sequences: no pi1 is
// guessed for it.
func FitMoments(obs []Observation) StepMoments {
	if len(obs) == 0 {
		return StepMoments{}
	}
	w, weighted := tokenWeights(obs)
	var m StepMoments
	for i, o := range obs {
		if !(o.Sequences > 0) || math.IsInf(o.Sequences, 0) {
			return StepMoments{}
		}
		wi := 1.0
		if weighted {
			wi = w[i]
		}
		m.add(o.K, SingleStepFraction(max(o.Sequences, 1)), o.ITLSec, wi)
	}
	return m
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
