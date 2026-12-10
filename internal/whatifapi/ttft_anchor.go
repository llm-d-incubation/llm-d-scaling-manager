package whatifapi

import (
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// AnchorStep is the bucket a TTFT anchor is measured over: the Live tab's
// day-plan step, so the anchor is the bucket the panel reads its figures of
// now from.
const AnchorStep = 5 * time.Minute

// latestBucket is the window's latest complete bucket at AnchorStep
// (latestComplete), its mean rate and its shape as bucketShape reads it;
// false with no cycle, no rate or no shape in it.
func (e *inputsEntry) latestBucket() (b dayBucket, rate, prompt, output float64, ok bool) {
	if len(e.series) == 0 {
		return dayBucket{}, 0, 0, 0, false
	}
	buckets := bucketize(e.series, AnchorStep)
	b = buckets[latestComplete(buckets)]
	if len(b.samples) == 0 {
		return dayBucket{}, 0, 0, 0, false
	}
	rate = rateOf(b.samples).Mean
	p, o, _, shaped := bucketShape(b.samples)
	if !shaped || !(rate > 0) || !(p > 0) || !(o > 0) {
		return dayBucket{}, 0, 0, 0, false
	}
	return b, rate, p, o, true
}

// latestShape is k at the latest complete bucket's shape (Mix.Latest),
// read as a day plan reads that bucket's (readShape, withComputed); k as
// it is where the bucket has none.
func (e *inputsEntry) latestShape(k Knobs) Knobs {
	b, _, p, o, ok := e.latestBucket()
	if !ok {
		return k
	}
	return withComputed(readShape(k, p, o), b.samples)
}

// ttftAnchor is the TTFT the router measured at the window's operating
// point, its latest complete bucket (latestBucket), at the TTFT statistic
// q, against which the engine holds the TTFT fallback's band
// (Knobs.TTFTAnchor): the fleet that ran in the bucket (actualOf), its
// shape read as a day plan's bucket reads it (latestShape), its mean rate,
// and the statistic measured over its last cycle's window, as a day plan's
// bucket reads it (anchorSeconds). Nil with no TTFT target, no latency per
// cycle, no shape or rate in the bucket, or no statistic measured over
// enough requests.
func (e *inputsEntry) ttftAnchor(q, target, headroom float64) *TTFTAnchor {
	if !(target > 0) || len(e.latency) != len(e.series) {
		return nil
	}
	b, rate, p, o, ok := e.latestBucket()
	if !ok {
		return nil
	}
	last := b.samples[len(b.samples)-1].At
	var seconds float64
	for i, x := range e.series {
		if x.At.Equal(last) {
			seconds = anchorSeconds(e.latency[i], q)
			break
		}
	}
	return anchorOver(b.samples, p, o, rate, seconds, headroom)
}

// bucketAnchor is the TTFT anchor of a day plan's bucket over samples: the
// TTFT the router measured over the bucket itself at the target's statistic
// (dayQuestion.measuredTTFT), on the fleet that ran in it, at its shape and
// its mean rate, read as ttftAnchor reads the window's latest bucket. A
// bucket of the past is sized against what was measured in it, not at the
// window's end: priced at its own fleet, the fallback's figure is held to
// its own measurement there. Nil with no measurement, no shape, no rate, or
// no fleet of both roles.
func bucketAnchor(samples []SeriesSample, measured *float64, rate, headroom float64) *TTFTAnchor {
	if measured == nil {
		return nil
	}
	p, o, _, ok := bucketShape(samples)
	if !ok || !(rate > 0) || !(p > 0) || !(o > 0) {
		return nil
	}
	return anchorOver(samples, p, o, rate, *measured, headroom)
}

// anchorOver is the anchor of seconds measured over samples at rate, on the
// fleet that ran in them (actualOf), at prompt p and output o; nil where
// seconds is not positive or the fleet lacks a role.
func anchorOver(samples []SeriesSample, p, o, rate, seconds, headroom float64) *TTFTAnchor {
	had := actualOf(samples)
	if !(seconds > 0) || !whatif.Finite(seconds) || had.Prefill < 1 || had.Decode < 1 {
		return nil
	}
	at := withComputed(readShape(Knobs{Prefill: had.Prefill, Decode: had.Decode, Headroom: headroom}, p, o), samples)
	return &TTFTAnchor{At: at, Rate: rate, Seconds: seconds}
}

// anchorSeconds is the router's TTFT over l's window at the statistic q,
// seconds, as a day plan's bucket reads it (dayQuestion.measuredTTFT): the
// mean as measured, a percentile interpolated in its histogram bucket as
// Prometheus's histogram_quantile does, the figure the panel shows as
// measured. 0 with no router histogram, too few requests for the statistic
// (minRequestsFor), or a percentile past the top finite bucket.
func anchorSeconds(l LatencySample, q float64) float64 {
	if l.Router == nil {
		return 0
	}
	h, ok := histOf(l.Router.TTFTBuckets)
	if !ok || h.Total*measureWindowOf(l, MeasuredRouter) < minRequestsFor(q) {
		return 0
	}
	if q == 0 {
		if !(l.Router.TTFTCountRate > 0) {
			return 0
		}
		return l.Router.TTFTSumRate / l.Router.TTFTCountRate
	}
	if v := h.Quantile(q); whatif.Finite(v) && v > 0 {
		return v
	}
	return 0
}
