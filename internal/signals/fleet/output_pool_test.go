package fleet

import (
	"math"
	"testing"
)

// A pool of cycles reads D from the weighted moments of its read cycles: the
// zero pool leaves an unread cycle out, EveryCycleRead reads none then, and
// no weight on a read cycle is no reading.
func TestOutputPool(t *testing.T) {
	near := func(want, got float64) bool { return math.Abs(want-got) < 1e-12 }
	// Two cycles of equal lengths, 100 and 300 tokens, at one weight: E[O]
	// 200, E[O^2] 50000, D 1.25. A third read nothing.
	cycles := []OutputCycle{{Weight: 1, Mean: 100, Squared: 1e4}, {Weight: 1, Mean: 300, Squared: 9e4}, {Weight: 5, Mean: 200}}
	if d, ok := (OutputPool{}).Dispersion(cycles); !ok || !near(1.25, d) {
		t.Fatalf("zero pool: %v %v, want 1.25", d, ok)
	}
	if _, ok := (OutputPool{EveryCycleRead: true}).Dispersion(cycles); ok {
		t.Fatal("EveryCycleRead: one unread cycle reads no D")
	}
	if d, ok := (OutputPool{EveryCycleRead: true}).Dispersion(cycles[:2]); !ok || !near(1.25, d) {
		t.Fatalf("EveryCycleRead, all read: %v %v, want 1.25", d, ok)
	}
	// The faster cycle weighs three times the other: E[O] 250, E[O^2] 70000.
	if d, _ := (OutputPool{}).Dispersion([]OutputCycle{{1, 100, 1e4}, {3, 300, 9e4}}); !near(70000/62500.0, d) {
		t.Fatalf("weighted: %v", d)
	}
	for name, c := range map[string][]OutputCycle{
		"none":           nil,
		"no weight":      {{Weight: 0, Mean: 100, Squared: 1e4}},
		"NaN squared":    {{Weight: 1, Mean: 100, Squared: math.NaN()}},
		"negative bound": {{Weight: 1, Mean: 100, Squared: -1}},
	} {
		if _, ok := (OutputPool{}).Dispersion(c); ok {
			t.Errorf("%s: read a D", name)
		}
	}
	// A cycle with a bound and no usable length: the zero pool reads it, as
	// the planner's shapeOf always has, and its D is 1 (shape.Dispersion of a
	// mean that is not positive); the step's pool reads no D.
	for name, c := range map[string][]OutputCycle{
		"no mean":             {{Weight: 1, Mean: 0, Squared: 1e4}},
		"NaN mean":            {{Weight: 1, Mean: math.NaN(), Squared: 1e4}},
		"NaN mean beside one": {{Weight: 1, Mean: 100, Squared: 4e4}, {Weight: 1, Mean: math.NaN(), Squared: 1e4}},
	} {
		if d, ok := (OutputPool{}).Dispersion(c); !ok || d != 1 {
			t.Errorf("%s, zero pool: %v %v, want 1 true", name, d, ok)
		}
		if _, ok := (OutputPool{EveryCycleRead: true}).Dispersion(c); ok {
			t.Errorf("%s, EveryCycleRead: read a D", name)
		}
	}
}
