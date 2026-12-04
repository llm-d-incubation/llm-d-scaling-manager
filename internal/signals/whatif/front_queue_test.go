package whatif

import (
	"math"
	"math/rand/v2"
	"sort"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// frontQueueRows is one cycle of synthetic prefill rows: pod i at request
// rate r_i, whole prompt I_i, load-path busy share u_i (when load), prefill
// time P_i, front 0.35 s + 3 us a whole token, and the queue the given law
// of the row.
func frontQueueRows(cycle int, load bool, queue func(u, l float64) float64) []domain.ReplicaMetrics {
	rows := make([]domain.ReplicaMetrics, 0, 6)
	for i := range 6 {
		x := float64((cycle*7+i*3)%17) / 17
		r := 1 + 3*x
		il := 60000 + 80000*float64((cycle+i)%5)/5
		u := 0.05 + 0.7*x
		p := 0.6 + 0.3*x
		q := queue(u, r*p)
		rm := domain.ReplicaMetrics{Ready: true, RequestRate: r, RequestRateKnown: true, AvgTTFT: 0.35 + 3e-6*il + q + p,
			AvgTTFTKnown: true, AvgQueueTime: q, AvgQueueTimeKnown: true, AvgPrefillTime: p, AvgPrefillTimeKnown: true,
			AvgInputTokensRecent: il, PrefillComputedTokenRate: 2500 * r, PrefillComputedTokenRateKnown: true,
			PromptTokensBuckets: []domain.LengthBucket{{UpperBound: 50000, Rate: 0}, {UpperBound: 100000, Rate: 0.6 * r},
				{UpperBound: 200000, Rate: r}, {UpperBound: math.Inf(1), Rate: r}},
			QueueTimeBuckets: []domain.LatencyBucket{{UpperBound: 0.01, Rate: 0.5 * r}, {UpperBound: 0.5, Rate: 0.8 * r},
				{UpperBound: 2, Rate: r}, {UpperBound: math.Inf(1), Rate: r}}}
		if load {
			rm.KVTransferRates = []domain.KVTransferRate{{Kind: domain.KVTransferOffloadLoad, ByteRate: 1e9 * u, SecondsRate: u}}
		}
		rows = append(rows, rm)
	}
	return rows
}

// The laws recover the front's line, and the queue's form where it is the
// truth: the load path's u/(1 - u) with the load series, the occupancy's
// quadratic without it; the chosen form has the lower error.
func TestFrontQueueWindow_FitsTheLaws(t *testing.T) {
	w := &FrontQueueWindow{}
	for c := range 40 {
		w.Note(frontQueueRows(c, true, func(u, _ float64) float64 { return 0.05 + 0.2*u/(1-u) }))
	}
	q, ok := w.Law(0)
	if !ok {
		t.Fatal("no law")
	}
	nearRel(t, "front a", q.FrontA, 0.35, 1e-6)
	nearRel(t, "front b", q.FrontB, 3e-6, 1e-6)
	if q.Form != QueueLawLoadPath || !(q.SSEA <= q.SSEB) {
		t.Errorf("form %s, errors %g / %g", q.Form, q.SSEA, q.SSEB)
	}
	nearRel(t, "q0", q.Q0, 0.05, 1e-6)
	nearRel(t, "q1", q.Q1, 0.2, 1e-6)
	if q.Rows != 240 || q.Whole.N != 2 {
		t.Errorf("rows %d, whole points %d", q.Rows, q.Whole.N)
	}

	w = &FrontQueueWindow{}
	for c := range 40 {
		w.Note(frontQueueRows(c, false, func(_, l float64) float64 { return 0.1 + 0.05*l + 0.02*l*l }))
	}
	q, ok = w.Law(0)
	if !ok {
		t.Fatal("no law without the load path")
	}
	if q.Form != QueueLawOccupancy || q.SSEA != -1 {
		t.Errorf("form %s, load error %g", q.Form, q.SSEA)
	}
	nearRel(t, "q2", q.Q2, 0.02, 1e-6)
	nearRel(t, "mean at L 2", q.queueMean(2), 0.1+0.1+0.08, 1e-6)

	if _, ok := (&FrontQueueWindow{}).Law(0); ok {
		t.Error("an empty window read a law")
	}
	if _, ok := (*FrontQueueWindow)(nil).Law(0); ok {
		t.Error("a nil window read a law")
	}
}

// compress keeps the mass and the mean, and convolve is the discrete sum.
func TestConvolve_KeepsMassAndMean(t *testing.T) {
	a := sizeOwn{t: []float64{0, 1, 3}, p: []float64{0.5, 0.3, 0.2}}
	b := sizeOwn{t: []float64{0.5, 2}, p: []float64{0.9, 0.1}}
	c := convolve(a, b, 100)
	nearRel(t, "mean", c.mean(), a.mean()+b.mean(), 1e-12)
	if len(c.t) != 6 {
		t.Errorf("%d points", len(c.t))
	}
	d := convolve(a, b, 3)
	nearRel(t, "compressed mean", d.mean(), a.mean()+b.mean(), 1e-12)
	var m float64
	for _, p := range d.p {
		m += p
	}
	nearRel(t, "mass", m, 1, 1e-12)
	if len(d.t) > 3 {
		t.Errorf("%d points after compress to 3", len(d.t))
	}
}

// With the laws, a pod's TTFT is a + front + queue + the stretched own time:
// its mean the parts' sum, and each percentile one a Monte Carlo draw of the
// three independent parts agrees is that percentile (the share above it at
// most 1 - q, the share at or above it at least 1 - q, within 0.005: the
// parts are discrete, so a percentile sits on a point).
func TestQueueTail_FrontAndQueueConvolved(t *testing.T) {
	w := &FrontQueueWindow{}
	for c := range 40 {
		w.Note(frontQueueRows(c, true, func(u, _ float64) float64 { return 0.05 + 0.2*u/(1-u) }))
	}
	fq, ok := w.Law(0)
	if !ok {
		t.Fatal("no law")
	}
	// One pod at the mean load: the mixture of one point.
	fq.Loads, fq.NLoads = [MaxLoadPoints]LoadPoint{{Load: 1, Rate: 1, Share: 1}}, 1
	fl := queueTailFleet(1, 0)
	fl.Prefill.FrontQueue = fq
	// The load path at a busy share of 0.4.
	rate := 0.4 / fq.LoadPerRequest
	p := fl.Prefill
	own := handParts(p, rate*p.PromptTokens/p.VP).own
	front := fq.Whole.discrete(fq.WholeMean)
	for i := range front.t {
		front.t[i] = fq.FrontA + fq.FrontB*front.t[i]
	}
	x := rate * fq.LoadPerRequest
	queue := fq.shapeAt(x).discrete(fq.queueMean(x))
	got := mustTTFT(t, TTFTAt(fl, rate, 0))
	nearRel(t, "mean", got.Seconds, p.FixedLatency+front.mean()+queue.mean()+own.mean(), 1e-9)
	if !got.HasFlag(PrefillQueueTail) {
		t.Errorf("flags %v", got.Flags)
	}
	r := rand.New(rand.NewPCG(3, 5))
	draw := func(o sizeOwn) float64 {
		u := r.Float64()
		for i, pi := range o.p {
			if u < pi {
				return o.t[i]
			}
			u -= pi
		}
		return o.t[len(o.t)-1]
	}
	const n = 200000
	sim := make([]float64, n)
	for i := range sim {
		sim[i] = draw(front) + draw(queue) + draw(own)
	}
	sort.Float64s(sim)
	for _, q := range []float64{0.5, 0.9, 0.95} {
		v := mustTTFT(t, TTFTAt(fl, rate, q)).Seconds - p.FixedLatency
		above := float64(n-sort.SearchFloat64s(sim, v*(1+1e-9))) / n
		atOrAbove := float64(n-sort.SearchFloat64s(sim, v*(1-1e-9))) / n
		if !(above <= 1-q+0.005) || !(atOrAbove >= 1-q-0.005) {
			t.Errorf("q %g: %g has %g above and %g at or above", q, v, above, atOrAbove)
		}
	}
}
