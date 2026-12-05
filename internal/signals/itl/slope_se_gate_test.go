package itl

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The full fit gated on its slope's standard error (Admission.SlopeSEGate).

// seLine is the line the gate's fleets read: 0.09 s of ITL per unit of fill
// over a 28 ms step, a P/D decode group's per-step line.
var seLine = Model{A: 0.09, B: 0.028}

// seFleetLo and seFleetHi are the fills the gate's fleets span: never 0.30
// apart.
const seFleetLo, seFleetHi = 0.07, 0.25

// seFleetRows is one cycle of eleven replicas, each at its own fill in
// [seFleetLo, seFleetHi], drifting slowly with the cycle, on seLine with 1%
// noise.
func seFleetRows(rng *rand.Rand, cycle int) []domain.ReplicaMetrics {
	const n = 11
	rows := make([]domain.ReplicaMetrics, 0, n)
	for i := range n {
		phase := float64(i)/float64(n) + float64(cycle)/480
		k := seFleetLo + (seFleetHi-seFleetLo)*(0.5+0.5*math.Sin(2*math.Pi*phase))
		itl := seLine.ITLAt(k) * (1 + 0.01*rng.NormFloat64())
		rows = append(rows, domain.ReplicaMetrics{PodName: fmt.Sprintf("g-%d", i), VariantName: "v", Ready: true,
			KvUsageMean: k, KvUsageMeanKnown: true, KvUsageInstant: k, AvgITL: itl})
	}
	return rows
}

// seRun observes cycles of an eleven-replica fleet at a 15 s cycle whose
// fills span 0.07 to 0.25, and returns the last reading and the tracker.
func seRun(t *testing.T, adm Admission, cycles int) (Reading, *Tracker) {
	t.Helper()
	rng := rand.New(rand.NewPCG(7, 11))
	tr := NewTracker()
	start := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	var r Reading
	for c := range cycles {
		r = tr.Observe("key", "v", seFleetRows(rng, c), adm, start.Add(time.Duration(c)*15*time.Second))
	}
	return r, tr
}

// A fleet whose fills span 0.07 to 0.25 never spreads 0.30: without the gate
// (the negative control) its line stays pinned; with it, the full fit is
// taken from 30 minutes of readings and finds the slope.
func TestTracker_SlopeSEGateFitsANarrowFleet(t *testing.T) {
	gate := Admission{MinK: DefaultSEGateMinObservableK, SlopeSEGate: true}
	on, _ := seRun(t, gate, 120)
	off, _ := seRun(t, Admission{MinK: DefaultSEGateMinObservableK}, 120)
	if on.Tier != TierOLS || !on.Ready {
		t.Fatalf("on: tier %q ready %v, want the full fit", on.Tier, on.Ready)
	}
	if math.Abs(on.Model.A-seLine.A) > 0.05*seLine.A || math.Abs(on.Model.B-seLine.B) > 0.002 {
		t.Errorf("on: %+v, want about %+v", on.Model, seLine)
	}
	if off.Tier == TierOLS || off.Ready {
		t.Errorf("off: tier %q ready %v, want no full fit on a spread of %.2f", off.Tier, off.Ready, off.SteadySpread)
	}
}

// With the gate the window holds DefaultObservationMaxAge of readings, not
// the latest DefaultWindowMaxSize: 120 cycles of eleven replicas are 1320.
func TestTracker_SlopeSEGateWindowHoldsThirtyMinutes(t *testing.T) {
	on, _ := seRun(t, Admission{MinK: DefaultSEGateMinObservableK, SlopeSEGate: true}, 140)
	off, _ := seRun(t, Admission{MinK: DefaultSEGateMinObservableK}, 140)
	// 30 minutes at 15 s is 121 cycles of the 140 (the cutoff's own cycle kept).
	if on.Held < 120*11 || on.Held > 122*11 {
		t.Errorf("on: window holds %d readings, want 30 minutes' (about %d)", on.Held, 121*11)
	}
	if off.Held > DefaultWindowMaxSize {
		t.Errorf("off: window holds %d readings, want at most %d", off.Held, DefaultWindowMaxSize)
	}
}

// Readings with no slope in them, ITL flat in fill with 5% noise, give no
// full fit under the gate: the slope's error is not under a tenth of it.
func TestTracker_SlopeSEGateRefusesAFlatNoisyFleet(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 9))
	tr := NewTracker()
	start := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	adm := Admission{MinK: DefaultSEGateMinObservableK, SlopeSEGate: true}
	var r Reading
	for c := range 120 {
		rows := seFleetRows(rng, c)
		for i := range rows {
			rows[i].AvgITL = 0.04 * (1 + 0.05*rng.NormFloat64())
		}
		r = tr.Observe("key", "v", rows, adm, start.Add(time.Duration(c)*15*time.Second))
	}
	if r.Tier == TierOLS || r.Ready {
		t.Errorf("tier %q ready %v on readings with no slope, want no full fit", r.Tier, r.Ready)
	}
}

// A replica's readings inside one minute repeat its minute's ITL: counted
// once, four copies of each leave the slope's error where one copy put it,
// and counted four times (the negative control, every copy its own minute)
// they halve it.
func TestSlopeRelSE_CountsAReplicaMinuteOnce(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 1))
	start := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	once := make([]Observation, 0, 40)
	four := make([]Observation, 0, 160)
	apart := make([]Observation, 0, 160)
	for m := range 40 {
		k := 0.07 + 0.18*rng.Float64()
		o := Observation{K: k, ITLSec: seLine.ITLAt(k) * (1 + 0.03*rng.NormFloat64()), pod: "g",
			Timestamp: start.Add(time.Duration(m) * time.Minute)}
		once = append(once, o)
		for q := range 4 {
			c := o
			c.Timestamp = o.Timestamp.Add(time.Duration(q) * 15 * time.Second)
			four = append(four, c)
			c.Timestamp = start.Add(time.Duration(4*m+q) * time.Minute)
			apart = append(apart, c)
		}
	}
	r1, r4, ra := slopeRelSE(once), slopeRelSE(four), slopeRelSE(apart)
	if math.Abs(r4/r1-1) > 0.05 {
		t.Errorf("four copies a minute: relative SE %.4f, want one copy's %.4f", r4, r1)
	}
	if math.Abs(ra/r1-0.5) > 0.05 {
		t.Errorf("four copies, each its own minute: relative SE %.4f, want half of %.4f", ra, r1)
	}
}

// The slope's error is +Inf where there is no positive slope to read.
func TestSlopeRelSE_NoPositiveSlopeIsInf(t *testing.T) {
	start := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
	falling := make([]Observation, 0, 10)
	same := make([]Observation, 0, 10)
	for i := range 10 {
		at := start.Add(time.Duration(i) * time.Minute)
		falling = append(falling, Observation{K: 0.1 + 0.02*float64(i), ITLSec: 0.05 - 0.001*float64(i), Timestamp: at})
		same = append(same, Observation{K: 0.2, ITLSec: 0.04 + 0.001*float64(i), Timestamp: at})
	}
	for name, obs := range map[string][]Observation{"falling": falling, "one fill": same, "two readings": falling[:2]} {
		if r := slopeRelSE(obs); !math.IsInf(r, 1) {
			t.Errorf("%s: relative SE %g, want +Inf", name, r)
		}
	}
}

// A refit of what the tracker kept under the gate (KeyReadings.SlopeSEGate)
// takes the full fit Observe took; refit without the gate (the negative
// control) it is judged by the spread, and is not.
func TestRefit_SlopeSEGateReadsTheKeptGate(t *testing.T) {
	on, tr := seRun(t, Admission{MinK: DefaultSEGateMinObservableK, SlopeSEGate: true}, 120)
	if on.Tier != TierOLS {
		t.Fatalf("premise: tier %q, want the full fit", on.Tier)
	}
	kept := tr.Readings("key")
	if !kept.SlopeSEGate {
		t.Fatal("the kept readings do not say they were judged by the gate")
	}
	got := Refit(kept.All, kept.Steady, DefaultBaselineSec, 0, Admission{SlopeSEGate: kept.SlopeSEGate})
	if got.Tier != TierOLS || got.Model != on.Model {
		t.Errorf("refit with the gate: %q %+v, want the tracker's %+v", got.Tier, got.Model, on.Model)
	}
	if spread := Refit(kept.All, kept.Steady, DefaultBaselineSec, 0, Admission{}); spread.Tier == TierOLS {
		t.Errorf("refit by the spread: tier %q, want no full fit", spread.Tier)
	}
	_, offTr := seRun(t, Admission{MinK: DefaultSEGateMinObservableK}, 30)
	if offTr.Readings("key").SlopeSEGate {
		t.Error("readings kept without the gate say they were judged by it")
	}
}

// The gate's floor: the policy's where it states one, else the lower of the
// two.
func TestGateFloor(t *testing.T) {
	for _, c := range []struct {
		lo     float64
		stated bool
		want   float64
	}{
		{0.15, false, DefaultSEGateMinObservableK},
		{0.15, true, 0.15},
		{0.03, false, 0.03},
		{0.20, true, 0.20},
	} {
		if got := GateFloor(c.lo, c.stated); got != c.want {
			t.Errorf("GateFloor(%g, %v) = %g, want %g", c.lo, c.stated, got, c.want)
		}
	}
}
