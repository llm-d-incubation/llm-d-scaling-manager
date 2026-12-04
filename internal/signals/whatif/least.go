package whatif

import (
	"math"
	"slices"
)

// The lowest of a replica's limits (docs/proposals/shared-knee.md, "The
// rule"). The planner's slots (batch cap against band top), its
// operating-point cap and its flow-control caps, and the controller's k1
// against k2, are each the lowest of a few limits; LeastOf is the one place
// that minimum is taken, so the two callers name the winner by one rule. It
// takes only the limits a caller already computes: it adds no resource.

// LimitSource is how a limit was found.
type LimitSource string

// The sources a limit can have.
const (
	// LimitMeasured is a limit read where the resource saturated.
	LimitMeasured LimitSource = "measured"
	// LimitStated is a limit the engine's own configuration fixes.
	LimitStated LimitSource = "stated"
	// LimitDerived is a limit priced from a model of the other learners.
	LimitDerived LimitSource = "derived"
	// LimitLowerBound is a limit never seen saturated: at least the most
	// that was carried.
	LimitLowerBound LimitSource = "lower-bound"
)

// Limit is one resource's limit on a rate or a capacity, in the caller's
// unit: every limit handed to one LeastOf is in the same one.
type Limit struct {
	// By names the resource.
	By Bound
	// Value is the limit. NaN is a resource with no reading: it is left out
	// of the minimum (Least.NotSeen), never read as a zero limit.
	Value float64
	// Source is how the limit was found; "" where the caller names none.
	Source LimitSource
	// Band is the limit's uncertainty, nil for none: then the band is the
	// value itself, or, for a lower bound, from the value up (one-sided).
	Band *Interval
}

// NotSeen is the limit by with no reading, which LeastOf leaves out.
func NotSeen(by Bound) Limit {
	return Limit{By: by, Value: math.NaN()}
}

// seen reports whether l has a reading.
func (l Limit) seen() bool {
	return !math.IsNaN(l.Value)
}

// band is l's band: Band where set, else Value to Value, and Value up for a
// lower bound, which says only "at least".
func (l Limit) band() (lo, hi float64) {
	switch {
	case l.Band != nil:
		return l.Band.Lo, l.Band.Hi
	case l.Source == LimitLowerBound:
		return l.Value, math.Inf(1)
	}
	return l.Value, l.Value
}

// Least is the lowest of a set of limits: the winning Limit, with what an
// operator needs to check it.
type Least struct {
	// Limit is the winner: the lowest value, and on an exact tie the one
	// given first, so a caller orders its limits by which names a tie.
	Limit
	// OK is false when no limit had a reading; Limit is then zero.
	OK bool
	// BoundBy is the winner's resource, then every other limit exactly
	// equal to it, in the order given: Basis.BoundBy's rule, "on a tie every
	// bound is named". A caller that names one bound reads Limit.By.
	BoundBy []Bound
	// Band is the minimum's band: the lowest low and the lowest high of the
	// limits' bands. Over a lower bound with no band of its own the high is
	// +Inf, unless another limit's high is lower.
	Band Interval
	// RunnerUp is the lowest limit above the winner, nil where every seen
	// limit tied it. RunnerUpOverlaps says its band reaches the winner's:
	// the bands do not tell the two apart.
	RunnerUp         *Limit
	RunnerUpOverlaps bool
	// AtLeast says the winner is a lower bound: lower than every measured,
	// stated or derived limit, so the minimum is "at least" this much.
	AtLeast bool
	// NotSeen names each limit given without a reading, in order.
	NotSeen []Bound
}

// LeastOf is the lowest of limits (docs/proposals/shared-knee.md, "The
// rule"). A limit with no reading (NaN) is dropped and named in NotSeen; an
// exact tie goes to the limit given first. A lower bound takes part like any
// other limit and wins only where it is lower than all of them; the result
// then says AtLeast.
func LeastOf(limits ...Limit) Least {
	var out Least
	best := -1
	for i, l := range limits {
		if !l.seen() {
			out.NotSeen = append(out.NotSeen, l.By)
			continue
		}
		if best < 0 || l.Value < limits[best].Value {
			best = i
		}
	}
	if best < 0 {
		return out
	}
	out.Limit, out.OK = limits[best], true
	out.AtLeast = out.Source == LimitLowerBound
	out.Band.Lo, out.Band.Hi = math.Inf(1), math.Inf(1)
	out.BoundBy = []Bound{out.By}
	for i, l := range limits {
		if !l.seen() {
			continue
		}
		lo, hi := l.band()
		out.Band.Lo, out.Band.Hi = min(out.Band.Lo, lo), min(out.Band.Hi, hi)
		switch {
		case i == best:
		case l.Value == out.Value:
			if !slices.Contains(out.BoundBy, l.By) {
				out.BoundBy = append(out.BoundBy, l.By)
			}
		case out.RunnerUp == nil || l.Value < out.RunnerUp.Value:
			r := l
			out.RunnerUp = &r
		}
	}
	if out.RunnerUp != nil {
		_, winnerHi := out.band()
		runnerLo, _ := out.RunnerUp.band()
		out.RunnerUpOverlaps = runnerLo <= winnerHi
	}
	return out
}

// FloorOf is the least of the limits a controller may floor its count on:
// LeastOf over every one but a lower bound (docs/proposals/shared-knee.md,
// "A lower bound read while unsaturated never floors the controller"). A
// window max over unsaturated readings is the most a replica ever carried,
// and flooring on it would ratchet the fleet up at every new high. Its OK is
// false where only lower bounds were seen. A bound read only while a replica
// queues (the prefill throughput bound) is a reading of saturation, and its
// caller passes it as measured.
func FloorOf(limits ...Limit) Least {
	firm := make([]Limit, 0, len(limits))
	for _, l := range limits {
		if l.Source != LimitLowerBound {
			firm = append(firm, l)
		}
	}
	return LeastOf(firm...)
}
