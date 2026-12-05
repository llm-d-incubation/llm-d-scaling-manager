package whatif

import (
	"math"
	"slices"
	"strings"
	"testing"
)

// A cost flat to a use of 60 and rising past it reads its onset at the first
// point of the rise; the same cost with no rise is not reached, at least the
// most use read; too few points read no onset but say what was seen.
func TestOnsetOf_ReadsTheRise(t *testing.T) {
	var rising, flat []UsePoint
	for u := 1.0; u <= 100; u++ {
		c := 1.0
		if u >= 60 {
			c = 1 + 0.02*(u-59)
		}
		rising = append(rising, UsePoint{Use: u, Cost: c})
		flat = append(flat, UsePoint{Use: u, Cost: 1})
	}
	o := OnsetOf(rising)
	if !o.Reached || o.Value < 60 || o.Value > 70 {
		t.Errorf("rising: %+v, want reached between 60 and 70", o)
	}
	if l := o.Limit(BoundCPU); l.Source != LimitMeasured {
		t.Errorf("a reached onset is measured: %+v", l)
	}
	f := OnsetOf(flat)
	if f.Reached || f.Value != 100 || !f.Seen {
		t.Errorf("flat: %+v, want not reached, at least 100", f)
	}
	if l := f.Limit(BoundCPU); l.Source != LimitLowerBound || l.Value != 100 {
		t.Errorf("an onset not reached is a lower bound at the most read: %+v", l)
	}
	few := OnsetOf(rising[90:])
	if few.Reached || few.Value != 100 {
		t.Errorf("ten points: %+v, want not reached", few)
	}
	if l := OnsetOf(nil).Limit(BoundCPU); !math.IsNaN(l.Value) {
		t.Errorf("no point is not seen: %+v", l)
	}
}

// A zero baseline (a throttled share) rises by the absolute step; a cost
// that only spikes at one point is no onset.
func TestOnsetOf_ZeroBaselineAndSpikes(t *testing.T) {
	var pts []UsePoint
	for u := 1.0; u <= 60; u++ {
		c := 0.0
		if u > 50 {
			c = 0.05
		}
		if u == 20 {
			c = 0.9
		}
		pts = append(pts, UsePoint{Use: u, Cost: c})
	}
	o := OnsetOf(pts)
	if !o.Reached || o.Value < 49 || o.Value > 51 {
		t.Errorf("%+v, want reached at 49 to 51", o)
	}
}

// The fit projects the use and the rate at which it reaches a use; a use
// that does not grow with the rate has no such rate.
func TestFitUse(t *testing.T) {
	var pts []UsePoint
	for r := 0.0; r < 10; r++ {
		pts = append(pts, UsePoint{Rate: r, Use: 2 + 0.5*r})
	}
	f := FitUse(pts)
	if !f.OK || math.Abs(f.Base-2) > 1e-9 || math.Abs(f.PerRate-0.5) > 1e-9 {
		t.Fatalf("fit %+v, want 2 + 0.5 r", f)
	}
	if got := f.RateAt(7); math.Abs(got-10) > 1e-9 {
		t.Errorf("rate at 7: %g, want 10", got)
	}
	var flat []UsePoint
	for r := 0.0; r < 10; r++ {
		flat = append(flat, UsePoint{Rate: r, Use: 3})
	}
	if FitUse(flat).OK {
		t.Error("a flat use fitted a slope")
	}
}

// A row's knee is the rate at its onset, of the onset's source; the shared
// knee leaves a lower bound out, and AtLeastOf names it.
func TestKneeOfResources_LowerBoundNeverSetsTheKnee(t *testing.T) {
	fit := UseFit{Base: 1, PerRate: 1, OK: true, Points: 10}
	cpu := NewResourceRow(ComponentEngine, BoundCPU, "cores", 3, Limit{By: BoundCPU, Value: 10, Source: LimitStated},
		Limit{By: BoundCPU, Value: 6, Source: LimitLowerBound}, fit, "")
	if cpu.Knee.Value != 5 || cpu.Knee.Source != LimitLowerBound || cpu.Utilization != 0.3 || cpu.Headroom != 0.5 {
		t.Fatalf("row %+v", cpu)
	}
	compute := Limit{By: BoundBandTop, Value: 8, Source: LimitDerived}
	k := KneeOfResources([]ResourceRow{cpu}, compute)
	if k.By != BoundBandTop || k.Value != 8 {
		t.Errorf("knee %+v, want the compute limit: a lower bound never sets it", k)
	}
	if a := AtLeastOf([]ResourceRow{cpu}, compute); !a.OK || a.By != BoundCPU || a.Value != 5 {
		t.Errorf("at least %+v, want cpu at 5", a)
	}
	cpu.Knee.Source = LimitMeasured
	if k := KneeOfResources([]ResourceRow{cpu}, compute); k.By != BoundCPU || k.Value != 5 {
		t.Errorf("a measured onset under compute sets the knee: %+v", k)
	}
}

// A pod resource whose firm knee is under the slots' knee sets the decode
// knee and names it, in the answer and in a refusal past it; a lower bound
// under it moves nothing.
func TestDecodeKnee_HeldToAResourceRow(t *testing.T) {
	d := olsSweep()
	base := KneeRate(d).(Answer)
	n := float64(d.Replicas)
	cpu := ResourceModel{Component: ComponentEngine, Resource: BoundCPU, Unit: "cores",
		Full:  Limit{By: BoundCPU, Value: 32, Source: LimitStated},
		Onset: Limit{By: BoundCPU, Value: 0.5 * base.Value / n, Source: LimitMeasured},
		Fit:   UseFit{Base: 0, PerRate: 1, OK: true, Points: 20}}
	d.Resources = []ResourceModel{cpu}
	got, ok := KneeRate(d).(Answer)
	if !ok {
		t.Fatal("refused")
	}
	if math.Abs(got.Value-0.5*base.Value) > 1e-9*base.Value || len(got.Basis.BoundBy) != 1 || got.Basis.BoundBy[0] != BoundCPU {
		t.Errorf("knee %g by %v, want %g by cpu", got.Value, got.Basis.BoundBy, 0.5*base.Value)
	}
	u, ok := FillAtRate(d, 0.75*base.Value).(Unanswerable)
	if !ok || u.Reason != Saturated || !strings.Contains(u.Detail, "bound by cpu") {
		t.Errorf("past the cpu knee: %+v, want Saturated naming cpu", u)
	}
	cpu.Onset.Source = LimitLowerBound
	d.Resources = []ResourceModel{cpu}
	if got := KneeRate(d).(Answer); got.Value != base.Value {
		t.Errorf("a lower-bound row moved the knee to %g from %g", got.Value, base.Value)
	}
}

// A cost read flat at low use and risen only far above it, nothing read
// between, does not locate its onset: not reached, at least the most use
// read flat (issue 655). Within OnsetMaxGap it is located as before.
func TestOnsetOf_ARiseAcrossAGapIsNotLocated(t *testing.T) {
	var pts []UsePoint
	for u := 1.0; u <= 14; u++ {
		pts = append(pts, UsePoint{Use: u, Cost: 1})
	}
	gap := slices.Concat(pts, []UsePoint{{Use: 500, Cost: 10}, {Use: 501, Cost: 10}, {Use: 502, Cost: 10}})
	o := OnsetOf(gap)
	if o.Reached || o.Value != 14 || !o.Seen {
		t.Errorf("across a gap: %+v, want not reached, at least 14", o)
	}
	if l := o.Limit(BoundKVTransfer); l.Source != LimitLowerBound || l.Value != 14 {
		t.Errorf("an onset not located is a lower bound at the most read flat: %+v", l)
	}
	near := slices.Concat(pts, []UsePoint{{Use: 15, Cost: 10}, {Use: 16, Cost: 10}, {Use: 17, Cost: 10}})
	if n := OnsetOf(near); !n.Reached || n.Value < 13 || n.Value > 15 {
		t.Errorf("no gap: %+v, want reached at 13 to 15", n)
	}
}
