package itl

import (
	"math"
	"testing"
	"time"
)

// The anchor is the latest readings' mean: an older reading, however many,
// is not the live measurement.
func TestPriorAnchor_TheLatestReadingsMean(t *testing.T) {
	t0 := time.Unix(1000, 0)
	rs := []Observation{
		{K: 0.9, ITLSec: 0.05, Timestamp: t0},
		{K: 0.9, ITLSec: 0.05, Timestamp: t0},
		{K: 0.2, ITLSec: 0.010, Timestamp: t0.Add(15 * time.Second)},
		{K: 0.4, ITLSec: 0.014, Timestamp: t0.Add(15 * time.Second)},
		{K: 0.3, ITLSec: 0, Timestamp: t0.Add(30 * time.Second)}, // no ITL: not a reading
	}
	a, ok := PriorAnchor(rs)
	if !ok {
		t.Fatal("no anchor")
	}
	if math.Abs(a.K-0.3) > 1e-12 || math.Abs(a.ITLSec-0.012) > 1e-12 || !a.Timestamp.Equal(t0.Add(15*time.Second)) {
		t.Fatalf("anchor %+v, want K 0.3, ITL 0.012 at the latest cycle with readings", a)
	}
	if _, ok := PriorAnchor([]Observation{{K: 0.3}}); ok {
		t.Fatal("an anchor from no ITL")
	}
}

// The prior's line runs through its anchor at the stated slope over
// intercept, and recovers a line whose ratio is the prior's from any
// reading on it.
func TestPriorLine_ThroughTheAnchorAtTheRatio(t *testing.T) {
	truth := Model{A: 0.03, B: 0.01}
	for _, k := range []float64{0, 0.1, 0.35, 0.8} {
		m, ok := PriorLine(truth.A/truth.B, Observation{K: k, ITLSec: truth.ITLAt(k)})
		if !ok {
			t.Fatalf("k %.2f: no line", k)
		}
		if math.Abs(m.A-truth.A) > 1e-12 || math.Abs(m.B-truth.B) > 1e-12 {
			t.Fatalf("k %.2f: line %+v, want %+v", k, m, truth)
		}
	}
	for _, bad := range []struct {
		r float64
		o Observation
	}{{0, Observation{K: 0.3, ITLSec: 0.01}}, {-1, Observation{K: 0.3, ITLSec: 0.01}}, {math.Inf(1), Observation{K: 0.3, ITLSec: 0.01}},
		{3, Observation{K: 0.3}}, {3, Observation{K: -0.1, ITLSec: 0.01}}, {3, Observation{K: math.NaN(), ITLSec: 0.01}}} {
		if m, ok := PriorLine(bad.r, bad.o); ok {
			t.Fatalf("ratio %v anchor %+v gave line %+v", bad.r, bad.o, m)
		}
	}
}
