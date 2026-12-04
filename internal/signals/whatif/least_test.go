package whatif

import (
	"math"
	"slices"
	"testing"
)

// The lowest limit wins, whatever order the limits come in, and the runner-up
// is the next one up.
func TestLeastOf_LowestWinsAndNamesTheRunnerUp(t *testing.T) {
	a := Limit{By: "a", Value: 3, Source: LimitStated}
	b := Limit{By: "b", Value: 2, Source: LimitDerived}
	c := Limit{By: "c", Value: 5, Source: LimitMeasured}
	for _, order := range [][]Limit{{a, b, c}, {c, b, a}, {b, c, a}} {
		m := LeastOf(order...)
		if !m.OK || m.By != "b" || m.Value != 2 || m.Source != LimitDerived {
			t.Fatalf("%v: winner %+v, want b at 2", order, m)
		}
		if !slices.Equal(m.BoundBy, []Bound{"b"}) {
			t.Errorf("%v: bound by %v, want [b]", order, m.BoundBy)
		}
		if m.RunnerUp == nil || m.RunnerUp.By != "a" {
			t.Errorf("%v: runner-up %+v, want a", order, m.RunnerUp)
		}
		if m.RunnerUpOverlaps {
			t.Errorf("%v: point limits 2 and 3 overlap", order)
		}
	}
}

// An exact tie goes to the limit given first, and every tied limit is named,
// in the order given; the runner-up is the next distinct value, not a tied one.
func TestLeastOf_TieGoesToTheFirstAndNamesEvery(t *testing.T) {
	m := LeastOf(Limit{By: "cap", Value: 64}, Limit{By: "top", Value: 64}, Limit{By: "far", Value: 70})
	if m.By != "cap" {
		t.Errorf("tie won by %q, want the first given, cap", m.By)
	}
	if !slices.Equal(m.BoundBy, []Bound{"cap", "top"}) {
		t.Errorf("bound by %v, want [cap top]", m.BoundBy)
	}
	if m.RunnerUp == nil || m.RunnerUp.By != "far" {
		t.Errorf("runner-up %+v, want far, not the tied top", m.RunnerUp)
	}
	if r := LeastOf(Limit{By: "top", Value: 64}, Limit{By: "cap", Value: 64}); r.By != "top" {
		t.Errorf("reversed: tie won by %q, want top", r.By)
	}
	// Every limit tied: no runner-up.
	if r := LeastOf(Limit{By: "x", Value: 1}, Limit{By: "y", Value: 1}); r.RunnerUp != nil {
		t.Errorf("all tied: runner-up %+v, want none", r.RunnerUp)
	}
}

// A resource with no reading is dropped and named, never read as a zero
// limit; a zero is a reading like any other.
func TestLeastOf_MissingIsDroppedNotZero(t *testing.T) {
	m := LeastOf(NotSeen("tier"), Limit{By: "kv", Value: 4}, NotSeen("link"))
	if !m.OK || m.By != "kv" || m.Value != 4 {
		t.Fatalf("winner %+v, want kv at 4: a missing limit must not win as 0", m)
	}
	if !slices.Equal(m.NotSeen, []Bound{"tier", "link"}) {
		t.Errorf("not seen %v, want [tier link]", m.NotSeen)
	}
	if m.Band.Lo != 4 || m.Band.Hi != 4 {
		t.Errorf("band [%g, %g], want [4, 4]: a missing limit must not reach it", m.Band.Lo, m.Band.Hi)
	}
	if z := LeastOf(Limit{By: "zero", Value: 0}, Limit{By: "kv", Value: 4}); z.By != "zero" || z.Value != 0 {
		t.Errorf("a stated zero %+v, want it to win", z)
	}
	none := LeastOf(NotSeen("a"), NotSeen("b"))
	if none.OK || none.By != "" || none.Value != 0 || len(none.BoundBy) != 0 {
		t.Errorf("no reading at all: %+v, want not OK and zero", none)
	}
	if empty := LeastOf(); empty.OK {
		t.Errorf("no limits: %+v, want not OK", empty)
	}
}

// The minimum's band is the lowest low and the lowest high; a lower bound with
// no band is one-sided, and a limit whose band reaches the winner's is flagged.
func TestLeastOf_BandOfTheMinimum(t *testing.T) {
	m := LeastOf(
		Limit{By: "kv", Value: 3, Band: &Interval{Lo: 2.5, Hi: 3.6}},
		Limit{By: "compute", Value: 3.4, Band: &Interval{Lo: 2, Hi: 4}},
	)
	if m.By != "kv" || m.Band.Lo != 2 || m.Band.Hi != 3.6 {
		t.Errorf("winner %q band [%g, %g], want kv [2, 3.6]", m.By, m.Band.Lo, m.Band.Hi)
	}
	if m.RunnerUp == nil || m.RunnerUp.By != "compute" || !m.RunnerUpOverlaps {
		t.Errorf("runner-up %+v overlaps %v, want compute, overlapping", m.RunnerUp, m.RunnerUpOverlaps)
	}

	lb := LeastOf(Limit{By: "link", Value: 2, Source: LimitLowerBound}, Limit{By: "kv", Value: 5})
	if lb.Band.Lo != 2 || lb.Band.Hi != 5 {
		t.Errorf("lower bound band [%g, %g], want [2, 5]: open above, closed by kv", lb.Band.Lo, lb.Band.Hi)
	}
	if !lb.RunnerUpOverlaps {
		t.Error("a one-sided lower bound reaches every limit above it")
	}
	alone := LeastOf(Limit{By: "link", Value: 2, Source: LimitLowerBound})
	if alone.Band.Lo != 2 || !math.IsInf(alone.Band.Hi, 1) {
		t.Errorf("a lone lower bound's band [%g, %g], want [2, +Inf)", alone.Band.Lo, alone.Band.Hi)
	}
}

// A lower bound wins only where it is lower than every other limit, and is
// then flagged "at least"; the controller's floor never reads one.
func TestLeastOf_LowerBound(t *testing.T) {
	above := LeastOf(Limit{By: "kv", Value: 3, Source: LimitStated}, Limit{By: "link", Value: 4, Source: LimitLowerBound})
	if above.By != "kv" || above.AtLeast {
		t.Errorf("lower bound above kv: %+v, want kv, not at least", above)
	}
	below := LeastOf(Limit{By: "kv", Value: 3, Source: LimitStated}, Limit{By: "link", Value: 2, Source: LimitLowerBound})
	if below.By != "link" || !below.AtLeast {
		t.Errorf("lower bound under kv: %+v, want link, at least", below)
	}
	floor := FloorOf(Limit{By: "kv", Value: 3, Source: LimitStated}, Limit{By: "link", Value: 2, Source: LimitLowerBound})
	if !floor.OK || floor.By != "kv" || floor.AtLeast {
		t.Errorf("floor %+v, want kv: a lower bound never floors", floor)
	}
	if only := FloorOf(Limit{By: "link", Value: 2, Source: LimitLowerBound}); only.OK {
		t.Errorf("floor over a lone lower bound %+v, want none", only)
	}
	if m := FloorOf(Limit{By: "mu", Value: 1, Source: LimitMeasured}, NotSeen("tier")); m.By != "mu" || !slices.Equal(m.NotSeen, []Bound{"tier"}) {
		t.Errorf("floor %+v, want mu with tier not seen", m)
	}
}

// slotLimits is full()'s minimum as it was written before LeastOf: the band
// top's sequences, replaced by the batch cap where the cap is at or under
// them. Every cap from under to over the band top, the tie included, gives
// the same slots and the same bound.
func TestSlotLimits_IsTheMinimumItReplaced(t *testing.T) {
	d := olsSweep()
	top := math.Floor(d.Band.Hi * d.CapacityTokens / d.KVPerRequest)
	ties := 0
	for cp := int64(1); cp <= int64(top)+8; cp++ {
		d.ReplicaCap = cp
		slots, by := top, BoundBandTop
		if c := float64(cp); c <= slots {
			slots, by = c, BoundBatchCap
		}
		p := d.full()
		if p.slots != slots || p.by != by {
			t.Fatalf("cap %d: full() %g by %s, the old minimum %g by %s", cp, p.slots, p.by, slots, by)
		}
		if float64(cp) == top {
			ties++
		}
	}
	if ties != 1 {
		t.Fatalf("the grid crossed the tie %d times, want once", ties)
	}
}

// The operating-point cap: under the rate it sets the rate and is named
// alone; at a headroom of 1 it is not seen, and the target or the knee sets
// the rate.
func TestRateForTPOT_OperatingPointThroughLeastOf(t *testing.T) {
	d := olsSweep()
	capped, ok := RateForTPOT(d, RateQuery{Target: TPOTTarget{Seconds: 0.004}, Headroom: 0.85}).(Answer)
	if !ok {
		t.Fatal("refused")
	}
	if !slices.Equal(capped.Basis.BoundBy, []Bound{BoundOperatingPoint}) || capped.Value != 0.85*capped.Basis.KneeRate {
		t.Errorf("capped: %g by %v, want 0.85 x knee %g by the cap alone", capped.Value, capped.Basis.BoundBy, capped.Basis.KneeRate)
	}
	free, ok := RateForTPOT(d, RateQuery{Target: TPOTTarget{Seconds: 0.003}, Headroom: 1}).(Answer)
	if !ok {
		t.Fatal("refused")
	}
	if slices.Contains(free.Basis.BoundBy, BoundOperatingPoint) {
		t.Errorf("headroom 1 named the cap: %v", free.Basis.BoundBy)
	}
}
