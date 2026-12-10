package whatifapi

import (
	"math"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// tpotMeasured is a TPOT the router measured over a bucket: seconds, at
// statistic (0 the mean, else a percentile in (0, 1)).
type tpotMeasured struct {
	seconds, statistic float64
}

// measuredTPOT is the TPOT the router measured over a bucket of samples,
// read off its last cycle as measuredTTFT reads its TTFT (routerTPOT): at
// the TPOT target's statistic where the router places it, else at its mean.
// A scale is a property of decode's steps, not of a statistic, and a mean
// is placed by the router's sum and count where a percentile's histogram
// bucket may be too wide to place it (a live P/D fleet's p90 fell in the
// router's 10-15 ms bucket at every cycle).
//
// The router reads over its own window, which need not be the bucket's
// load: on a staircase's last bucket the load fell to 8.6 r/s while the
// window still held the requests of the load before it, 32.3 a second
// where no cycle of the bucket read more than 24.6, and its 20.8 ms TPOT,
// set against the model's 2.7 ms at 8.6 r/s, held decode to 7.8 times its
// steps. So a measurement counts only where the requests the router
// measured a second are no more than the most any of the bucket's cycles
// read arriving: more completed than arrived is a backlog of an earlier
// load draining. Fewer is no sign of one: not every request reports a TPOT
// (on a live P/D fleet the router counted 0.7 to 0.9 of the arrivals).
// Nil with no TPOT target, no router latency on that cycle, a window
// draining another load, or no figure measured.
func (q *dayQuestion) measuredTPOT(samples []SeriesSample, lat map[time.Time]LatencySample) *tpotMeasured {
	if q.sc.TPOT == nil || !(q.sc.TPOT.Target > 0) || len(samples) == 0 {
		return nil
	}
	l, ok := lat[samples[len(samples)-1].At]
	if !ok || l.Router == nil {
		return nil
	}
	hi := math.Inf(-1)
	for _, x := range samples {
		hi = max(hi, x.Rate)
	}
	if !(l.Router.TPOTCountRate <= hi) {
		return nil
	}
	stat := q.k.TPOTPercentile
	v := routerTPOT(l, stat)
	if v == nil && stat != 0 {
		stat = 0
		v = routerTPOT(l, stat)
	}
	if v == nil {
		return nil
	}
	return &tpotMeasured{seconds: *v, statistic: stat}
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
// k's shape, the measurement's statistic and the bucket's mean rate, priced as the
// bucket's decode limit prices each count (dayQuestion.decodeLimit). A
// bucket of the past is sized against what was measured in it: priced at
// its own fleet, decode's TPOT is the one measured there, and at another
// count it moves as the model moves it. 0 with no measurement, no rate, no
// decode replica, or no TPOT the model prices there.
func (q *dayQuestion) bucketTPOTScale(samples []SeriesSample, measured *tpotMeasured, rate float64, k Knobs, models *experimentalModels) float64 {
	if measured == nil || !(rate > 0) {
		return 0
	}
	had := actualOf(samples)
	if had.Decode < 1 {
		return 0
	}
	at := k
	at.Prefill, at.Decode, at.TTFTAnchor, at.TPOTScale = 1, had.Decode, nil, 0
	at.TPOTPercentile = measured.statistic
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
	return measured.seconds / a.Value
}
