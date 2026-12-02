package itl

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// narrowRows is three replicas at fill k on floorTrue, each read with noise
// of its own: e times -1, 0 or +1 by replica and cycle c.
func narrowRows(k, e float64, c int, start time.Time) []domain.ReplicaMetrics {
	out := make([]domain.ReplicaMetrics, 0, 3)
	for i := range 3 {
		n := float64((i+c)%3 - 1)
		out = append(out, domain.ReplicaMetrics{PodName: fmt.Sprintf("pod-%d", i), VariantName: "v", Ready: true,
			ReadySince: start.Add(-time.Hour), KvCacheUsage: k, KvUsageInstant: k, AvgITL: floorTrue.ITLAt(k) + e*n})
	}
	return out
}

// narrowRun observes 20 cycles at a fill of 0.12, under the band's 0.15
// bottom, then 12 in it at 0.16 to 0.20: the pinned readings' mean fill
// about 1.5 times the floor's, the narrow spread a fleet sitting just above
// the band's bottom reads. e is the band readings' noise.
func narrowRun(adm Admission, e float64, start time.Time) Reading {
	tr := NewTracker()
	adm.MinK, adm.MaxK = 0.15, 0.85
	var r Reading
	c := 0
	for ; c < 20; c++ {
		r = tr.Observe("k", "v", narrowRows(0.12, 0, c, start), adm, start.Add(time.Duration(c)*15*time.Second))
	}
	for i := range 12 {
		k := 0.16 + 0.04*float64(i%5)/4
		r = tr.Observe("k", "v", narrowRows(k, e, c+i, start), adm, start.Add(time.Duration(c+i)*15*time.Second))
	}
	return r
}

// On a narrow fill spread the floor intercept is taken where the readings
// are quiet enough to read a slope across it, and B is the truth's; the
// fixed ratio refused it and left the line on the default B (the negative
// control, the same run without the admission). On noisy readings it is
// refused, as the ratio refused it.
func TestTracker_FloorInterceptIdentifiedOnANarrowSpread(t *testing.T) {
	start := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	on := Admission{BaselineFromFloor: true, FloorInterceptIdentified: true}
	quiet := narrowRun(on, 0.0001, start)
	ratio := narrowRun(Admission{BaselineFromFloor: true}, 0.0001, start)
	noisy := narrowRun(on, 0.01, start)
	if quiet.Tier != TierPinnedB || ratio.Tier != TierPinnedB || noisy.Tier != TierPinnedB {
		t.Fatalf("premise: pinned fits; got %q, %q, %q", quiet.Tier, ratio.Tier, noisy.Tier)
	}
	if quiet.FloorK != 0.12 || ratio.FloorK != 0.12 {
		t.Fatalf("premise: the floor read at 0.12; got %g and %g", quiet.FloorK, ratio.FloorK)
	}
	if !quiet.PinnedAtFloor || math.Abs(quiet.Model.B-floorTrue.B) > 0.0005 {
		t.Errorf("quiet: B %.5f (pinned at floor %v), want within 0.5 ms of %.3f", quiet.Model.B, quiet.PinnedAtFloor, floorTrue.B)
	}
	if ratio.PinnedAtFloor || ratio.Model.B != DefaultBaselineSec {
		t.Errorf("negative control: the ratio took B %.5f (pinned at floor %v), want the default", ratio.Model.B, ratio.PinnedAtFloor)
	}
	if noisy.PinnedAtFloor || noisy.Model.B != DefaultBaselineSec {
		t.Errorf("noisy: B %.5f (pinned at floor %v), want the default: the slope is not read in 10 ms of noise",
			noisy.Model.B, noisy.PinnedAtFloor)
	}
}

// The rise must clear two standard errors of the floor and the mean
// combined; readings of one replica a minute count once.
func TestFloorInterceptIdentified_TheBar(t *testing.T) {
	at := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	line := Model{A: 0.05, B: 0.012}
	floor := Observation{K: 0.14, ITLSec: line.ITLAt(0.14)}
	// Ten replicas at 0.20, a rise of 3 ms, noise of 1 ms about the line.
	pinned := func(sameMinute bool) []Observation {
		out := make([]Observation, 0, 10)
		for i := range 10 {
			pod, ts := fmt.Sprintf("p%d", i), at
			if sameMinute {
				pod, ts = "p0", at.Add(time.Duration(i)*time.Second)
			}
			out = append(out, Observation{K: 0.20, ITLSec: line.ITLAt(0.20) + 0.001*float64(i%2*2-1), pod: pod, Timestamp: ts})
		}
		return out
	}
	b, ok := floorInterceptIdentified(pinned(false), floor, 0)
	if !ok || math.Abs(b-line.B) > 1e-9 {
		t.Errorf("ten replicas: B %g (ok %v), want %g", b, ok, line.B)
	}
	if _, ok := floorIntercept(pinned(false), floor); ok {
		t.Error("negative control: the ratio took a mean fill 1.43 times the floor's")
	}
	// One replica's ten readings in a minute: one independent reading, a
	// mean error of 1.1 ms, and a 3 ms rise is short of 2 x hypot(1.2, 1.1).
	if _, ok := floorInterceptIdentified(pinned(true), floor, 0.0012); ok {
		t.Error("one replica a minute was read as ten independent readings")
	}
	if _, ok := floorInterceptIdentified(pinned(false), floor, 0.0012); !ok {
		t.Error("ten replicas: a 3 ms rise against a floor error of 1.2 ms was refused")
	}
	if _, ok := floorInterceptIdentified(pinned(false), floor, -1); ok {
		t.Error("a floor with no spread read was taken")
	}
	if _, ok := floorInterceptIdentified(pinned(false), Observation{K: 0.25, ITLSec: line.ITLAt(0.25)}, 0); ok {
		t.Error("a floor above the readings' mean fill was taken")
	}
}

// The floor's standard error is half the ITL spread one rank error either
// side of it, wider on readings that share a replica and a minute.
func TestBelowBandSpread(t *testing.T) {
	at := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	read := func(pods int) []Observation {
		out := make([]Observation, 0, 50)
		for i := range 50 {
			out = append(out, Observation{K: 0.05, ITLSec: 0.010 + 0.0001*float64(i),
				pod: fmt.Sprintf("p%d", i%pods), Timestamp: at.Add(time.Duration(i/pods) * time.Minute)})
		}
		return out
	}
	// 50 independent readings: the 5th, rank error 3 either side.
	if got := belowBandSpread(read(50), 0.15); math.Abs(got-0.0003) > 1e-12 {
		t.Errorf("independent: %g, want 0.3 ms", got)
	}
	shared := read(50)
	for i := range shared {
		shared[i].pod, shared[i].Timestamp = "p0", at
	}
	if got, ind := belowBandSpread(shared, 0.15), belowBandSpread(read(50), 0.15); !(got > ind) {
		t.Errorf("one replica in one minute: %g, want wider than %g", got, ind)
	}
	if got := belowBandSpread(read(50)[:BelowBandMinReadings-1], 0.15); got != -1 {
		t.Errorf("too few: %g, want -1", got)
	}
	if got := belowBandSpread(read(50), 0.01); got != -1 {
		t.Errorf("none under the bottom: %g, want -1", got)
	}
}
