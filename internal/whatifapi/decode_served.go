package whatifapi

import (
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// servedShareMin is the least share of the arrivals a bucket's decode rows
// must have served, every cycle, for the rate to count as served stably
// (bucketServedRate).
const servedShareMin = 0.98

// bucketServedRate is the decode rate the fleet that ran in a bucket served
// stably (Knobs.DecodeServed): its decode count and the least rate any of
// its cycles read arriving. Stably is every cycle at one decode count, all
// of it serving, with the router queueing nothing, the decode rows serving
// at least servedShareMin of the arrivals and preempting no sequence (a
// measured zero: rows that publish no preemptions count as unknown, not as
// none), and the TPOT the router measured over the bucket within the TPOT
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
	for _, x := range samples {
		if x.Decode != n || n < 1 || x.DecodeNotServing != 0 || x.RouterQueued || !x.RateKnown || !(x.Rate > 0) ||
			!whatif.Finite(x.Rate) || !(x.EngineRate >= servedShareMin*x.Rate) ||
			!x.DecodePreemptionKnown || x.DecodePreemptionRate != 0 {
			return whatif.ServedRate{}
		}
		least = min(least, x.Rate)
	}
	return whatif.ServedRate{Replicas: n, Rate: least}
}
