package itl

import (
	"fmt"
	"math"
	"testing"
	"time"
)

// A rise read off a narrow fill spread, with the floor noisy, lands the
// identified intercept far under the floor: the slope it rests on is too
// steep. Bounded, B is held at the floor less two standard errors of the
// rise; a true line whose B sits inside that bound is read as it is.
func TestFloorInterceptBounded_HoldsBUnderTheFloorByItsNoise(t *testing.T) {
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	readings := func(line Model, k float64) []Observation {
		out := make([]Observation, 0, 10)
		for i := range 10 {
			out = append(out, Observation{K: k, ITLSec: line.ITLAt(k) + 0.0002*float64(i%2*2-1),
				pod: fmt.Sprintf("p%d", i), Timestamp: at})
		}
		return out
	}
	// The floor reads 12 ms at fill 0.12; ten replicas at 0.16 read 15 ms:
	// a slope of 75 ms a unit of fill, and an intercept of 3 ms.
	floor := Observation{K: 0.12, ITLSec: 0.012}
	steep := readings(Model{A: 0.075, B: 0.003}, 0.16)
	const floorSE = 0.0005
	free, ok := floorInterceptIdentified(steep, floor, floorSE)
	if !ok || math.Abs(free-0.003) > 1e-4 {
		t.Fatalf("premise: the identified rule reads B %g (ok %v), want 3 ms", free, ok)
	}
	_, se, _ := floorRise(steep, floor, floorSE)
	want := floor.ITLSec - floorRiseZ*se
	got, ok := floorInterceptBounded(steep, floor, floorSE)
	if !ok || math.Abs(got-want) > 1e-12 {
		t.Errorf("bounded: B %g (ok %v), want the floor less two standard errors, %g", got, ok, want)
	}
	if !(got > free) {
		t.Errorf("negative control: the bound did not raise B (%g, identified %g)", got, free)
	}

	// A shallow line, B 11.5 ms: inside the bound, read unchanged.
	shallow := Model{A: 0.004, B: 0.0115}
	floor = Observation{K: 0.12, ITLSec: shallow.ITLAt(0.12)}
	flat := readings(shallow, 0.6)
	id, ok1 := floorInterceptIdentified(flat, floor, 0.0003)
	bd, ok2 := floorInterceptBounded(flat, floor, 0.0003)
	if !ok1 || !ok2 || id != bd {
		t.Errorf("a B inside the bound moved: identified %g (ok %v), bounded %g (ok %v)", id, ok1, bd, ok2)
	}

	// Whatever the identified rule refuses, the bounded one refuses.
	if _, ok := floorInterceptBounded(steep, floor, -1); ok {
		t.Error("a floor with no spread read was taken")
	}
}

// The tracker reads the bound only with both admissions set: with
// FloorInterceptBounded alone, the ratio rule stands.
func TestTracker_FloorInterceptBoundedNeedsIdentified(t *testing.T) {
	start := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	both := narrowRun(Admission{BaselineFromFloor: true, FloorInterceptIdentified: true, FloorInterceptBounded: true}, 0.0001, start)
	id := narrowRun(Admission{BaselineFromFloor: true, FloorInterceptIdentified: true}, 0.0001, start)
	alone := narrowRun(Admission{BaselineFromFloor: true, FloorInterceptBounded: true}, 0.0001, start)
	if !both.PinnedAtFloor || !id.PinnedAtFloor {
		t.Fatalf("premise: both pinned at the floor; got %v and %v", both.PinnedAtFloor, id.PinnedAtFloor)
	}
	if both.Model.B < id.Model.B {
		t.Errorf("bounded B %g under the identified %g", both.Model.B, id.Model.B)
	}
	if alone.PinnedAtFloor {
		t.Errorf("the bound alone took the floor intercept (B %g): it rests on the identified rule", alone.Model.B)
	}
}
