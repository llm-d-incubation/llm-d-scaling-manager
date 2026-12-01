package fleet

import (
	"math"
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/shape"
)

// The spread of output lengths behind the KV a resident request holds
// (issues ev-shindin/llm-scaling-manager#276, ev-shindin/llm-scaling-manager#433), read one way for every analyzer: the saturation
// analyzer's fleet, the slo analyzer's fleet and the throughput analyzer's
// variant each pass the rows they price as include, and their own weights
// as opts.

// SquaredBoundRead reports whether a replica read a bound on E[O^2] at all: a
// positive, finite AvgOutputTokensSquared with its presence bit set. NaN fails
// the comparison; +Inf is refused by name, as Mean refuses it, so a row the
// mean of E[O^2] would drop is never counted as one that read it.
func SquaredBoundRead(rm domain.ReplicaMetrics) bool {
	return rm.AvgOutputTokensSquaredKnown && rm.AvgOutputTokensSquared > 0 &&
		!math.IsInf(rm.AvgOutputTokensSquared, 0)
}

// OutputMoments is E[O] and the bound on E[O^2] over the replicas include
// selects, both Mean with opts, so with one set of weights over one set of
// rows, and whether they make a reading: some row is selected, every selected
// row read the bound (SquaredBoundRead), and both means are positive.
//
// Every row, not most: a row with no bound (an engine that publishes no
// histogram, a relabelling that drops it) would otherwise count as a row
// whose requests are all one length, and the mix of the two is neither's
// spread.
func OutputMoments(replicas []domain.ReplicaMetrics, include func(domain.ReplicaMetrics) bool,
	opts ...Option) (mean, squared float64, ok bool) {
	if !slices.ContainsFunc(replicas, include) ||
		slices.ContainsFunc(replicas, func(rm domain.ReplicaMetrics) bool {
			return include(rm) && !SquaredBoundRead(rm)
		}) {
		return 0, 0, false
	}
	mean = Mean(replicas, func(rm domain.ReplicaMetrics) float64 { return rm.AvgOutputTokens }, include, opts...)
	squared = Mean(replicas, func(rm domain.ReplicaMetrics) float64 { return rm.AvgOutputTokensSquared }, include, opts...)
	if !(mean > 0) || !(squared > 0) {
		return 0, 0, false
	}
	return mean, squared, true
}

// OutputDispersion is D = E[O^2]/E[O]^2 over the replicas include selects
// (OutputMoments, shape.Dispersion), and whether it is a reading; 1 and false
// when it is not.
func OutputDispersion(replicas []domain.ReplicaMetrics, include func(domain.ReplicaMetrics) bool,
	opts ...Option) (float64, bool) {
	mean, squared, ok := OutputMoments(replicas, include, opts...)
	if !ok {
		return 1, false
	}
	return shape.Dispersion(mean, squared), true
}

// OutputCycle is one cycle's output moments as a pool of cycles reads them:
// Weight is the cycle's weight in the pool, Mean its E[O] and Squared its
// bound on E[O^2]. Which cycles are read is the pool's (OutputPool).
type OutputCycle struct {
	Weight, Mean, Squared float64
}

// read reports whether a pool reads c: its E[O^2] is positive, and, under
// EveryCycleRead, its E[O] is too. The zero pool asks nothing of E[O], as the
// planner's shapeOf never has: a cycle with a bound and no positive length is
// in its pool, and gives D 1 alone (shape.Dispersion).
func (c OutputCycle) read(everyCycleRead bool) bool {
	return c.Squared > 0 && (!everyCycleRead || c.Mean > 0)
}

// OutputPool is how cycles' moments are pooled into one D: the planner's
// measured shape (learnreplay's shapeOf, over its last cycles) and a backtest
// step's own D (whatifapi's outputDispersionOf, over the step), issue
// llm-d-incubation/llm-d-scaling-manager#169. Pooled, not the mean of each
// cycle's D: lengths that move from cycle to cycle are a spread the requests
// hold too. Each caller weighs its cycles its own way, as given in Weight.
//
// The zero pool is the planner's shape: a cycle not read is left out. The
// field is the backtest step's difference, kept as an option.
type OutputPool struct {
	// EveryCycleRead says one cycle not read leaves the pool unread, and a
	// cycle is read only with both moments positive: the backtest step's,
	// where a cycle that read an output length and no E[O^2] means the two
	// are not one reading of the same rows.
	EveryCycleRead bool
}

// Dispersion is D = (sum w E[O^2] / sum w) / (sum w E[O] / sum w)^2 over the
// read cycles (shape.Dispersion), and whether it is a reading: false when no
// read cycle carries weight, or, under EveryCycleRead, one cycle is not read.
func (p OutputPool) Dispersion(cycles []OutputCycle) (float64, bool) {
	var w, mean, squared float64
	for _, c := range cycles {
		if !c.read(p.EveryCycleRead) {
			if p.EveryCycleRead {
				return 0, false
			}
			continue
		}
		w += c.Weight
		mean += c.Weight * c.Mean
		squared += c.Weight * c.Squared
	}
	if !(w > 0) {
		return 0, false
	}
	return shape.Dispersion(mean/w, squared/w), true
}
