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
	if !(l.Router.TPOTCountRate <= peakRate(samples)) {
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

// peakRate is the most any of samples read arriving a second, -Inf with
// none.
func peakRate(samples []SeriesSample) float64 {
	hi := math.Inf(-1)
	for _, x := range samples {
		hi = max(hi, x.Rate)
	}
	return hi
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
// (Knobs.TPOTScale): the scale at which the model's TPOT at the decode
// fleet that ran in it (actualOf), at k's shape, the measurement's
// statistic and the bucket's mean rate, priced as the bucket's decode limit
// prices each count (dayQuestion.decodeLimit), is the TPOT the router
// measured over it. A bucket of the past is sized against what was
// measured in it: priced at its own fleet, decode's TPOT is the one
// measured there, and at another count it moves as the model moves it.
//
// The scale is solved for, not read off as measured over modelled: steps
// s times as long hold more sequences at a rate, so the TPOT rises more
// than s times, the more so near the knee. 3 decode pods measured 5.4 ms
// at 8.3 r/s where the model read 4.6; scaled by their ratio, 1.17, the
// model read 7.8 ms at those pods.
//
// A scale is of decode's steps, so it is read only where the fleet that ran
// was priced as taking steps, under its decode knee, before the scale and
// after it (underKnee). Past the knee a fleet queues, and the TPOT measured
// is its backlog's: on a staircase 2 decode pods at 41 r/s, past their
// 40.7 r/s knee, measured 32 ms, and 40 ms in the next bucket draining it;
// held to those, decode's steps read 2.2 and 9.2 times as long at every
// count, and the plan asked 6 and 23 decode pods where 3 meet the target
// under the knee. A scale that puts the load it was read at past the knee
// it scales contradicts its own measurement, which that fleet served at
// that TPOT: 3 decode pods measured 19.5 ms at 7.4 r/s while draining an
// overload, and a scale of 5 cut their knee to 2.3 r/s and asked 15.
//
// 0 with no measurement, no rate, no decode replica, no TPOT the model
// prices there, a fleet at or past its knee unscaled, or no scale under
// the knee that prices the measured TPOT.
func (q *dayQuestion) bucketTPOTScale(samples []SeriesSample, measured *tpotMeasured, rate float64, k Knobs, models *experimentalModels) float64 {
	if measured == nil || !(rate > 0) || !(measured.seconds > 0) {
		return 0
	}
	had := actualOf(samples)
	if had.Decode < 1 {
		return 0
	}
	at := k
	at.Prefill, at.Decode, at.TTFTAnchor = 1, had.Decode, nil
	at.TPOTPercentile = measured.statistic
	peak := peakRate(samples)
	// tpot is the model's TPOT at the fleet that ran with its steps s
	// times as long; +Inf where that fleet is at or past its knee, false
	// where the model prices none.
	tpot := func(s float64) (float64, bool) {
		at.TPOTScale = 0
		if s != 1 {
			at.TPOTScale = s
		}
		fl, err := q.e.pricer.Fleet(at)
		if err != nil {
			return 0, false
		}
		fl = models.fleet(fl, at)
		if !underKnee(fl, peak) {
			return math.Inf(1), true
		}
		mean, pct := fl.TPOTAt(rate)
		r := mean
		if at.TPOTPercentile != 0 {
			r = pct
		}
		a, ok := r.(whatif.Answer)
		if !ok || !(a.Value > 0) || !whatif.Finite(a.Value) {
			return 0, false
		}
		return a.Value, true
	}
	v, ok := tpot(1)
	if !ok || math.IsInf(v, 1) {
		return 0
	}
	met := func(v float64) bool { return math.Abs(v/measured.seconds-1) <= tpotScaleTolerance }
	if met(v) {
		return 1
	}
	// The TPOT rises with s at least as fast as the steps: the scale lies
	// between 1 and the ratio, the ratio itself where the fill does not
	// move. Else bisect log s until the model prices the measurement.
	ratio := measured.seconds / v
	vr, ok := tpot(ratio)
	switch {
	case !ok:
		return 0
	case met(vr):
		return ratio
	}
	lo, hi := 0.0, math.Log(ratio)
	for range tpotScaleSteps {
		s := math.Exp((lo + hi) / 2)
		v, ok := tpot(s)
		switch {
		case !ok:
			return 0
		case met(v):
			return s
		case (v > measured.seconds) == (hi > 0):
			hi = (lo + hi) / 2
		default:
			lo = (lo + hi) / 2
		}
	}
	return 0
}

// The scale's solve: within 1% of the measured TPOT, in at most 16
// bisections of log s.
const (
	tpotScaleTolerance = 0.01
	tpotScaleSteps     = 16
)

// underKnee says fl's decode knee lies above rate: where the knee is not
// priced, nothing says the fleet queued, and it holds.
func underKnee(fl Fleet, rate float64) bool {
	knee, ok := valueOf(fl.DecodeKnee())
	return !ok || rate < knee
}
