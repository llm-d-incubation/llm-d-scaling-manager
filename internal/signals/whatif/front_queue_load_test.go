package whatif

import (
	"math"
	"math/rand/v2"
	"sort"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// lawWindow is a window of 40 cycles of frontQueueRows on the load path.
func lawWindow() *FrontQueueWindow {
	w := &FrontQueueWindow{}
	for c := range 40 {
		w.Note(frontQueueRows(c, true, func(u, _ float64) float64 { return 0.05 + 0.2*u/(1-u) }))
	}
	return w
}

// The whole-prompt histogram's mass past its last bound is read up to the
// context window: without one the law is refused, with one it is fitted and
// no whole-prompt point sits past the window.
func TestFrontQueueWindow_ReadsTheWholePromptToTheContext(t *testing.T) {
	w := &FrontQueueWindow{}
	for c := range 40 {
		rows := frontQueueRows(c, true, func(u, _ float64) float64 { return 0.05 + 0.2*u/(1-u) })
		for i := range rows {
			r := rows[i].RequestRate
			// A mean the buckets hold (about 276k against 225k-433k).
			rows[i].AvgInputTokensRecent *= 3
			rows[i].PromptTokensBuckets = []domain.LengthBucket{{UpperBound: 100000, Rate: 0.5 * r},
				{UpperBound: 200000, Rate: 0.8 * r}, {UpperBound: 1e6, Rate: r}, {UpperBound: math.Inf(1), Rate: 1.2 * r}}
		}
		w.Note(rows)
	}
	if _, ok := w.Law(0); ok {
		t.Error("open mass with no context window read a law")
	}
	const ctx = 1 << 20
	q, ok := w.Law(ctx)
	if !ok {
		t.Fatal("no law with the context window")
	}
	if q.Whole.N != 4 {
		t.Errorf("whole-prompt points %d, want 4", q.Whole.N)
	}
	ratio, _ := q.Whole.normalized()
	if top := ratio[len(ratio)-1] * q.WholeMean; !(top > 1e6) || !(top <= ctx) {
		t.Errorf("top whole-prompt point %g tokens, want in (1e6, %d]", top, ctx)
	}
}

// The per-pod load mixture holds the rows' measured ratios: each row's
// load-path busy share and request rate over the window's per-pod means
// (not its own cycle's), at its share of the requests. Merging keeps the total share and the
// request-weighted mean ratios exactly, keeps the points in increasing
// load, and gives the top tenth of the requests its own points; the
// reported quantiles and hot share are the rows' own.
func TestFrontQueueWindow_ReadsThePerPodLoadMixture(t *testing.T) {
	w := lawWindow()
	q, ok := w.Law(0)
	if !ok {
		t.Fatal("no law")
	}
	type pt struct{ load, rate, w float64 }
	all := make([]domain.ReplicaMetrics, 0, 240)
	for c := range 40 {
		all = append(all, frontQueueRows(c, true, func(u, _ float64) float64 { return u })...)
	}
	// The window's per-pod means: over every row of every cycle (the
	// cycles' own means differ, so a cycle's mean would read other ratios).
	var su, sr float64
	for _, rm := range all {
		su += rm.KVTransferRates[0].SecondsRate
		sr += rm.RequestRate
	}
	n := float64(len(all))
	pts := make([]pt, 0, len(all))
	var tot, hot, meanLoad, meanRate float64
	for _, rm := range all {
		r := rm.RequestRate
		p := pt{load: rm.KVTransferRates[0].SecondsRate * n / su, rate: r * n / sr, w: r}
		pts = append(pts, p)
		tot += r
		meanLoad += r * p.load
		meanRate += r * p.rate
		if r*rm.AvgPrefillTime >= 1 {
			hot += r
		}
	}
	meanLoad, meanRate = meanLoad/tot, meanRate/tot
	sort.SliceStable(pts, func(i, j int) bool { return pts[i].load < pts[j].load })
	quant := func(level float64) float64 {
		var acc float64
		for _, p := range pts {
			acc += p.w / tot
			if acc >= level {
				return p.load
			}
		}
		return pts[len(pts)-1].load
	}

	if q.NLoads <= loadPartPoints || q.NLoads > MaxLoadPoints {
		t.Fatalf("%d load points, want (%d, %d]", q.NLoads, loadPartPoints, MaxLoadPoints)
	}
	var share, gotLoad, gotRate float64
	above := 0
	for i, p := range q.Loads[:q.NLoads] {
		share += p.Share
		gotLoad += p.Share * p.Load
		gotRate += p.Share * p.Rate
		if p.Load > quant(0.9) {
			above++
		}
		if i > 0 && !(p.Load >= q.Loads[i-1].Load) {
			t.Errorf("point %d load %g after %g", i, p.Load, q.Loads[i-1].Load)
		}
	}
	nearRel(t, "share", share, 1, 1e-12)
	nearRel(t, "mean load ratio", gotLoad, meanLoad, 1e-12)
	nearRel(t, "mean rate ratio", gotRate, meanRate, 1e-12)
	// The top tenth of the requests has its own points: equal-share merging
	// of all the rows into as many would leave it about 3.
	if above < loadPartPoints/2 {
		t.Errorf("%d points above the p90 load %g", above, quant(0.9))
	}
	for k, level := range loadQuantileLevels {
		nearRel(t, "load quantile", q.LoadQuantiles[k], quant(level), 1e-12)
	}
	nearRel(t, "hot share", q.HotShare, hot/tot, 1e-12)
	if !(q.Loads[q.NLoads-1].Load > q.LoadQuantiles[1]) {
		t.Errorf("top point %g not above the p90 %g", q.Loads[q.NLoads-1].Load, q.LoadQuantiles[1])
	}
}

// A cycle in which the whole fleet runs hot keeps its weight: with every pod
// of a cycle alike, half the cycles at twice the others' rate and load
// path, the mixture reads the hot cycles' pods at 4/3 of the window's
// per-pod mean and the others at 2/3 (a cycle's own mean would read 1 for
// every pod), the hot ones holding 2/3 of the requests.
func TestFrontQueueWindow_HotCyclesKeepTheirWeight(t *testing.T) {
	w := &FrontQueueWindow{}
	for c := range 40 {
		rows := frontQueueRows(c, true, func(u, _ float64) float64 { return 0.05 + 0.2*u/(1-u) })
		k := 1.0 + float64(c%2)
		for i := range rows {
			u := 0.2 * k
			rows[i].RequestRate = k
			rows[i].KVTransferRates[0].SecondsRate = u
			rows[i].AvgQueueTime = 0.05 + 0.2*u/(1-u)
		}
		w.Note(rows)
	}
	q, ok := w.Law(0)
	if !ok {
		t.Fatal("no law")
	}
	// A merged run may straddle the two levels, so the points are checked
	// by their ends and their request-weighted mean, (1/3)(2/3) + (2/3)(4/3).
	var mean float64
	for _, p := range q.Loads[:q.NLoads] {
		mean += p.Share * p.Load
		if math.Abs(p.Load-p.Rate) > 1e-9 {
			t.Errorf("point at load %g, rate %g", p.Load, p.Rate)
		}
	}
	nearRel(t, "mean load ratio", mean, 10.0/9, 1e-12)
	nearRel(t, "coolest point", q.Loads[0].Load, 2.0/3, 1e-12)
	nearRel(t, "hottest point", q.Loads[q.NLoads-1].Load, 4.0/3, 1e-12)
}

// mergeLoads holds the runs to n points, keeping the share and the mean
// ratios, and leaves fewer points alone.
func TestMergeLoads_KeepsShareAndMeans(t *testing.T) {
	pts := []LoadPoint{{Load: 0.5, Rate: 0.6, Share: 0.1}, {Load: 0.8, Rate: 0.9, Share: 0.2}, {Load: 1, Rate: 1, Share: 0.3}, {Load: 1.4, Rate: 1.2, Share: 0.25}, {Load: 2, Rate: 1.6, Share: 0.15}}
	got := mergeLoads(pts, 2)
	if len(got) != 2 {
		t.Fatalf("%d points", len(got))
	}
	var s, l, r float64
	for _, p := range got {
		s, l, r = s+p.Share, l+p.Share*p.Load, r+p.Share*p.Rate
	}
	nearRel(t, "share", s, 1, 1e-12)
	nearRel(t, "load", l, 0.05+0.16+0.3+0.35+0.3, 1e-12)
	nearRel(t, "rate", r, 0.06+0.18+0.3+0.3+0.24, 1e-12)
	if same := mergeLoads(pts, 8); len(same) != len(pts) {
		t.Errorf("%d points from %d with room for 8", len(same), len(pts))
	}
	if mergeLoads(nil, 4) != nil {
		t.Error("points from none")
	}
}

// With a per-pod load mixture each point is a pod at its ratios of the
// priced rate's per-pod figures: its queue at the law's mean at its own load
// (in its quarter's shape), its own time stretched at its utilization held
// at the plan's busiest pod's. The mean is the points' weighted sum, the
// percentiles are those a Monte Carlo draw of the mixture agrees with.
func TestQueueTail_PricesThePerPodLoadMixture(t *testing.T) {
	fq, ok := lawWindow().Law(0)
	if !ok {
		t.Fatal("no law")
	}
	fq.Loads, fq.NLoads = [MaxLoadPoints]LoadPoint{{Load: 0.6, Rate: 0.7, Share: 0.6}, {Load: 1.9, Rate: 1.8, Share: 0.4}}, 2
	const pods, f = 4, 1.3
	fl := queueTailFleet(pods, f)
	fl.Prefill.FrontQueue = fq
	p := fl.Prefill
	work := p.PromptTokens / p.VP
	top := podShares(f, pods)[0]
	// The busiest pod of the plan at 0.8: the hot point, at 1.8/1.3 of it
	// (1.1 unheld), is held there.
	rate := 0.8 / (top * work)
	// The law's x at the per-pod mean is 0.3, so the points' x (0.18, 0.57)
	// sit under the law's cap and in quarters apart from the mean's, the top
	// quarter in a shape of its own.
	fq.LoadPerRequest = 0.3 / (rate / pods)
	fq.Edges = [frontQueueBins - 1]float64{0.25, 0.4, 0.5}
	var wide PromptSizes
	wide.N, wide.Points[0], wide.Points[1] = 2, PromptSizePoint{Ratio: 0.2, Share: 0.8}, PromptSizePoint{Ratio: 4.2, Share: 0.2}
	fq.Shapes[frontQueueBins-1] = wide
	fl.Prefill.FrontQueue = fq
	front := fq.Whole.discrete(fq.WholeMean)
	for i := range front.t {
		front.t[i] = fq.FrontA + fq.FrontB*front.t[i]
	}
	type part struct{ front, queue, own sizeOwn }
	parts := make([]part, 0, fq.NLoads)
	var mean float64
	for _, lp := range fq.Loads[:fq.NLoads] {
		rho := min(rate/pods*lp.Rate*work, 0.8)
		own := handParts(p, rho).own
		x := lp.Load * rate / pods * fq.LoadPerRequest
		queue := fq.shapeAt(x).discrete(fq.queueMean(x))
		parts = append(parts, part{front, queue, own})
		mean += lp.Share * (front.mean() + queue.mean() + own.mean())
	}
	got := mustTTFT(t, TTFTAt(fl, rate, 0))
	nearRel(t, "mean", got.Seconds, p.FixedLatency+mean, 1e-9)

	r := rand.New(rand.NewPCG(7, 13))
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
		k := 0
		if r.Float64() >= fq.Loads[0].Share {
			k = 1
		}
		sim[i] = draw(parts[k].front) + draw(parts[k].queue) + draw(parts[k].own)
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
