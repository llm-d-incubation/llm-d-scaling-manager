package whatifapi

import (
	"strconv"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// dayAnchorKey is what a day plan's bucket is held to (bucketHeld): its
// TTFT anchor's fleet, rate, seconds and shape, decode's TPOT scale and the
// R_q held beside it, and decode's served rate. Zero where the bucket keeps
// the window's. Buckets held alike share one group's priced fleets.
type dayAnchorKey struct {
	prefill, decode                         int
	rate, seconds, prompt, output, computed float64
	tpotScale, tpotRatio, tpotRatioLower    float64
	served                                  whatif.ServedRate
}

// dayShapeRead is the shape a day plan prices bucket bi at
// (dayQuestion.bucketShapeOf): the knobs at it, the models that price it
// and their shape key, the bucket's DayShape and the flags it adds.
type dayShapeRead struct {
	k      Knobs
	models *experimentalModels
	model  [2]float64
	shape  DayShape
	flags  []string
	// prompt and output are the lengths the bucket's own cycles read, and
	// shaped says they read any.
	prompt, output float64
	shaped         bool
	// counted says the TTFT model read the bucket's shape, and modelFlag is
	// where it took it from ("" its own).
	counted   bool
	modelFlag string
}

// bucketRequests is each bucket's requests: its mean rate times the time
// its cycles cover.
func bucketRequests(buckets []dayBucket, cycle float64) []float64 {
	req := make([]float64, len(buckets))
	for i, b := range buckets {
		if len(b.samples) > 0 {
			req[i] = rateOf(b.samples).Mean * cycle * float64(len(b.samples))
		}
	}
	return req
}

// bucketShapeOf is the shape bucket bi of buckets is priced at: its own
// cycles' lengths (readShape, withComputed); with the experimental models,
// where sizable (enough requests at a rate), the lengths over the window
// the TTFT model reads its shape over and the models at that shape
// (experimentalModels.atBucket); the window's where it read none, or where
// the models read the window's in its place (FlagWindowShape). stated keeps
// the knobs' stated lengths. req is each bucket's requests, needed only
// with the TTFT model.
func (q *dayQuestion) bucketShapeOf(buckets []dayBucket, bi int, req []float64, sizable, stated, withModels, byTTFT bool) dayShapeRead {
	b := buckets[bi]
	out := dayShapeRead{k: q.k, models: q.models, shape: DayShape{Source: "window"}}
	p, o, h, ok := bucketShape(b.samples)
	if !ok {
		if !stated {
			out.flags = append(out.flags, FlagWindowShape)
		}
		return out
	}
	out.prompt, out.output, out.shaped = p, o, true
	out.shape.PrefixHitRate = ptr(h)
	switch {
	case withModels && sizable:
		var hs *bucketHists
		if byTTFT {
			var flag string
			hs, flag = q.modelShapeOf(buckets, req, bi)
			out.shape.Model = &hs.shape
			out.counted, out.modelFlag = true, flag
			if flag != "" {
				out.flags = append(out.flags, FlagWindowShape, flag)
				break
			}
		}
		over := b.samples
		if hs != nil && hs.lengthsOK {
			// The planner's terms at the shape the model reads: over the
			// same window.
			p, o, over = hs.lengths[0], hs.lengths[1], hs.samples
		}
		out.k = withComputed(readShape(out.k, p, o), over)
		out.shape.Source = "bucket"
		out.shape.PromptTokens, out.shape.OutputTokens = ptr(p), ptr(o)
		out.models, out.model = q.models.atBucket(hs), hs.key()
	case withModels:
		out.flags = append(out.flags, FlagWindowShape)
	case !stated:
		out.k = withComputed(readShape(out.k, p, o), b.samples)
		out.shape.Source = "bucket"
		out.shape.PromptTokens, out.shape.OutputTokens = ptr(p), ptr(o)
	}
	return out
}

// bucketHeld is k held to what a bucket of samples measured, as a day plan
// sizes it: a bucket that measured its TTFT (measured, at the TTFT
// target's statistic) is held to it on the fleet that ran in it
// (bucketAnchor), one that did not keeps k's; a bucket that measured its
// TPOT holds decode's to it at the decode fleet that ran in it
// (bucketTPOTScale), and a percentile asked to the router's R_q there
// (Knobs.TPOTRatioAnchor), under the knee where the scale is read; and
// its decode knee to the rate that fleet served stably (bucketServedRate),
// set after the scale, which is read under the line's own knee. mean is
// the bucket's mean rate; models price the scale's solve. The key names
// what it was held to.
func (q *dayQuestion) bucketHeld(k Knobs, samples []SeriesSample, lat map[time.Time]LatencySample, mean float64, measured *float64, models *experimentalModels) (Knobs, dayAnchorKey) {
	var anchor dayAnchorKey
	if a := bucketAnchor(samples, measured, mean, q.k.Headroom); a != nil {
		k.TTFTAnchor = a
		anchor = dayAnchorKey{a.At.Prefill, a.At.Decode, a.Rate, a.Seconds, a.At.PromptTokens, a.At.OutputTokens, a.At.PrefillComputedTokens, 0, 0, 0, whatif.ServedRate{}}
	}
	m := q.measuredTPOT(samples, lat)
	if s := q.bucketTPOTScale(samples, m, mean, k, models); s > 0 {
		k.TPOTScale, anchor.tpotScale = s, s
		if m.ratio > 0 {
			k.TPOTRatioAnchor, anchor.tpotRatio = m.ratio, m.ratio
			k.TPOTRatioAnchorLower, anchor.tpotRatioLower = m.lower, m.lower
		}
	}
	if sv := q.bucketServedRate(samples, m); sv.Replicas > 0 {
		k.DecodeServed, anchor.served = sv, sv
	}
	return k, anchor
}

// statedAtBucket is k, held to what its bucket measured (bucketHeld, solved
// at the bucket's own shape sr), at the lengths and hit m states in place
// of the bucket's, and the scale it moved the bucket's prompt by (1 where
// it moved none), which the TTFT model's histograms take too
// (scaledPrompts).
//
// A stated length is a move off the length the bucket shows (its DayShape,
// the What-if slider's start), so it scales the length the bucket is
// priced at by the same ratio: at the bucket's own length it prices the
// bucket exactly, and a nudge moves the figures by a nudge. Stating the
// length in place of the priced one jumped the figures on the first move,
// by the shape grid's rounding (up to 2.5%) and by whatever the bucket's
// read prompt carried. A prompt-only move keeps the bucket's prefix reuse:
// the prompt stays a read one, netted by the prefill pods' computed share
// as the bucket's is, and the computed prompt scales with it
// (PrefillComputedTokens times the ratio, so 1 - computed/prompt, the hit
// the prefill pods measured, holds). Taking the decode rows' hit in its
// place, as before, priced another hit than the bucket's on any move. A
// bucket priced at the window's shape (no DayShape length) shows the
// window's lengths, and a length stated there is priced as stated.
//
// A stated hit is a move off the hit the bucket shows (its DayShape's, the
// slider's start), as a length is: the prompt the bucket's prefill pods
// compute scales by the ratio of misses, (1 - h) / (1 - h0)
// (Knobs.PromptMissScale), and the prompt stays a read one, netted as the
// bucket's is; Knobs.StatedHit carries the hit itself, which the source's
// TTFT trends are judged at (trendSet.withHit). At the bucket's own hit it prices the bucket exactly.
// Stated in place of the bucket's, it netted the whole prompt by the decode
// rows' hit, not the prefill pods' computed share the bucket was priced at:
// on a live P/D bucket the first touch of the slider, at the bucket's own
// hit, moved the fleet's limit 6% and handed the TTFT to another model. A
// bucket with no read prompt, or no hit shown, prices a stated hit as
// stated: it nets the whole prompt. The TTFT anchor carries the shape it was
// measured at and widens with the work moved off it, and decode's TPOT
// scale and R_q are ratios to the line: both hold. The served rate is a
// rate the fleet carried at the bucket's work a request. A longer output
// keeps each request in its slot longer, and a longer prompt or output
// holds more KV a request: it is scaled down by both ratios, so it moves
// as the lengths move and never claims more than was carried. A lower hit
// than the bucket's drops it, since no measurement says the fleet carries
// it then.
func statedAtBucket(k Knobs, m Mix, sr dayShapeRead) (Knobs, float64) {
	p0, o0 := k.PromptTokens, k.OutputTokens
	scale := 1.0
	if m.PromptTokens != 0 {
		if p := sr.shape.PromptTokens; p != nil && *p > 0 && k.PromptTokens > 0 {
			scale = m.PromptTokens / *p
			k.PromptTokens *= scale
			k.PrefillComputedTokens *= scale
		} else {
			k.PromptTokens, k.PromptTokensRead, k.PrefillComputedTokens = m.PromptTokens, false, 0
		}
	}
	if m.OutputTokens != 0 {
		if o := sr.shape.OutputTokens; o != nil && *o > 0 && k.OutputTokens > 0 {
			k.OutputTokens *= m.OutputTokens / *o
		} else {
			k.OutputTokens = m.OutputTokens
		}
	}
	lowerHit := false
	if h := m.PrefixHitRate; h != nil {
		h0 := sr.shape.PrefixHitRate
		lowerHit = h0 == nil || *h < *h0
		if h0 != nil && *h0 >= 0 && *h0 < 1 && k.PromptTokensRead {
			// A move off the hit the bucket shows: its computed prompt
			// scaled by the ratio of misses, still netted as the bucket's.
			miss := (1 - *h) / (1 - *h0)
			k.PrefillComputedTokens = min(k.PrefillComputedTokens*miss, k.PromptTokens)
			k.PromptMissScale = 0
			if miss != 1 {
				k.PromptMissScale = miss
			}
			k.StatedHit = ptr(*h)
		} else {
			k.PromptTokensRead, k.PrefixHitRead, k.PrefillComputedTokens = false, false, 0
			k.PrefixHit = ptr(*h)
		}
	}
	k.DecodeServed = servedAtLengths(k.DecodeServed, p0, o0, k.PromptTokens, k.OutputTokens, lowerHit)
	return k, scale
}

// servedAtLengths is the rate s, carried at prompt p0 and output o0 a
// request, at p1 and o1: scaled by o0/o1 where the output grows (a request
// holds its slot that much longer) and by (p0+o0)/(p1+o1) where the KV a
// request holds grows, never up; none where lowerHit, or where a length it
// was carried at is unknown (0, the window's) and a stated one moved it.
func servedAtLengths(s whatif.ServedRate, p0, o0, p1, o1 float64, lowerHit bool) whatif.ServedRate {
	if s.Replicas <= 0 {
		return s
	}
	if lowerHit || !(p0 > 0 && o0 > 0 && p1 > 0 && o1 > 0) && (p1 != p0 || o1 != o0) {
		return whatif.ServedRate{}
	}
	f := 1.0
	if o1 > o0 {
		f *= o0 / o1
	}
	if p1+o1 > p0+o0 {
		f *= (p0 + o0) / (p1 + o1)
	}
	s.Rate *= f
	return s
}

// scaledPrompts is m with the TTFT model at a bucket's histograms drawing
// every prompt scale times as long, and every computed prompt scale times
// miss times as long: a prompt moved off the bucket's by a ratio, its
// spread and its prefix reuse kept, and a hit moved off the bucket's by a
// ratio of misses (statedAtBucket, Knobs.PromptMissScale; 0 is 1). m is
// returned as it is where neither moves, or where its TTFT model is not a
// bucket's (it prices the source's own shape and steps aside at a stated
// one).
func scaledPrompts(m *experimentalModels, scale, miss float64) *experimentalModels {
	if miss == 0 {
		miss = 1
	}
	if m == nil || (scale == 1 && miss == 1) || m.ttft == nil || !m.ttft.bucket {
		return m
	}
	c := *m.ttft
	c.pooled.Prompt, c.pooled.Computed = scaledHistogram(c.pooled.Prompt, scale), scaledHistogram(c.pooled.Computed, scale*miss)
	c.prices, c.atTarget = map[mixturePriceKey]mixturePrice{}, map[mixturePriceKey]mixturePrice{}
	return &experimentalModels{ttft: &c, tpot: m.tpot}
}

// scaledHistogram is the cumulative histogram h with every upper bound
// scale times as large; an infinite bound stays infinite.
func scaledHistogram(h map[float64]float64, scale float64) map[float64]float64 {
	if h == nil {
		return nil
	}
	out := make(map[float64]float64, len(h))
	for le, n := range h {
		out[le*scale] = n
	}
	return out
}

// heldAtBucket is k priced as a day plan at step prices its bucket
// starting at start (Mix.Bucket, Mix.bucketStep): at the bucket's own shape, with the
// models at it (bucketShapeOf), and held to what the bucket measured
// (bucketHeld), each read as the day plan reads it, so a plan of a fleet at
// that bucket prices the figure the day plan priced there. sc and k are
// the plan's, k already holding the window's TTFT anchor, which a bucket
// that measured none keeps. It returns the models that price the bucket
// and, where they are not e's own, the key that names them (bucketHists.key);
// an InputError where no bucket of the window starts at start.
func (e *inputsEntry) heldAtBucket(sc Scenario, k Knobs, start time.Time, step time.Duration) (Knobs, *experimentalModels, string, error) {
	held, models, key, _, err := e.heldBucket(sc, k, start, step, e.models())
	return held, models, key, err
}

// aggAtBucket is an aggregated fleet's plan priced as its day plan at step
// prices the bucket starting at start (dayQuestion.priceLane): k held to
// the bucket (heldBucket, on no experimental model, as an aggregated day
// plan reads none), and the bucket's own step, from and to, and the pods
// that ran in it, which the aggregated models read the bucket at
// (dayQuestion.aggGroup).
func (e *inputsEntry) aggAtBucket(sc Scenario, k Knobs, start time.Time, step time.Duration) (Knobs, time.Time, time.Time, int, error) {
	held, _, _, b, err := e.heldBucket(sc, k, start, step, nil)
	if err != nil {
		return k, time.Time{}, time.Time{}, 0, err
	}
	return held, b.start.Add(-time.Nanosecond), b.start.Add(step - time.Nanosecond), actualOf(b.samples).Decode, nil
}

// heldBucket is heldAtBucket on models, and the bucket it read.
func (e *inputsEntry) heldBucket(sc Scenario, k Knobs, start time.Time, step time.Duration, models *experimentalModels) (Knobs, *experimentalModels, string, dayBucket, error) {
	buckets := bucketize(e.series, step)
	bi := -1
	for i, b := range buckets {
		if b.start.Equal(start) {
			bi = i
			break
		}
	}
	if bi < 0 || len(buckets[bi].samples) == 0 {
		if len(buckets) == 0 {
			return k, nil, "", dayBucket{}, InputErrorf("traffic.mix.bucket %s: the inputs hold no cycle", start.UTC().Format(time.RFC3339))
		}
		return k, nil, "", dayBucket{}, InputErrorf("traffic.mix.bucket %s: no %s bucket with cycles starts there; the window's run from %s to %s",
			start.UTC().Format(time.RFC3339), step, buckets[0].start.Format(time.RFC3339), buckets[len(buckets)-1].start.Format(time.RFC3339))
	}
	// The bucket is read, held and its models picked as with nothing
	// stated; what is stated then moves it (statedAtBucket). The lengths
	// and hit on k are the mix's alone (Scenario.knobs).
	stated := sc.Mix.stated()
	if stated {
		k.PromptTokens, k.OutputTokens, k.PrefixHit = 0, 0, nil
	}
	q := &dayQuestion{models: models, e: e, sc: sc, k: k, step: step, sizeFor: SizeForP95Modulation, minRequests: DefaultMinRequests}
	b := buckets[bi]
	r := rateOf(b.samples)
	cycle := sampleStep(e.series, q.step).Seconds()
	byTTFT, byTPOT := q.models.pricing(q.k, true, sc.TPOT != nil)
	withModels := byTTFT || byTPOT
	var req []float64
	if withModels && byTTFT {
		req = bucketRequests(buckets, cycle)
	}
	requests := r.Mean * cycle * float64(len(b.samples))
	sr := q.bucketShapeOf(buckets, bi, req, requests >= q.minRequests && r.Mean > 0, false, withModels, byTTFT)
	lat := make(map[time.Time]LatencySample, len(e.latency))
	if len(e.latency) == len(e.series) {
		for i, x := range e.series {
			lat[x.At] = e.latency[i]
		}
	}
	held, _ := q.bucketHeld(sr.k, b.samples, lat, r.Mean, q.measuredTTFT(b.samples[len(b.samples)-1].At, lat), sr.models)
	scale, priced := 1.0, sr.models
	if stated {
		held, scale = statedAtBucket(held, sc.Mix, sr)
		priced = scaledPrompts(sr.models, scale, held.PromptMissScale)
	}
	// The models at a bucket's shape draw from the histograms around that
	// bucket: they are named by it, and by the scale its prompts moved by.
	key := ""
	if sr.models != q.models {
		key = "models at the bucket " + b.start.Format(time.RFC3339)
		if priced != sr.models {
			key += " prompts x" + strconv.FormatFloat(scale, 'g', -1, 64)
			if held.PromptMissScale != 0 {
				key += " misses x" + strconv.FormatFloat(held.PromptMissScale, 'g', -1, 64)
			}
		}
	}
	return held, priced, key, b, nil
}
