package whatifapi

import (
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
	tpotScale, tpotRatio                    float64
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
		anchor = dayAnchorKey{a.At.Prefill, a.At.Decode, a.Rate, a.Seconds, a.At.PromptTokens, a.At.OutputTokens, a.At.PrefillComputedTokens, 0, 0, whatif.ServedRate{}}
	}
	m := q.measuredTPOT(samples, lat)
	if s := q.bucketTPOTScale(samples, m, mean, k, models); s > 0 {
		k.TPOTScale, anchor.tpotScale = s, s
		if m.ratio > 0 {
			k.TPOTRatioAnchor, anchor.tpotRatio = m.ratio, m.ratio
		}
	}
	if sv := q.bucketServedRate(samples, m); sv.Replicas > 0 {
		k.DecodeServed, anchor.served = sv, sv
	}
	return k, anchor
}

// statedAtBucket is k, held to what its bucket measured (bucketHeld, solved
// at the bucket's own shape sr), at the lengths and hit m states in place
// of the bucket's. The TTFT anchor carries the shape it was measured at
// and widens with the work moved off it, and decode's TPOT scale and R_q
// are ratios to the line: both hold. A stated prompt or hit is priced as a
// stated one is (no computed prompt read beside it), with the bucket's hit
// where only the prompt is stated. The served rate is a rate the fleet
// carried at the bucket's work per request: it holds while no stated value
// asks more of a request (a longer prompt or output, a lower hit), and is
// dropped where one does, since no measurement says the fleet carries it
// then.
func statedAtBucket(k Knobs, m Mix, sr dayShapeRead) Knobs {
	more := false
	if m.PromptTokens != 0 || m.PrefixHitRate != nil {
		k.PromptTokensRead, k.PrefixHitRead, k.PrefillComputedTokens = false, false, 0
	}
	if m.PromptTokens != 0 {
		more = more || !sr.shaped || m.PromptTokens > sr.prompt
		k.PromptTokens = m.PromptTokens
		if m.PrefixHitRate == nil {
			k.PrefixHit = nil
			if h := sr.shape.PrefixHitRate; h != nil {
				k.PrefixHit = ptr(*h)
			}
		}
	}
	if m.OutputTokens != 0 {
		more = more || !sr.shaped || m.OutputTokens > sr.output
		k.OutputTokens = m.OutputTokens
	}
	if h := m.PrefixHitRate; h != nil {
		more = more || sr.shape.PrefixHitRate == nil || *h < *sr.shape.PrefixHitRate
		k.PrefixHit = ptr(*h)
	}
	if more {
		k.DecodeServed = whatif.ServedRate{}
	}
	return k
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
	q := &dayQuestion{models: models, e: e, sc: sc, k: k, step: step, sizeFor: SizeForP95Modulation, minRequests: DefaultMinRequests}
	b := buckets[bi]
	r := rateOf(b.samples)
	cycle := sampleStep(e.series, q.step).Seconds()
	byTTFT, byTPOT := q.models.pricing(q.k, true, sc.TPOT != nil)
	// Stated lengths price no model at the bucket's shape, as a day plan at
	// stated lengths prices none (dayQuestion's withModels).
	stated := sc.Mix.stated()
	withModels := !stated && (byTTFT || byTPOT)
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
	if stated {
		held = statedAtBucket(held, sc.Mix, sr)
	}
	// The models at a bucket's shape draw from the histograms around that
	// bucket: they are named by it.
	key := ""
	if sr.models != q.models {
		key = "models at the bucket " + b.start.Format(time.RFC3339)
	}
	return held, sr.models, key, b, nil
}
