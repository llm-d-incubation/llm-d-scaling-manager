package whatif

import (
	"cmp"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// MixtureCycle is one cycle of a recording as the rank mixture reads it: what
// each prefill rank read over its window, and the prefill and decode pods'
// pooled figures (learnreplay.MixtureSeriesFrom). A cycle is a few seconds; a
// step (MixtureStepOf) pools the cycles of its window.
type MixtureCycle struct {
	At time.Time
	// Ranks is the prefill ranks that served, each keyed (Key) so that a
	// step can follow one rank across its cycles.
	Ranks []MixtureRankReading
	// Computed, Prompt and Queue are the prefill pods' histograms, summed
	// over them: computed tokens, whole prompt tokens and queue time.
	Computed, Prompt, Queue map[float64]float64
	// ComputedBuckets, PromptBuckets and QueueBuckets are the same three
	// histograms as buckets in upper-bound order, each read in place of its
	// map where that is nil: a cycle a long window keeps (Compact) holds
	// them so, at about half a map's bytes, and MixtureStepOf pools either.
	ComputedBuckets, PromptBuckets, QueueBuckets []domain.LatencyBucket
	// PrefillTTFT and DecodeTTFT are each role's mean TTFT, weighted by its
	// pods' request rates; 0 with none read.
	PrefillTTFT, DecodeTTFT float64
	// PrefillTTFTHist and DecodeTTFTHist are each role's engine TTFT
	// histogram, summed over its pods (upper bound to rate); nil with none
	// read. Only the non-linear variant reads them (FitRankMixtureNL).
	PrefillTTFTHist, DecodeTTFTHist map[float64]float64
	// RouterProcessingHist is the router's request-processing histogram
	// over its rate window (upper bound to rate), and RouterProcessingMean
	// its mean, seconds; nil and 0 with none recorded. Only the
	// non-linear variant's remainder spread reads them
	// (RankMixtureOptions.RemainderSpread).
	RouterProcessingHist map[float64]float64
	RouterProcessingMean float64
	// RouterProcessingBuckets is the same histogram as the router's
	// buckets, read in place of RouterProcessingHist where that is nil:
	// MixtureCyclesIn sets it from a cycle that keeps the histogram once, as
	// its router's (the slo analyzer's window), and MixtureStepOf builds one
	// cycle's map at a time as it pools, so a fit never holds a map for
	// every cycle of the window at once.
	RouterProcessingBuckets []domain.LatencyBucket
	// RouterRenderMean is the router's mean render call over the same
	// window, seconds; 0 with none recorded. Only the remainder server mode
	// reads it (RankMixtureOptions.RemainderServer).
	RouterRenderMean float64
	// EvenWithinRows counts the ranks whose own rate was not recorded: a
	// row of several ranks split evenly between them (its share profile is
	// flatter than the fleet's).
	EvenWithinRows int
	// Aggregated says Ranks are aggregated pods ("both" role), each
	// serving prefill and decode on one engine, read where the model has no
	// prefill role (MixtureCycleOf); RankDecodes is their decode side, in
	// Ranks' order (nil on a prefill pool's cycle, and on a cycle kept by a
	// window that does not fit the aggregated model).
	Aggregated  bool
	RankDecodes []RankDecode
	// TokenRows is each prefill pod's engine TTFT less its queue time and
	// its uncached, device-cached and host-cached tokens a request, where
	// the pod read all of them (MixtureCycleOf); only the structural TTFT
	// reads them (RankMixtureOptions.Structural). A window that does not fit
	// it may drop them.
	TokenRows []TokenRow
	// Coordinator is the cycle's coordinator phases, nil outside a TTFT
	// combined from them (coordinatorPartsOf); only the coordinator parts
	// read them (RankMixtureOptions.CoordinatorParts).
	Coordinator *CoordinatorParts
}

// Compact is c as a long window keeps it: the computed-token, prompt and
// queue-time histograms as exact-sized buckets in place of their maps
// (ComputedBuckets, PromptBuckets, QueueBuckets), and the ranks in a slice
// of their own length. MixtureStepOf pools the compact cycle to the same
// step, figure for figure, as c.
func (c MixtureCycle) Compact() MixtureCycle {
	if cap(c.Ranks) > len(c.Ranks) {
		c.Ranks = append(make([]MixtureRankReading, 0, len(c.Ranks)), c.Ranks...)
	}
	if c.Computed != nil {
		c.ComputedBuckets, c.Computed = bucketsOf(c.Computed), nil
	}
	if c.Prompt != nil {
		c.PromptBuckets, c.Prompt = bucketsOf(c.Prompt), nil
	}
	if c.Queue != nil {
		c.QueueBuckets, c.Queue = bucketsOf(c.Queue), nil
	}
	return c
}

// bucketsOf is h as buckets in upper-bound order, sized to h.
func bucketsOf(h map[float64]float64) []domain.LatencyBucket {
	out := make([]domain.LatencyBucket, 0, len(h))
	for b, v := range h {
		out = append(out, domain.LatencyBucket{UpperBound: b, Rate: v})
	}
	slices.SortFunc(out, func(x, y domain.LatencyBucket) int { return cmp.Compare(x.UpperBound, y.UpperBound) })
	return out
}

// poolInto adds h's rates, and buckets', each over n, into out.
func poolInto(out, h map[float64]float64, buckets []domain.LatencyBucket, n float64) {
	for b, v := range h {
		out[b] += v / n
	}
	for _, b := range buckets {
		out[b.UpperBound] += b.Rate / n
	}
}

// MixtureRankReading is one rank's reading at one cycle: Key names the rank
// (its pod, and its index within a row of several).
type MixtureRankReading struct {
	Key string
	MixtureRank
}

// MixtureStepOf pools cycles into one step at at: each rank's rate is its mean
// over the cycles (absent counts as no request), its means weighted by its
// rate; each histogram the mean of the cycles'; each role's TTFT the mean of
// the cycles that read one. Rate is the ranks' rates summed and PromptMean
// their whole prompt weighted by rate. The router's TTFT is not read here:
// the caller sets it from its measurement. The router's request-processing
// histogram is pooled as the engines' are, and its mean is the mean of the
// cycles that read one.
func MixtureStepOf(cycles []MixtureCycle, at time.Time) MixtureStep {
	out := MixtureStep{At: at, Cycles: len(cycles)}
	n := float64(len(cycles))
	if n == 0 {
		return out
	}
	out.Aggregated = cycles[len(cycles)-1].Aggregated
	type acc struct {
		rate, pf, q, ttft, x, l float64
		wpf, wq, wttft, wx, wl  float64
		// The API server's: the frontend weighted by rate, the render mean
		// by the render rate, and the render rate summed.
		fe, wfe, ren, rr float64
		// An aggregated rank's decode side, each weighted by rate where read.
		itl, witl, kv, wkv, gen, spec, wspec, ol, wol float64
		run, wrun                                     float64
	}
	byKey := map[string]*acc{}
	var keys []string
	out.Computed, out.Prompt, out.Queue = map[float64]float64{}, map[float64]float64{}, map[float64]float64{}
	var pTTFT, dTTFT, np, nd, rProc, nr, rRend, nrr float64
	for _, c := range cycles {
		for i, r := range c.Ranks {
			a, ok := byKey[r.Key]
			if !ok {
				a = &acc{}
				byKey[r.Key] = a
				keys = append(keys, r.Key)
			}
			a.rate += r.Rate
			if r.RenderRate > 0 && r.Render > 0 {
				a.ren += r.RenderRate * r.Render
				a.rr += r.RenderRate
			}
			w := r.Rate
			if !(w > 0) {
				continue
			}
			if r.Frontend != 0 && Finite(r.Frontend) {
				a.fe += w * r.Frontend
				a.wfe += w
			}
			if r.PrefillTime > 0 {
				a.pf += w * r.PrefillTime
				a.wpf += w
			}
			if r.QueueTime >= 0 && Finite(r.QueueTime) {
				a.q += w * r.QueueTime
				a.wq += w
			}
			if r.TTFT > 0 {
				a.ttft += w * r.TTFT
				a.wttft += w
			}
			if r.Computed > 0 {
				a.x += w * r.Computed
				a.wx += w
			}
			if r.Prompt > 0 {
				a.l += w * r.Prompt
				a.wl += w
			}
			d := rankDecode(c.RankDecodes, i)
			if d.ITL > 0 && Finite(d.ITL) {
				a.itl += w * d.ITL
				a.witl += w
			}
			if d.KVFill >= 0 && Finite(d.KVFill) && d.ITL > 0 {
				a.kv += w * d.KVFill
				a.wkv += w
			}
			if d.SpecPerStep >= 0 && Finite(d.SpecPerStep) && d.ITL > 0 {
				a.spec += w * d.SpecPerStep
				a.wspec += w
			}
			if d.Output > 0 && Finite(d.Output) {
				a.ol += w * d.Output
				a.wol += w
			}
			if d.Running >= 0 && Finite(d.Running) && d.ITL > 0 {
				a.run += w * d.Running
				a.wrun += w
			}
			if Finite(d.GenRate) {
				a.gen += max(d.GenRate, 0)
			}
		}
		out.TokenRows = append(out.TokenRows, c.TokenRows...)
		poolInto(out.Computed, c.Computed, c.ComputedBuckets, n)
		poolInto(out.Prompt, c.Prompt, c.PromptBuckets, n)
		poolInto(out.Queue, c.Queue, c.QueueBuckets, n)
		out.PrefillTTFTHist = poolHist(out.PrefillTTFTHist, c.PrefillTTFTHist, n)
		out.DecodeTTFTHist = poolHist(out.DecodeTTFTHist, c.DecodeTTFTHist, n)
		proc := c.RouterProcessingHist
		if proc == nil {
			proc = addBuckets(nil, c.RouterProcessingBuckets)
		}
		out.RouterProcessingHist = poolHist(out.RouterProcessingHist, proc, n)
		if c.RouterProcessingMean > 0 {
			rProc += c.RouterProcessingMean
			nr++
		}
		if c.RouterRenderMean > 0 {
			rRend += c.RouterRenderMean
			nrr++
		}
		if c.PrefillTTFT > 0 {
			pTTFT += c.PrefillTTFT
			np++
		}
		if c.DecodeTTFT > 0 {
			dTTFT += c.DecodeTTFT
			nd++
		}
	}
	slices.Sort(keys)
	div := func(a, b float64) float64 {
		if b > 0 {
			return a / b
		}
		return 0
	}
	var lw float64
	for _, k := range keys {
		a := byKey[k]
		q := div(a.q, a.wq)
		if !(a.wq > 0) {
			q = -1
		}
		r := MixtureRank{Rate: a.rate / n, PrefillTime: div(a.pf, a.wpf), QueueTime: q, TTFT: div(a.ttft, a.wttft),
			Computed: div(a.x, a.wx), Prompt: div(a.l, a.wl), Frontend: div(a.fe, a.wfe), Render: div(a.ren, a.rr),
			RenderRate: a.rr / n}
		if out.Aggregated {
			d := RankDecode{ITL: div(a.itl, a.witl), GenRate: a.gen / n, Output: div(a.ol, a.wol), KVFill: -1, SpecPerStep: -1, Running: -1}
			if a.wrun > 0 {
				d.Running = a.run / a.wrun
			}
			if a.wkv > 0 {
				d.KVFill = a.kv / a.wkv
			}
			if a.wspec > 0 {
				d.SpecPerStep = a.spec / a.wspec
			}
			out.RankDecodes = append(out.RankDecodes, d)
		}
		out.Ranks = append(out.Ranks, r)
		out.Rate += r.Rate
		if r.Prompt > 0 {
			out.PromptMean += r.Rate * r.Prompt
			lw += r.Rate
		}
	}
	out.PromptMean = div(out.PromptMean, lw)
	out.PrefillTTFT, out.DecodeTTFT = div(pTTFT, np), div(dTTFT, nd)
	out.RouterProcessingMean = div(rProc, nr)
	out.RouterRenderMean = div(rRend, nrr)
	out.Coordinator = poolCoordinatorParts(cycles)
	return out
}
