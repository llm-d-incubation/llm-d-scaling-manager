package whatif

import (
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"testing"
)

// The sizes hold the measured shares and the measured mean: every point at
// one place t across its bucket, the t whose mean is the mean.
func TestReadPromptSizes_HoldsTheMeasuredSharesAndMean(t *testing.T) {
	s, ok := ReadPromptSizes(chunkedHistogram(), 2400, 0)
	if !ok {
		t.Fatal("no sizes read")
	}
	if s.N != 3 {
		t.Fatalf("%d points, want the 3 buckets with requests", s.N)
	}
	nearRel(t, "body share", s.Points[0].Share, 0.98, 1e-12)
	nearRel(t, "middle share", s.Points[1].Share, 0.015, 1e-12)
	nearRel(t, "tail share", s.Points[2].Share, 0.005, 1e-12)
	// Every point is at lo + t (hi - lo) with the mean 2400: solve t.
	lo := 0.98*1000 + 0.015*5000 + 0.005*100000
	hi := 0.98*2000 + 0.015*10000 + 0.005*200000
	tt := (2400 - lo) / (hi - lo)
	for i, b := range [][2]float64{{1000, 2000}, {5000, 10000}, {100000, 200000}} {
		nearRel(t, "point", s.Points[i].Ratio*2400, b[0]+tt*(b[1]-b[0]), 1e-9)
	}
	var m float64
	for _, p := range s.Points[:s.N] {
		m += p.Ratio * p.Share
	}
	nearRel(t, "mean ratio", m, 1, 1e-12)
	if s.Set() {
		t.Error("set with no budget")
	}
	if _, ok := (*PromptWindow)(nil).SizesWithin(0); ok {
		t.Error("an empty window read sizes")
	}
	// Buckets whose edges are not in one ratio: the place t moves the shape,
	// not only the scale. 900 in (1000, 3000], 100 in (3000, 10000] at a
	// mean of 3000: t = (3000 - 1200)/(3700 - 1200) = 0.72.
	s, ok = ReadPromptSizes(map[float64]float64{1000: 0, 3000: 900, 10000: 1000, math.Inf(1): 1000}, 3000, 0)
	if !ok {
		t.Fatal("no sizes read")
	}
	nearRel(t, "body point", s.Points[0].Ratio*3000, 1000+0.72*2000, 1e-9)
	nearRel(t, "tail point", s.Points[1].Ratio*3000, 3000+0.72*7000, 1e-9)
}

// No histogram, no mean, or open mass with no window read no sizes; a mean
// past what the buckets hold is held at the nearer edge.
func TestReadPromptSizes_NoneWithoutAHistogram(t *testing.T) {
	for _, c := range []struct {
		h    map[float64]float64
		mean float64
	}{{nil, 2400}, {chunkedHistogram(), 0}, {chunkedHistogram(), math.NaN()},
		{map[float64]float64{2000: 990, math.Inf(1): 1000}, 1500}} {
		if _, ok := ReadPromptSizes(c.h, c.mean, 0); ok {
			t.Errorf("%v at mean %g read sizes", c.h, c.mean)
		}
	}
	s, ok := ReadPromptSizes(chunkedHistogram(), 1e6, 0)
	if !ok {
		t.Fatal("no sizes at a mean past the buckets")
	}
	// At t = 1 every point is on its upper edge.
	hi := 0.98*2000 + 0.015*10000 + 0.005*200000
	nearRel(t, "held at the upper edges", s.Points[2].Ratio, 200000/hi, 1e-12)
	g := s.OnGrid(2)
	if g.Points[1].Share != 0.015 || g.Points[0].Ratio != sigRound(s.Points[0].Ratio, 2) {
		t.Errorf("grid: %+v", g.Points[:3])
	}
}

// queueTailFleet is the worked fleet with sizes: 90% at half the mean, 8% at
// twice it, 2% at 15 times it, the last past an 8192-token budget at a
// 1000-token mean, on the given count of pods at imbalance f.
func queueTailFleet(pods int, f float64) TTFTFleet {
	fl := prefillOnly(3)
	fl.Prefill.Replicas, fl.Prefill.Imbalance = pods, f
	fl.Prefill.QueueTail = PromptSizes{N: 3, Budget: 8192}
	fl.Prefill.QueueTail.Points[0] = PromptSizePoint{Ratio: 0.5, Share: 0.9}
	fl.Prefill.QueueTail.Points[1] = PromptSizePoint{Ratio: 2, Share: 0.08}
	fl.Prefill.QueueTail.Points[2] = PromptSizePoint{Ratio: 15, Share: 0.02}
	return fl
}

// handParts is one pod's wait and stretched own time at utilization rho,
// worked from the normalized points: the queue's P(W > 0) = rho_b/(1 - rho_t)
// at Kingman's conditional mean on the body, the body stretched by
// 1/(1 - rho_t), the tail by 1/(1 - rho).
func handParts(p Prefill, rho float64) sizeBlock {
	ratio, share := p.QueueTail.normalized()
	work := p.PromptTokens / p.VP
	var pb, wb, sb2, wt float64
	for i, r := range ratio {
		if r*p.PromptTokens > p.QueueTail.Budget {
			wt += share[i] * r
			continue
		}
		pb, wb, sb2 = pb+share[i], wb+share[i]*r, sb2+share[i]*r*r
	}
	cs2 := sb2/pb/((wb/pb)*(wb/pb)) - 1
	bodyWork := work * wb / pb
	var own sizeOwn
	for i, r := range ratio {
		k := 1 / (1 - rho*wt)
		if r*p.PromptTokens > p.QueueTail.Budget {
			k = 1 / (1 - rho)
		}
		own.t = append(own.t, work*r*k)
		own.p = append(own.p, share[i])
	}
	own.sortByTime()
	return sizeBlock{wait: expWait(rho*wb/(1-rho*wt), 2*(1-rho)/((1+cs2)*bodyWork)), own: own}
}

// One pod: the mean is a + the stretched own time + the queue's
// Pollaczek-Khinchine mean for the body on the server the tail leaves,
// lambda_b E[S_b^2]/(2 (1 - rho_t)(1 - rho));
// the percentile is the quantile of the wait's convolution with the
// stretched points; with no load it is the measured size's own time.
func TestQueueTail_OnePodIsPollaczekKhinchine(t *testing.T) {
	fl := queueTailFleet(1, 0)
	p := fl.Prefill
	knee := mustTTFT(t, TTFTAt(fl, 1, 0)).PrefillKnee
	nearRel(t, "knee", knee, mustTTFT(t, TTFTAt(prefillOnly(3), 1, 0)).PrefillKnee, 0)
	work := p.PromptTokens / p.VP
	for _, frac := range []float64{0.2, 0.6, 0.95} {
		rate := frac * knee
		bl := handParts(p, rate*work)
		got := mustTTFT(t, TTFTAt(fl, rate, 0))
		nearRel(t, "mean", got.Seconds, p.FixedLatency+bl.mean(), 1e-9)
		nearRel(t, "engine wait", got.Parts.EngineWait, bl.mean()-work, 1e-9)
		if !got.HasFlag(PrefillQueueTail) || got.HasFlag(ChunkedTailShared) {
			t.Errorf("flags %v", got.Flags)
		}
		for _, q := range []float64{0.5, 0.9, 0.95} {
			v := mustTTFT(t, TTFTAt(fl, rate, q))
			nearRel(t, "quantile", v.Seconds, p.FixedLatency+bl.quantile(1-q), 1e-9)
		}
	}
	ratio, _ := p.QueueTail.normalized()
	v := mustTTFT(t, TTFTAt(fl, 0, 0.95))
	nearRel(t, "p95 at no load", v.Seconds, p.FixedLatency+work*ratio[1], 1e-9)
	if _, ok := TTFTAt(fl, 0.999*knee, 0.95).(TTFT); !ok {
		t.Error("refused under the knee")
	}
}

// simulateFleet is pods first-come pods, each request routed to pod k with
// probability shares[k] (Poisson thinning), its size drawn from the points,
// its work size/vp; a request's TTFT is its wait plus its own time
// stretched as the model stretches it at its pod's utilization. It returns
// the TTFTs past the first tenth, sorted.
func simulateFleet(p Prefill, rate float64, shares []float64, n int) []float64 {
	r := rand.New(rand.NewPCG(7, 11))
	ratio, share := p.QueueTail.normalized()
	work := p.PromptTokens / p.VP
	var wt float64
	for i, x := range ratio {
		if x*p.PromptTokens > p.QueueTail.Budget {
			wt += share[i] * x
		}
	}
	free := make([]float64, len(shares))
	var at float64
	out := make([]float64, 0, n)
	for i := range n {
		at += r.ExpFloat64() / rate
		u, k := r.Float64(), 0
		for ; k < len(shares)-1 && u >= shares[k]; k++ {
			u -= shares[k]
		}
		u, j := r.Float64(), 0
		for ; j < len(share)-1 && u >= share[j]; j++ {
			u -= share[j]
		}
		rho := rate * shares[k] * work
		stretch := 1 / (1 - rho*wt)
		if ratio[j]*p.PromptTokens > p.QueueTail.Budget {
			stretch = 1 / (1 - rho)
		}
		start := max(at, free[k])
		// The queue holds the body's work: a tail prompt, computed a
		// chunk a step, is not a residual the queue waits out.
		if ratio[j]*p.PromptTokens <= p.QueueTail.Budget {
			free[k] = start + work*ratio[j]/(1-rho*wt)
		}
		if i >= n/10 {
			out = append(out, start-at+work*ratio[j]*stretch)
		}
	}
	sort.Float64s(out)
	return out
}

// The price against a simulation of the pods it models: a first-come queue
// of the body's work on each pod's server less the tail's share, the pods at
// podShares of f, each request's own time stretched as the model's. The
// mean of the mixture and its p90 and p95 are within 8% of the simulated
// (5.5% the widest seen, one pod at p90); the exponential conditional wait
// is the approximation (exact at an exponential body).
func TestQueueTail_AgainstASimulation(t *testing.T) {
	for _, c := range []struct {
		pods int
		f    float64
	}{{1, 0}, {4, 1.3}} {
		fl := queueTailFleet(c.pods, c.f)
		p := fl.Prefill
		knee := mustTTFT(t, TTFTAt(fl, 1, 0)).PrefillKnee
		shares := podShares(max(c.f, 1), c.pods)
		for _, frac := range []float64{0.5, 0.8} {
			rate := frac * knee
			sim := simulateFleet(p, rate, shares, 400000)
			var sum float64
			for _, x := range sim {
				sum += x
			}
			got := mustTTFT(t, TTFTAt(fl, rate, 0))
			nearRel(t, "mean", got.Seconds-p.FixedLatency, sum/float64(len(sim)), 0.08)
			for _, q := range []float64{0.9, 0.95} {
				v := mustTTFT(t, TTFTAt(fl, rate, q))
				nearRel(t, "quantile", v.Seconds-p.FixedLatency, sim[int(q*float64(len(sim)))], 0.08)
			}
		}
	}
}

// Several pods: the figure is the pods' mixture by their requests, each at
// its own utilization, so it sits under the busiest pod's alone and above
// the pooled one's.
func TestQueueTail_MixesThePods(t *testing.T) {
	fl := queueTailFleet(4, 1.3)
	p := fl.Prefill
	knee := mustTTFT(t, TTFTAt(fl, 1, 0)).PrefillKnee
	rate := 0.7 * knee
	work := p.PromptTokens / p.VP
	shares := podShares(1.3, 4)
	mix := mixBlock{}
	for _, w := range shares {
		mix.parts = append(mix.parts, handParts(p, rate*w*work))
		mix.w = append(mix.w, w)
	}
	busiest := handParts(p, rate*shares[0]*work)
	for _, q := range []float64{0.5, 0.9, 0.95} {
		v := mustTTFT(t, TTFTAt(fl, rate, q))
		nearRel(t, "mixture quantile", v.Seconds, p.FixedLatency+mix.quantile(1-q), 1e-9)
		if !(v.Seconds < p.FixedLatency+busiest.quantile(1-q)) {
			t.Errorf("q %g: %g not under the busiest pod's %g", q, v.Seconds, p.FixedLatency+busiest.quantile(1-q))
		}
	}
	nearRel(t, "mean", mustTTFT(t, TTFTAt(fl, rate, 0)).Seconds, p.FixedLatency+mix.mean(), 1e-9)
}

// Off, a fleet prices as before to the bit; on, processor sharing's price
// and the chunked tail are not read, past MaxPSPromptCV or under it.
func TestQueueTail_TakesThePlaceOfBothQueues(t *testing.T) {
	fl := queueTailFleet(1, 0)
	knee := mustTTFT(t, TTFTAt(fl, 1, 0)).PrefillKnee
	for _, cv := range []float64{0.5, 3} {
		a := fl
		a.Prefill.PromptCV = cv
		b := a
		b.ProcessorSharing = true
		b.Prefill.ChunkedTail = PromptBody{Cut: 10000, CV: 1, RequestShare: 0.98, WorkShare: 0.7}
		for _, q := range []float64{0, 0.9} {
			x, y := mustTTFT(t, TTFTAt(a, 0.7*knee, q)), mustTTFT(t, TTFTAt(b, 0.7*knee, q))
			nearRel(t, "with processor sharing and a body", y.Seconds, x.Seconds, 0)
		}
	}
	plain := prefillOnly(3)
	withZero := plain
	withZero.Prefill.QueueTail = PromptSizes{}
	for _, q := range []float64{0, 0.9} {
		x, y := mustTTFT(t, TTFTAt(plain, 10, q)), mustTTFT(t, TTFTAt(withZero, 10, q))
		if x.Seconds != y.Seconds || !slices.Equal(x.Flags, y.Flags) {
			t.Errorf("zero sizes moved the figure: %v %v", x, y)
		}
	}
}

// Sizes no histogram could read are the caller's mistake.
func TestQueueTail_RefusesInvalidSizes(t *testing.T) {
	good := queueTailFleet(1, 0).Prefill.QueueTail
	for _, f := range []func(*PromptSizes){
		func(s *PromptSizes) { s.Budget = 0 }, func(s *PromptSizes) { s.Budget = math.Inf(1) },
		func(s *PromptSizes) { s.N = MaxPromptSizePoints + 1 },
		func(s *PromptSizes) { s.Points[1].Share = -1 }, func(s *PromptSizes) { s.Points[0].Ratio = math.NaN() },
		func(s *PromptSizes) { s.N = 0 },
	} {
		s := good
		f(&s)
		fl := prefillOnly(1)
		fl.Prefill.QueueTail = s
		if !isRefusal(TTFTAt(fl, 1, 0), InvalidInput) {
			t.Errorf("%+v: %v", s, TTFTAt(fl, 1, 0))
		}
	}
}
