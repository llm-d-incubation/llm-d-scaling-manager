package whatifapi

import (
	"math"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// tpotMeasured is a TPOT the router measured over a bucket: seconds, at
// statistic (0 the mean, else a percentile in (0, 1)), and ratio, R_q as
// the router measured it there where the percentile asked fell back to the
// mean (routerTPOTRatio), 0 where none was read, and lower, the least R_q its histogram
// allows there (routerTPOTRatioLower), 0 where none was read.
type tpotMeasured struct {
	seconds, statistic, ratio, lower float64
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
	ratio, lower := 0.0, 0.0
	if v == nil && stat != 0 {
		ratio = routerTPOTRatio(l, stat)
		if ratio > 0 {
			lower = routerTPOTRatioLower(l, stat)
		}
		stat = 0
		v = routerTPOT(l, stat)
	}
	if v == nil {
		return nil
	}
	return &tpotMeasured{seconds: *v, statistic: stat, ratio: ratio, lower: lower}
}

// routerTPOTRatioLower is the least R_q at the percentile q the router's
// histogram allows over l's window: the lower edge of the bucket too wide
// to place the quantile (routerTPOT), over the router's mean. The ratio
// routerTPOTRatio reads inside that bucket is an estimate, not a
// measurement: a live P/D fleet's p90 fell in the 10-15 ms bucket, and a
// 12 ms p90 target read "not reachable" against a floor of 12.7-12.9 ms
// priced at that estimate. 0 where the bucket is fine enough to place the
// quantile, or no mean was read.
func routerTPOTRatioLower(l LatencySample, q float64) float64 {
	i := slices.Index(backtestStats, q)
	if i <= 0 || l.Router == nil {
		return 0
	}
	m := measuredOf(l, MeasuredRouter, measureWindowOf(l, MeasuredRouter), false)
	b, mean := m.tpotBucket[i], m.tpot[0]
	if b == nil || mean == nil || !(*mean > 0) || !(b.Lo >= 0) {
		return 0
	}
	r := b.Lo / *mean
	if !whatif.Finite(r) {
		return 0
	}
	return r
}

// routerTPOTRatio is R_q at the percentile q as the router measured it over
// l's window: its q-quantile, read inside the histogram's bucket as a
// backtest reads it (measuredOf), over its mean. Where the bucket is too
// wide to place the quantile (routerTPOT), the ratio the planner learns
// over the window reads it at the bucket's edge: a live P/D fleet's p90
// fell in the router's 10-15 ms bucket at every cycle, and R_q read 1.43
// where the router's own p90 over its mean was 1.10, so no decode count
// met the p90 the fleet measured at the 11 pods it ran. Held to the
// router's ratio at the fleet that ran, decode's p90 there is the one
// measured. 0 with too few requests for q (minRequestsFor), no mean, a
// quantile above the histogram's top, or a ratio under 1 (R_q is at least
// 1: whatif.TPOTTarget).
func routerTPOTRatio(l LatencySample, q float64) float64 {
	i := slices.Index(backtestStats, q)
	if i <= 0 || l.Router == nil {
		return 0
	}
	m := measuredOf(l, MeasuredRouter, measureWindowOf(l, MeasuredRouter), false)
	p, mean := m.tpot[i], m.tpot[0]
	if p == nil || mean == nil || !(*mean > 0) || m.tpotRequests < minRequestsFor(q) {
		return 0
	}
	r := *p / *mean
	if !whatif.Finite(r) || !(r >= 1) {
		return 0
	}
	return r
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
// after it (underKneePoint). Past the knee a fleet queues, and the TPOT measured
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
// the knee that prices the measured TPOT (within 1%, or at most 10% above
// it at the upper side of a jump the model takes across it).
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
		if !underKneePoint(fl, peak) {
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
	// above is the scale whose TPOT, the nearest above the measured one,
	// the bisection has priced, and upper is that TPOT: where the model's TPOT
	// jumps across the measurement as the scale moves (the floor by count
	// taking over from the line), no scale prices it within 1%, and the
	// scale at the jump's upper side holds decode to a TPOT no lower than
	// measured. A live P/D bucket measured 10.13 ms where its model jumped
	// from 9.83 to 10.32 ms at a scale of 0.9904: unscaled, its p90 kept the
	// R_q read at a coarse bucket's edge, and no decode count met the p90
	// measured at the 11 pods that ran.
	above, upper := 0.0, math.Inf(1)
	if vr > measured.seconds && whatif.Finite(vr) {
		above, upper = ratio, vr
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
		case v > measured.seconds && v < upper:
			above, upper = s, v
		}
		if (v > measured.seconds) == (hi > 0) {
			hi = (lo + hi) / 2
		} else {
			lo = (lo + hi) / 2
		}
	}
	if above > 0 && upper <= measured.seconds*(1+tpotScaleGap) {
		return above
	}
	return 0
}

// The scale's solve: within 1% of the measured TPOT, in at most 16
// bisections of log s.
const (
	tpotScaleTolerance = 0.01
	tpotScaleSteps     = 16
	// tpotScaleGap is the most the TPOT at a jump's upper side may read
	// over the measured one for its scale to hold decode (bucketTPOTScale).
	tpotScaleGap = 0.10
)

// underKneePoint says fl's decode knee's point lies above rate: whether a
// fleet that ran at rate queued, which gates a measured TPOT, not a count.
// A refused knee says nothing queued; one answered in place of a refusal
// reads its value, 0, so the TPOT stands unscaled. It reads the point, not
// the edge (underHeldKnee): at the edge a fleet under its knee reads as
// queued, and the scales cut ask fewer decode pods.
func underKneePoint(fl Fleet, rate float64) bool {
	knee, ok := valueOf(fl.DecodeKnee())
	return !ok || rate < knee
}
