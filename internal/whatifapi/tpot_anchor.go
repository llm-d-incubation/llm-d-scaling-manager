package whatifapi

import (
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// measuredTPOT is the TPOT the router measured over a bucket at the TPOT
// target's statistic, seconds, read off the bucket's last cycle as
// measuredTTFT reads its TTFT (routerTPOT). Nil with no TPOT target or no
// router latency on that cycle.
func (q *dayQuestion) measuredTPOT(last time.Time, lat map[time.Time]LatencySample) *float64 {
	if q.sc.TPOT == nil || !(q.sc.TPOT.Target > 0) {
		return nil
	}
	l, ok := lat[last]
	if !ok || l.Router == nil {
		return nil
	}
	return routerTPOT(l, q.k.TPOTPercentile)
}

// routerTPOT is the router's TPOT over l's window at the statistic q, as a
// backtest scores it (measuredOf): the mean as measured, a percentile read
// off the router's histogram with the engines' beside it. Nil for a
// statistic a backtest does not score, too few requests for it
// (minRequestsFor), a percentile its bucket is too wide to place, or no
// positive, finite figure.
func routerTPOT(l LatencySample, q float64) *float64 {
	i := slices.Index(backtestStats, q)
	if i < 0 || l.Router == nil {
		return nil
	}
	window := measureWindowOf(l, MeasuredRouter)
	m := measuredOf(l, MeasuredRouter, window, false)
	n := m.tpotRequests
	if q == 0 {
		n = l.Router.TPOTCountRate * window
	}
	v := m.tpot[i]
	if v == nil || !whatif.Finite(*v) || !(*v > 0) || m.tpotBucket[i] != nil || n < minRequestsFor(q) {
		return nil
	}
	return v
}

// bucketTPOTScale is decode's TPOT scale over a bucket of samples
// (Knobs.TPOTScale): measured, the TPOT the router measured over it, over
// the model's own TPOT at the decode fleet that ran in it (actualOf), at
// k's shape and statistic and the bucket's mean rate, priced as the
// bucket's decode limit prices each count (dayQuestion.decodeLimit). A
// bucket of the past is sized against what was measured in it: priced at
// its own fleet, decode's TPOT is the one measured there, and at another
// count it moves as the model moves it. 0 with no measurement, no rate, no
// decode replica, or no TPOT the model prices there.
func (q *dayQuestion) bucketTPOTScale(samples []SeriesSample, measured *float64, rate float64, k Knobs, models *experimentalModels) float64 {
	if measured == nil || !(rate > 0) {
		return 0
	}
	had := actualOf(samples)
	if had.Decode < 1 {
		return 0
	}
	at := k
	at.Prefill, at.Decode, at.TTFTAnchor, at.TPOTScale = 1, had.Decode, nil, 0
	fl, err := q.e.pricer.Fleet(at)
	if err != nil {
		return 0
	}
	mean, pct := models.fleet(fl, at).TPOTAt(rate)
	r := mean
	if at.TPOTPercentile != 0 {
		r = pct
	}
	a, ok := r.(whatif.Answer)
	if !ok || !(a.Value > 0) || !whatif.Finite(a.Value) {
		return 0
	}
	return *measured / a.Value
}
