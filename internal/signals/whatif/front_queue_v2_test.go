package whatif

import (
	"math"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// The co-monotone sum adds the quantile functions: mass and mean kept, and
// every point the sum of the two at one probability.
func TestComonotone_AddsTheQuantiles(t *testing.T) {
	a := sizeOwn{t: []float64{1, 2, 4}, p: []float64{0.5, 0.3, 0.2}}
	b := sizeOwn{t: []float64{10, 20}, p: []float64{0.6, 0.4}}
	c := comonotone(a, b)
	want := sizeOwn{t: []float64{11, 12, 22, 24}, p: []float64{0.5, 0.1, 0.2, 0.2}}
	if len(c.t) != len(want.t) {
		t.Fatalf("got %v", c)
	}
	for i := range want.t {
		if math.Abs(c.t[i]-want.t[i]) > 1e-12 || math.Abs(c.p[i]-want.p[i]) > 1e-12 {
			t.Fatalf("got %v, want %v", c, want)
		}
	}
	nearRel(t, "mean", c.mean(), a.mean()+b.mean(), 1e-12)
	m := mixed(convolve(a, b, 64), c, 0.25, 64)
	nearRel(t, "mixture mean", m.mean(), a.mean()+b.mean(), 1e-12)
}

// couplingRows is n rows whose TTFT histogram is the mixture at weight w of
// their front + queue + prefill time independent and co-monotone, at the
// TTFT bounds.
func couplingRows(n int, w float64) []frontQueueRow {
	bounds := []float64{0.5, 1, 1.5, 2, 3, 4, 6, 8}
	rows := make([]frontQueueRow, 0, n)
	for i := range n {
		x := float64(i%7) / 7
		r := frontQueueRow{rate: 1 + x, front: 0.3 + 0.1*x, queue: 0.2 + 0.8*x, prefill: 0.6 + 0.4*x,
			queueBuckets:   map[float64]float64{0.01: 0.4, 0.5: 0.6, 2: 0.9, 8: 1, math.Inf(1): 1},
			prefillBuckets: map[float64]float64{0.25: 0.1, 0.5: 0.4, 1: 0.8, 4: 1, math.Inf(1): 1}}
		qd, _ := partOf(r.queueBuckets, r.queue)
		pd, _ := partOf(r.prefillBuckets, r.prefill)
		ind, com := convolve(qd, pd, 4*frontQueuePoints), comonotone(qd, pd)
		for _, b := range bounds {
			f := (1-w)*ind.atOrUnder(b-r.front) + w*com.atOrUnder(b-r.front)
			r.ttft = append(r.ttft, domain.LatencyBucket{UpperBound: b, Rate: r.rate * f})
		}
		r.ttft = append(r.ttft, domain.LatencyBucket{UpperBound: math.Inf(1), Rate: r.rate})
		rows = append(rows, r)
	}
	return rows
}

// The coupling weight is recovered where the rows are the mixture, at the
// ends too; a row with no histogram of a part does not enter.
func TestCoupling_RecoversTheWeight(t *testing.T) {
	for _, w := range []float64{0, 0.35, 0.8, 1} {
		got, n := fitCoupling(couplingRows(40, w))
		if n != 40 || math.Abs(got-w) > 1e-9 {
			t.Errorf("w %g: got %g on %d rows", w, got, n)
		}
	}
	rows := couplingRows(10, 0.5)
	rows[0].prefillBuckets = nil
	if _, n := fitCoupling(rows); n != 9 {
		t.Errorf("rows %d, want 9", n)
	}
}

// The bucket read is histogram_quantile on the bounds: LatencyHist.Quantile
// of a histogram whose cumulative shares are the distribution's at them;
// past the last bound the continuous figure stands.
func TestBucketRead_IsHistogramQuantile(t *testing.T) {
	d := sizeOwn{t: []float64{0.7, 1.3, 2.2, 3.1, 5.5}, p: []float64{0.2, 0.3, 0.3, 0.15, 0.05}}
	exceeds := func(x float64) float64 { return 1 - d.atOrUnder(x) }
	bounds := []float64{0.5, 1, 2, 2.5, 4, 6}
	bs := make([]domain.LatencyBucket, 0, len(bounds)+1)
	for _, b := range bounds {
		bs = append(bs, domain.LatencyBucket{UpperBound: b, Rate: 10 * d.atOrUnder(b)})
	}
	bs = append(bs, domain.LatencyBucket{UpperBound: math.Inf(1), Rate: 10})
	h, ok := LatencyHistOf(bs)
	if !ok {
		t.Fatal("no histogram")
	}
	for _, q := range []float64{0.1, 0.5, 0.9, 0.95} {
		nearRel(t, "read", bucketRead(bounds, exceeds, q, 99), h.Quantile(q), 1e-12)
	}
	if got := bucketRead(bounds[:3], exceeds, 0.95, 4.2); got != 4.2 {
		t.Errorf("past the last bound: %g", got)
	}
}

// v2Fleet is TestQueueTail_FrontAndQueueConvolved's fleet with every part of
// the second version set: the prefill-time shapes, a coupling weight, a's
// overhead and the scored histogram's bounds.
func v2Fleet(t *testing.T, w float64, bounds bool) (TTFTFleet, float64) {
	t.Helper()
	win := &FrontQueueWindow{}
	for c := range 40 {
		win.Note(frontQueueRows(c, true, func(u, _ float64) float64 { return 0.05 + 0.2*u/(1-u) }))
	}
	fq, ok := win.Law(0)
	if !ok {
		t.Fatal("no law")
	}
	fq.Loads, fq.NLoads = [MaxLoadPoints]LoadPoint{{Load: 1, Rate: 1, Share: 1}}, 1
	sh, ok := ReadPromptSizes(map[float64]float64{0.2: 0.2, 0.5: 0.6, 1: 0.9, 3: 1, math.Inf(1): 1}, 0.6, 0)
	if !ok {
		t.Fatal("no shape")
	}
	for b := range fq.PrefillShapes {
		fq.PrefillShapes[b] = sh
	}
	fq.Coupling = w
	fl := queueTailFleet(1, 0)
	fl.Prefill.FrontQueue = fq
	fl.Prefill.FixedOverhead = 0.4 * fl.Prefill.FixedLatency
	if bounds {
		b := []float64{0.25, 0.5, 1, 2, 2.5, 5, 10}
		fl.Prefill.NReadBounds = copy(fl.Prefill.ReadBounds[:], b)
	}
	return fl, 0.4 / fq.LoadPerRequest
}

// The mean pays a once less its overhead (the front law prices it), and the
// coupling, the shapes and the bounds move no mean.
func TestQueueTailV2_TheMeanIsUntouched(t *testing.T) {
	plain, rate := v2Fleet(t, 0, false)
	plain.Prefill.FrontQueue.PrefillShapes = [frontQueueBins]PromptSizes{}
	base := mustTTFT(t, TTFTAt(plain, rate, 0)).Seconds
	withOverhead := plain
	withOverhead.Prefill.FixedOverhead = 0
	nearRel(t, "overhead once", mustTTFT(t, TTFTAt(withOverhead, rate, 0)).Seconds-base, plain.Prefill.FixedOverhead, 1e-9)
	for _, w := range []float64{0, 0.5, 1} {
		fl, _ := v2Fleet(t, w, true)
		nearRel(t, "mean", mustTTFT(t, TTFTAt(fl, rate, 0)).Seconds, base, 1e-9)
	}
}

// The coupling widens the tail: the p95 rises from independent to the
// mixture and is no lower co-monotone, and the
// p90 read off the bounds lies in the bucket its continuous figure is in.
func TestQueueTailV2_CouplingAndTheBucketRead(t *testing.T) {
	var last float64
	for _, w := range []float64{0, 0.5, 1} {
		fl, rate := v2Fleet(t, w, false)
		v := mustTTFT(t, TTFTAt(fl, rate, 0.95)).Seconds
		if v < last*(1-1e-9) || w == 0.5 && !(v > last) {
			t.Errorf("w %g: p95 %g, not above %g", w, v, last)
		}
		last = v
	}
	cont, rate := v2Fleet(t, 0.5, false)
	read, _ := v2Fleet(t, 0.5, true)
	c := mustTTFT(t, TTFTAt(cont, rate, 0.9)).Seconds
	got := mustTTFT(t, TTFTAt(read, rate, 0.9))
	nearRel(t, "continuous kept", got.Continuous, c, 1e-12)
	b := read.Prefill.ReadBounds[:read.Prefill.NReadBounds]
	lo := 0.0
	for _, x := range b {
		if c <= x {
			if got.Seconds < lo || got.Seconds > x {
				t.Errorf("read %g outside the bucket (%g, %g] of %g", got.Seconds, lo, x, c)
			}
			break
		}
		lo = x
	}
	if got.Seconds == c {
		t.Errorf("read equals the continuous %g", c)
	}
}

// With no hop fit the learned rest is R, priced as one constant at the
// question's prompt and flagged; an operator's hop or a cold rest keeps the
// assumed one.
func TestTerm_TheRestStandsForTheHop(t *testing.T) {
	est := prefill.DecodeTermEstimate{Decode: prefill.DecodeFit{Base: 0.002, PerToken: 3e-6, PerStep: 5},
		Hop:  prefill.HopFit{Refused: prefill.TooFewHopWindows},
		Rest: prefill.RestFit{Level: 0.9, PerToken: 4e-6, Windows: 30}}
	term := TermFromEstimate(est)
	if !term.HopFromRest || term.HopAssumed || term.Hop.Base != 0.9 || term.Hop.PerToken != 4e-6 {
		t.Fatalf("term %+v", term)
	}
	fl := termFleet(&term)
	const rate = 8.0
	v := mustTTFT(t, ttftAt(t, fl, rate, 0))
	i := fl.Prefill.PromptTokens
	relNear(t, "R", v.Parts.RouterHop, 0.9+4e-6*i, 1e-12)
	if !v.HasFlag(RouterRestLearned) || v.HasFlag(RouterHopAssumed) {
		t.Errorf("flags %v", v.Flags)
	}
	est.Rest.Refused = prefill.TooFewRestWindows
	if term := TermFromEstimate(est); term.HopFromRest || !term.HopAssumed {
		t.Errorf("cold: %+v", term)
	}
}

// The non-streamed share adds its generation at the fill's ITL to the mean,
// and the streamed figure is kept beside it.
func TestTerm_TheNonStreamedShareAddsItsGeneration(t *testing.T) {
	est := prefill.DecodeTermEstimate{Decode: prefill.DecodeFit{Base: 0.002, PerToken: 3e-6, PerStep: 5},
		Hop:  prefill.HopFit{Refused: prefill.TooFewHopWindows},
		Rest: prefill.RestFit{Level: 0.15, Windows: 30, Share: 0.05, OutputTokens: 400}}
	term := TermFromEstimate(est)
	fl := termFleet(&term)
	const rate = 8.0
	v := mustTTFT(t, ttftAt(t, fl, rate, 0))
	d := *fl.Decode
	k, _ := d.fillAtReplicaRate(rate / float64(d.Replicas))
	gen := 400 * d.itlAt(d.seenFill(k))
	relNear(t, "non-streamed part", v.Parts.NonStreamed, 0.05*gen, 1e-9)
	relNear(t, "streamed", v.Seconds-v.Streamed, 0.05*gen, 1e-9)
}

// The prefill time takes the measured shape of its load quarter: the whole
// prefill time (a's intercept + the own time) is the shape at its mean, and
// a priced percentile moves with it while the mean does not.
func TestQueueTailV2_ThePrefillShapeWidensTheTail(t *testing.T) {
	shaped, rate := v2Fleet(t, 0, false)
	wide, ok := ReadPromptSizes(map[float64]float64{0.1: 0.6, 0.5: 0.8, 10: 1, math.Inf(1): 1}, 0.6, 0)
	if !ok {
		t.Fatal("no shape")
	}
	for b := range shaped.Prefill.FrontQueue.PrefillShapes {
		shaped.Prefill.FrontQueue.PrefillShapes[b] = wide
	}
	plain := shaped
	plain.Prefill.FrontQueue.PrefillShapes = [frontQueueBins]PromptSizes{}
	nearRel(t, "mean", mustTTFT(t, TTFTAt(shaped, rate, 0)).Seconds, mustTTFT(t, TTFTAt(plain, rate, 0)).Seconds, 1e-9)
	if s, p := mustTTFT(t, TTFTAt(shaped, rate, 0.95)).Seconds, mustTTFT(t, TTFTAt(plain, rate, 0.95)).Seconds; math.Abs(s-p) < 1e-6*p {
		t.Errorf("p95 shaped %g, sizes %g: the shape moved nothing", s, p)
	}
	o := shapedOwn(wide, 0.5, 0.1)
	want := wide.discrete(0.6)
	for i := range o.t {
		nearRel(t, "point", o.t[i]+0.1, max(want.t[i], 0.1), 1e-12)
	}
}
