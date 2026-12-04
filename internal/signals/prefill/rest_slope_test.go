package prefill

import (
	"math"
	"testing"
	"time"
)

// The rest's prompt slope is read from the first window as the proportional
// ratio of its prompt-linear steps to its whole prompt, and from
// MinRestWindows spread windows as their least-squares line, held to
// [0, the ratio]: a line through a positive intercept reads under the
// ratio, one through a negative intercept is held at it, and a level is
// not needed for either.
func TestRestPromptSlope_RatioThenLineHeldToTheRatio(t *testing.T) {
	now := time.Unix(1e9, 0)
	sample := func(i int, whole, lin float64) restSample {
		return restSample{at: now.Add(-time.Duration(i) * time.Minute), whole: whole, process: lin, processRead: true,
			papi: 0.01, papiRead: true}
	}
	one := []restSample{sample(0, 80000, 0.39)}
	got, line := restPromptSlope(one, now, DefaultRestHalfLife)
	if line || math.Abs(got-0.40/80000) > 1e-15 {
		t.Errorf("one window: slope %g line %v, want the ratio %g", got, line, 0.40/80000)
	}
	fit := fitRest(one, now, DefaultRestHalfLife)
	if fit.Refused != TooFewRestWindows || fit.PromptSlope != got {
		t.Errorf("one window: refused %q slope %g, want %q and %g", fit.Refused, fit.PromptSlope, TooFewRestWindows, got)
	}
	pos, neg := make([]restSample, 0, 8), make([]restSample, 0, 8)
	for i := range 8 {
		w := 50000 + 10000*float64(i)
		pos = append(pos, sample(i, w, 0.05+4e-6*w-0.01))
		neg = append(neg, sample(i, w, -0.02+6e-6*w-0.01))
	}
	got, line = restPromptSlope(pos, now, DefaultRestHalfLife)
	if !line || math.Abs(got-4e-6) > 1e-12 {
		t.Errorf("positive intercept: slope %g line %v, want 4e-6 from the line", got, line)
	}
	got, line = restPromptSlope(neg, now, DefaultRestHalfLife)
	var sl, sx float64
	for _, s := range neg {
		wt := math.Exp2(-float64(now.Sub(s.at)) / float64(DefaultRestHalfLife))
		v, _ := s.linear()
		sl, sx = sl+wt*v, sx+wt*s.whole
	}
	ratio := sl / sx
	if !line || math.Abs(got-ratio) > 1e-15 || !(got < 6e-6) {
		t.Errorf("negative intercept: slope %g, want it held at the ratio %g (under the line's 6e-6)", got, ratio)
	}
	if got, _ := restPromptSlope(nil, now, DefaultRestHalfLife); got != 0 {
		t.Errorf("no window: slope %g", got)
	}
}
