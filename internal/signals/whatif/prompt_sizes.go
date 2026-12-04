package whatif

import "math"

// MaxPromptSizePoints is the most points a PromptSizes holds: one a
// histogram bucket with requests in it. The engines' computed-prompt
// histogram has 19 bounds on a 1-2-5 ladder to 1e6, and one more bucket past
// the last.
const MaxPromptSizePoints = 32

// PromptSizePoint is one point of a measured prompt-size distribution: a
// prompt of Ratio times the mean, carrying Share of the requests.
type PromptSizePoint struct {
	Ratio, Share float64
}

// PromptSizes is the computed-prompt size distribution as measured: one
// point a histogram bucket with requests in it (ReadPromptSizes), each at
// its share of the requests and its length over the mean, so that the
// question's mean prompt (Prefill.PromptTokens) scales it. Budget is the
// prefill engine's step budget (max_num_batched_tokens), which the caller
// states from the engine's configuration. It is comparable, so a
// backtest step can key a fleet on it. The zero value is none.
type PromptSizes struct {
	Points [MaxPromptSizePoints]PromptSizePoint
	// N is the points used, in increasing length.
	N int
	// Budget is the step budget, tokens: a prompt longer than it is
	// computed a chunk a step (the tail), one at most it in one step (the
	// body).
	Budget float64
}

// Set says s holds a distribution with a budget.
func (s PromptSizes) Set() bool { return s.N > 0 && s.Budget > 0 }

// valid says s is a distribution ReadPromptSizes could have read, with a
// budget.
func (s PromptSizes) valid() bool {
	if s.N < 1 || s.N > MaxPromptSizePoints || !(s.Budget > 0) || !Finite(s.Budget) {
		return false
	}
	var share float64
	for _, p := range s.Points[:s.N] {
		if !(p.Ratio > 0) || !Finite(p.Ratio) || !(p.Share > 0) || !(p.Share <= 1) {
			return false
		}
		share += p.Share
	}
	return share > 0 && Finite(share)
}

// ReadPromptSizes is the pooled computed-prompt histogram as a size
// distribution: one point a bucket with requests in it, at its share of the
// requests. The histogram counts the requests in each bucket, not where in
// it they sit, so every point is taken at one common place t in [0, 1]
// across its bucket, lo + t (hi - lo), the t at which the points' mean is
// mean, E[I_eff] (computed tokens over requests, as ReadPromptSpreadWithin
// reads it): the distribution holds the measured mean and the measured
// bucket shares, and assumes nothing of a shape. A mean the buckets cannot
// hold is held at the nearer edge. Mass past the last finite bound is a
// bucket up to contextTokens, the engines' context window. False is no
// histogram, no mean, or open mass with no window above it.
func ReadPromptSizes(pooled map[float64]float64, mean, contextTokens float64) (PromptSizes, bool) {
	if !(mean > 0) || !Finite(mean) {
		return PromptSizes{}, false
	}
	buckets, below, _, read := promptBuckets(pooled, contextTokens)
	if read != bucketsClosed || !(below > 0) {
		return PromptSizes{}, false
	}
	var used []promptBucket
	for _, b := range buckets {
		if b.n > 0 {
			used = append(used, b)
		}
	}
	if len(used) == 0 || len(used) > MaxPromptSizePoints {
		return PromptSizes{}, false
	}
	var atLo, atHi float64
	for _, b := range used {
		atLo += b.n * b.lo / below
		atHi += b.n * b.hi / below
	}
	t := 0.5
	if atHi > atLo {
		t = min(max((mean-atLo)/(atHi-atLo), 0), 1)
	}
	var s PromptSizes
	var m float64
	for i, b := range used {
		x := b.lo + t*(b.hi-b.lo)
		s.Points[i] = PromptSizePoint{Ratio: x, Share: b.n / below}
		m += x * b.n / below
	}
	if !(m > 0) {
		return PromptSizes{}, false
	}
	for i := range used {
		s.Points[i].Ratio /= m
	}
	s.N = len(used)
	return s, true
}

// SizesWithin is the window's prompt-size distribution (ReadPromptSizes),
// pooled as SpreadWithin pools it, with the same evidence floor. Budget is
// left to the caller.
func (w *PromptWindow) SizesWithin(contextTokens float64) (PromptSizes, bool) {
	pooled, mean, ok := w.pooled()
	if !ok {
		return PromptSizes{}, false
	}
	return ReadPromptSizes(pooled, mean, contextTokens)
}

// normalized is the points with their shares summed to 1 and their mean
// ratio 1: a distribution put on a grid keeps its shape, not its sums.
func (s PromptSizes) normalized() (ratio, share []float64) {
	var tot, m float64
	for _, p := range s.Points[:s.N] {
		tot += p.Share
		m += p.Share * p.Ratio
	}
	ratio, share = make([]float64, s.N), make([]float64, s.N)
	for i, p := range s.Points[:s.N] {
		share[i] = p.Share / tot
		ratio[i] = p.Ratio * tot / m
	}
	return ratio, share
}

// OnGrid is s with each ratio and share at sig significant digits, so that
// steps of nearly one distribution share a fleet.
func (s PromptSizes) OnGrid(sig int) PromptSizes {
	for i := range s.Points[:s.N] {
		s.Points[i].Ratio = sigRound(s.Points[i].Ratio, sig)
		s.Points[i].Share = sigRound(s.Points[i].Share, sig)
	}
	return s
}

// sigRound is x at sig significant digits.
func sigRound(x float64, sig int) float64 {
	if !(x > 0) || !Finite(x) {
		return x
	}
	e := math.Pow(10, float64(sig)-math.Ceil(math.Log10(x)))
	return math.Round(x*e) / e
}
