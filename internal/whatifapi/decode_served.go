package whatifapi

import (
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The share of the arrivals a bucket's decode rows must have served for
// the rate to count as served stably (bucketServedRate): servedShareMin of
// them over the bucket (its mean engine rate over its mean arrival rate),
// and servedShareCycleMin at every cycle. The engines' rate and the
// arrivals' are read over different windows, so one cycle reads a few
// percent either side of the other where every request is served: a lab
// window with the router holding 0 to 10 requests, every request at its
// TPOT target, read 0.97 at two cycles. The bucket's mean is what a
// backlog moves; a cycle far under it is one the engines fell behind in.
const (
	servedShareMin      = 0.98
	servedShareCycleMin = 0.90
)

// A router queue a bucket served stably beside (routerQueueStable): it
// held at most routerQueueStableMax requests at any cycle, and the mean of
// its last third of cycles is at most routerQueueRiseMax over the mean of
// its first third.
const (
	routerQueueStableMax = 20
	routerQueueRiseMax   = 2.0
)

// bucketServedRate is the decode rate the fleet that ran in a bucket served
// stably (Knobs.DecodeServed): its decode count and the least rate any of
// its cycles read arriving. Stably is every cycle at one decode count, all
// of it serving, with the router's queue small and not growing
// (routerQueueStable), the decode rows serving at least servedShareMin of
// the arrivals over the bucket and servedShareCycleMin at every cycle, and
// preempting no sequence (a measured zero: rows that publish no
// preemptions count as unknown, not as none), and the TPOT the router
// measured over the bucket within the TPOT
// target, at the target's statistic or the mean times the router's own R_q
// where the percentile fell back to the mean.
//
// The decode knee is the rate at which the replicas saturate, so it is never
// under a rate they were measured to carry. A lab fleet's line read the
// knee at the count that ran at 5.95 r/s where it served 7-8, and 4.75
// where it served 5.8-6.4: every prefill count priced against that knee
// read Saturated, and the bucket was refused. Held to the served rate
// (whatif.Decode.Served), the knee at that count is at least it.
//
// The zero ServedRate with no TPOT target, no TPOT measured, or any cycle
// that does not meet those.
func (q *dayQuestion) bucketServedRate(samples []SeriesSample, measured *tpotMeasured) whatif.ServedRate {
	if len(samples) == 0 || measured == nil || q.sc.TPOT == nil || !(q.sc.TPOT.Target > 0) {
		return whatif.ServedRate{}
	}
	tpot := measured.seconds
	if measured.statistic != q.k.TPOTPercentile {
		if !(measured.ratio >= 1) {
			return whatif.ServedRate{}
		}
		tpot *= measured.ratio
	}
	if !(tpot > 0) || tpot > q.sc.TPOT.Target {
		return whatif.ServedRate{}
	}
	n, least := samples[0].Decode, math.Inf(1)
	arrived, served := 0.0, 0.0
	for _, x := range samples {
		if x.Decode != n || n < 1 || x.DecodeNotServing != 0 || !x.RateKnown || !(x.Rate > 0) ||
			!whatif.Finite(x.Rate) || !whatif.Finite(x.EngineRate) || !(x.EngineRate >= servedShareCycleMin*x.Rate) ||
			!x.DecodePreemptionKnown || x.DecodePreemptionRate != 0 {
			return whatif.ServedRate{}
		}
		least = min(least, x.Rate)
		arrived += x.Rate
		served += x.EngineRate
	}
	if !(served >= servedShareMin*arrived) || !routerQueueStable(samples) {
		return whatif.ServedRate{}
	}
	return whatif.ServedRate{Replicas: n, Rate: least}
}

// routerQueueStable reports whether the router's queue over samples, a
// bucket's cycles, is small and does not grow: at most routerQueueStableMax
// requests at every cycle, and its last third's mean at most
// routerQueueRiseMax over its first third's. A queue that small and flat
// is the flow control's own hold, served as fast as it fills: the arrivals
// reach the engines at their rate. One that grows is arrivals running
// ahead of what the engines complete. A lab fleet held 2 to 17 requests in
// the router at a steady 7-8 r/s, every request served at its TPOT target.
func routerQueueStable(samples []SeriesSample) bool {
	for _, x := range samples {
		if x.RouterQueue > routerQueueStableMax {
			return false
		}
	}
	third := len(samples) / 3
	if third < 1 {
		return true
	}
	mean := func(xs []SeriesSample) float64 {
		sum := 0.0
		for _, x := range xs {
			sum += float64(x.RouterQueue)
		}
		return sum / float64(len(xs))
	}
	return mean(samples[len(samples)-third:]) <= mean(samples[:third])+routerQueueRiseMax
}
