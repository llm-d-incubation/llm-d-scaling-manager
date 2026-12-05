package whatif

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// v3Plan is the queue-tail fleet with fq and V3 on, as a plan at a rate that
// holds its busiest pod at 0.5, and the rate.
func v3Plan(t *testing.T, fq FrontQueue) (prefillPlan, float64) {
	t.Helper()
	fl := queueTailFleet(4, 1.3)
	fl.Prefill.FrontQueue, fl.Prefill.V3 = fq, true
	pf, u := fl.Prefill.check()
	if u != nil {
		t.Fatalf("plan refused: %v", u)
	}
	rate := 0.5 / (podShares(1.3, 4)[0] * fl.Prefill.PromptTokens / fl.Prefill.VP)
	return pf.atRate(rate), rate
}

// tailStats is the side's mean and p90 at rate.
func tailStats(t *testing.T, pl prefillPlan, rate float64) (float64, float64) {
	t.Helper()
	q, ok := pl.queueTail(rate, false)
	if !ok {
		t.Fatal("no queue tail")
	}
	return q.pods.mean(), q.pods.quantile(0.1)
}

// tailVariance is the side's variance at rate.
func tailVariance(t *testing.T, pl prefillPlan, rate float64) float64 {
	t.Helper()
	q, ok := pl.queueTail(rate, false)
	if !ok {
		t.Fatal("no queue tail")
	}
	var m, m2 float64
	for k, b := range q.pods.parts {
		for i, x := range b.own.t {
			m += q.pods.w[k] * b.own.p[i] * x
			m2 += q.pods.w[k] * b.own.p[i] * x * x
		}
	}
	return m2 - m*m
}

// v3Law is lawWindow's law read by LawV3.
func v3Law(t *testing.T) FrontQueue {
	t.Helper()
	fq, ok := lawWindow().LawV3(0)
	if !ok || !fq.V3 || fq.Form != QueueLawJoint {
		t.Fatalf("no v3 law: %v %v %s", ok, fq.V3, fq.Form)
	}
	return fq
}

// The joint law never falls as a load rises: on rows whose queue is a
// quadratic in the occupancy with a falling left arm (v2's form B fits it
// with q1 < 0, and reads more queue at no load than at the fit's middle),
// every load coefficient of the joint law is at or above 0 and its mean is
// non-decreasing in the occupancy.
func TestLawV3_TheQueueNeverFallsWithTheLoad(t *testing.T) {
	w := &FrontQueueWindow{}
	for c := range 40 {
		w.Note(frontQueueRows(c, false, func(_, l float64) float64 { return 0.9 - 0.8*l + 0.2*l*l }))
	}
	v2, ok := w.Law(0)
	if !ok || v2.Form != QueueLawOccupancy || !(v2.Q1 < 0) || !(v2.queueMean(0) > v2.queueMean(2)) {
		t.Fatalf("v2's law: %v %s q1 %g, at 0 %g, at 2 %g: the premise does not hold", ok, v2.Form, v2.Q1,
			v2.queueMean(0), v2.queueMean(2))
	}
	fq, ok := w.LawV3(0)
	if !ok {
		t.Fatal("no v3 law")
	}
	if fq.Q1 < 0 || fq.Q2 < 0 || fq.Q3 < 0 {
		t.Errorf("load coefficients %g %g %g, want all >= 0", fq.Q1, fq.Q2, fq.Q3)
	}
	prev := -1.0
	for l := 0.0; l <= 4; l += 0.05 {
		m := fq.jointMean(l, 0)
		if m < prev-1e-15 {
			t.Fatalf("the queue falls at L %g: %g after %g", l, m, prev)
		}
		prev = m
	}
}

// The joint law recovers a queue that rises with both the occupancy and the
// load path's busy share, where both are read.
func TestLawV3_RecoversAJointLaw(t *testing.T) {
	w := &FrontQueueWindow{}
	for c := range 40 {
		w.Note(frontQueueRows(c, true, func(u, l float64) float64 { return 0.05 + 0.03*l + 0.2*u/(1-u) }))
	}
	fq, ok := w.LawV3(0)
	if !ok {
		t.Fatal("no v3 law")
	}
	for _, c := range []struct {
		name      string
		got, want float64
	}{{"q0", fq.Q0, 0.05}, {"q1", fq.Q1, 0.03}, {"q2", fq.Q2, 0}, {"q3", fq.Q3, 0.2}} {
		if math.Abs(c.got-c.want) > 1e-6 {
			t.Errorf("%s %g, want %g", c.name, c.got, c.want)
		}
	}
	for i := range fq.NLoads {
		if !(fq.Loads[i].Tier > 0) {
			t.Fatalf("point %d holds no tier ratio", i)
		}
	}
}

// The occupancy form's law is read at a rank's requests times the prefill
// time it was fitted on, which holds a's intercept and not its overhead (the
// front): two prefill sides with the same intercept, one with a 0.5 s
// overhead in a, price the same TTFT.
func TestMeasuredTail_ReadsTheOccupancyAtTheFittedPrefillTime(t *testing.T) {
	occ := &FrontQueueWindow{}
	for c := range 40 {
		occ.Note(frontQueueRows(c, false, func(_, l float64) float64 { return 0.1 + 0.05*l + 0.2*l*l }))
	}
	fb, ok := occ.Law(0)
	if !ok || fb.Form != QueueLawOccupancy {
		t.Fatalf("no occupancy law: %v %s", ok, fb.Form)
	}
	fl := queueTailFleet(4, 1.3)
	fl.Prefill.FrontQueue = fb
	rate := 0.7 / (podShares(1.3, 4)[0] * fl.Prefill.PromptTokens / fl.Prefill.VP)
	price := func(a, overhead float64) (float64, float64) {
		fl.Prefill.FixedLatency, fl.Prefill.FixedOverhead = a, overhead
		return mustTTFT(t, TTFTAt(fl, rate, 0)).Seconds, mustTTFT(t, TTFTAt(fl, rate, 0.9)).Seconds
	}
	m0, p0 := price(0.3, 0)
	m1, p1 := price(0.8, 0.5)
	nearRel(t, "mean", m1, m0, 1e-12)
	nearRel(t, "p90", p1, p0, 1e-12)
}

// 1. The prompt term moves no mean and widens the tail: the rest's prompt
// slope rides on the front's whole-prompt points.
func TestV3_ThePromptTermWidensAndKeepsTheMean(t *testing.T) {
	pl, rate := v3Plan(t, v3Law(t))
	m0, p0 := tailStats(t, pl, rate)
	pl.promptSlope = 5e-6
	m1, p1 := tailStats(t, pl, rate)
	nearRel(t, "mean", m1, m0, 1e-9)
	if !(p1 > p0*1.01) {
		t.Errorf("p90 %g with the prompt term, %g without: not wider", p1, p0)
	}
}

// 2. The decode pod's TTFT in its measured shape moves no mean and widens
// the tail; with no shape read it adds nothing.
func TestV3_TheDecodeShapeWidensAndKeepsTheMean(t *testing.T) {
	fq := v3Law(t)
	pl, rate := v3Plan(t, fq)
	pl.decodeMean = 0.4
	pl0 := pl
	m0, p0 := tailStats(t, pl, rate)
	sh, ok := ReadPromptSizes(map[float64]float64{0.2: 0.3, 0.5: 0.8, 1: 0.95, 2: 1, math.Inf(1): 1}, 0.4, 0)
	if !ok {
		t.Fatal("no decode shape")
	}
	fq.DecodeShape = sh
	pl, _ = v3Plan(t, fq)
	pl.decodeMean = 0.4
	m1, p1 := tailStats(t, pl, rate)
	nearRel(t, "mean", m1, m0, 1e-9)
	if v0, v1 := tailVariance(t, pl0, rate), tailVariance(t, pl, rate); !(v1 > v0) {
		t.Errorf("variance %g with the decode shape, %g without (p90 %g, %g): not wider", v1, v0, p1, p0)
	}
}

// 3. Ranking the queue with the prompt moves no mean and widens the tail.
func TestV3_TheQueueRankWidensAndKeepsTheMean(t *testing.T) {
	fq := v3Law(t)
	fq.QueueRank = 0
	pl, rate := v3Plan(t, fq)
	m0, p0 := tailStats(t, pl, rate)
	fq.QueueRank = 1
	pl, _ = v3Plan(t, fq)
	m1, p1 := tailStats(t, pl, rate)
	nearRel(t, "mean", m1, m0, 1e-9)
	if !(p1 > p0) {
		t.Errorf("p90 %g ranked, %g independent: not wider", p1, p0)
	}
}

// With V3 off, a v3 law is not read by the v3 pricing: the plan prices as
// the queue-tail does.
func TestV3_OffPricesAsTheQueueTail(t *testing.T) {
	fq := v3Law(t)
	pl, rate := v3Plan(t, fq)
	pl.promptSlope, pl.decodeMean = 5e-6, 0.4
	on, _ := pl.queueTail(rate, false)
	pl.p.V3 = false
	off, _ := pl.queueTail(rate, false)
	if math.Abs(on.pods.quantile(0.1)-off.pods.quantile(0.1)) < 1e-9 {
		t.Error("V3 off priced the v3 tail")
	}
}

// Below FrontQueueMinRows rows that read their whole-prompt, queue, prefill
// and TTFT histograms, the queue's rank is the prior, flagged, and the
// figure's flag says so.
func TestLawV3_TheRankIsThePriorWithoutRows(t *testing.T) {
	fq := v3Law(t)
	if !fq.QueueRankPrior || fq.QueueRank != queueRankPrior || fq.QueueRankRows != 0 {
		t.Errorf("rank %g on %d rows, prior %v: want the prior", fq.QueueRank, fq.QueueRankRows, fq.QueueRankPrior)
	}
	fl := queueTailFleet(4, 1.3)
	fl.Prefill.FrontQueue, fl.Prefill.V3 = fq, true
	rate := 0.5 / (podShares(1.3, 4)[0] * fl.Prefill.PromptTokens / fl.Prefill.VP)
	got := mustTTFT(t, TTFTAt(fl, rate, 0.9))
	if !slices.Contains(got.Flags, QueueRankPrior) || !slices.Contains(got.Flags, PrefillV3) {
		t.Errorf("flags %v: want %s and %s", got.Flags, QueueRankPrior, PrefillV3)
	}
}

// fitQueueRank recovers the co-monotone weight of rows whose TTFT histogram
// is the mixture at that weight, held to [0, 1].
func TestFitQueueRank_RecoversTheWeight(t *testing.T) {
	const frontB = 4e-6
	bounds := []float64{0.5, 0.8, 1, 1.3, 1.6, 2, 2.5, 3, 4, 6}
	for _, c := range [][2]float64{{0, 0}, {0.35, 0.35}, {0.8, 0.8}, {1, 1}, {1.5, 1}, {-0.5, 0}} {
		truth, want := c[0], c[1]
		rows := make([]frontQueueRow, 0, 40)
		for i := range 40 {
			x := float64(i%7) / 7
			r := frontQueueRow{rate: 1 + x, front: 0.5 + 0.1*x, queue: 0.1 + 0.2*x, prefill: 0.6, whole: 80000,
				promptBuckets:  map[float64]float64{40000: 0.2, 80000: 0.6, 160000: 0.95, 320000: 1, math.Inf(1): 1},
				queueBuckets:   map[float64]float64{0.01: 0.4, 0.1: 0.6, 0.5: 0.9, 2: 1, math.Inf(1): 1},
				prefillBuckets: map[float64]float64{0.3: 0.2, 0.6: 0.6, 1: 0.9, 2: 1, math.Inf(1): 1}}
			ps, _ := ReadPromptSizes(r.promptBuckets, r.whole, 0)
			front := ps.discrete(r.whole)
			for k := range front.t {
				front.t[k] = r.front + frontB*(front.t[k]-r.whole)
			}
			qd, _ := partOf(r.queueBuckets, r.queue)
			pd, _ := partOf(r.prefillBuckets, r.prefill)
			ind := convolve(convolve(front, qd, frontQueuePoints), pd, 4*frontQueuePoints)
			com := convolve(comonotone(front, qd).compress(frontQueuePoints), pd, 4*frontQueuePoints)
			for _, b := range bounds {
				share := (1-truth)*ind.atOrUnder(b) + truth*com.atOrUnder(b)
				r.ttft = append(r.ttft, domain.LatencyBucket{UpperBound: b, Rate: share * r.rate})
			}
			r.ttft = append(r.ttft, domain.LatencyBucket{UpperBound: math.Inf(1), Rate: r.rate})
			rows = append(rows, r)
		}
		got, n := fitQueueRank(rows, frontB, 0)
		if n != len(rows) || math.Abs(got-want) > 1e-9 {
			t.Errorf("weight %g on %d rows from %g, want %g (held to [0, 1]) on %d", got, n, truth, want, len(rows))
		}
	}
}

// NoteDecode pools the decode rows' TTFT histograms into LawV3's decode
// shape; a window with none reads no shape.
func TestLawV3_ReadsTheDecodeShape(t *testing.T) {
	w := lawWindow()
	if fq, _ := w.LawV3(0); fq.DecodeShape.N != 0 {
		t.Fatalf("a decode shape with no decode row: %d points", fq.DecodeShape.N)
	}
	for i := range 10 {
		w.NoteDecode([]domain.ReplicaMetrics{{Ready: true, RequestRate: 2, RequestRateKnown: true, AvgTTFT: 0.4,
			AvgTTFTKnown: true, TTFTBuckets: []domain.LatencyBucket{{UpperBound: 0.2, Rate: 0.6}, {UpperBound: 0.5, Rate: 1.6},
				{UpperBound: 1, Rate: 1.9}, {UpperBound: 4, Rate: 2}, {UpperBound: math.Inf(1), Rate: 2}}}}, time.Unix(int64(60*i), 0))
	}
	fq, ok := w.LawV3(0)
	if !ok || fq.DecodeShape.N == 0 {
		t.Fatalf("no decode shape: %v %d", ok, fq.DecodeShape.N)
	}
	d := fq.DecodeShape.discrete(0.4)
	nearRel(t, "decode mean", d.mean(), 0.4, 1e-9)
}

// End to end, priceOne hands the decode pod's priced TTFT to the side: with
// a measured decode TTFT and its shape, the p90 moves and the mean does not.
func TestV3_PriceOneSpreadsTheDecodeTTFT(t *testing.T) {
	fq := v3Law(t)
	fl := queueTailFleet(4, 1.3)
	fl.DecodeTTFT = DecodeTTFT{Seconds: 3, PromptTokens: fl.Prefill.PromptTokens}
	rate := 0.5 / (podShares(1.3, 4)[0] * fl.Prefill.PromptTokens / fl.Prefill.VP)
	price := func(q FrontQueue) (float64, float64) {
		fl.Prefill.FrontQueue, fl.Prefill.V3 = q, true
		return mustTTFT(t, TTFTAt(fl, rate, 0)).Seconds, mustTTFT(t, TTFTAt(fl, rate, 0.9)).Seconds
	}
	m0, p0 := price(fq)
	sh, ok := ReadPromptSizes(map[float64]float64{1: 0.3, 2.5: 0.7, 5: 0.9, 10: 0.99, 20: 1, math.Inf(1): 1}, 3, 0)
	if !ok {
		t.Fatal("no decode shape")
	}
	fq.DecodeShape = sh
	m1, p1 := price(fq)
	nearRel(t, "mean", m1, m0, 1e-9)
	if math.Abs(p1-p0) < 1e-3*p0 {
		t.Errorf("p90 %g with the decode shape, %g without: unmoved", p1, p0)
	}
}

// The joint law is read at each load point's own tier ratio: the same
// points with every tier ratio at the mean price another queue (u/(1 - u)
// is convex, so the spread of the busy share is priced).
func TestV3_TheQueueReadsEachPointsTier(t *testing.T) {
	w := &FrontQueueWindow{}
	for c := range 40 {
		w.Note(frontQueueRows(c, true, func(u, l float64) float64 { return 0.05 + 0.03*l + 0.2*u/(1-u) }))
	}
	fq, ok := w.LawV3(0)
	if !ok || !(fq.Q3 > 0) {
		t.Fatalf("no tier term: %v %g", ok, fq.Q3)
	}
	pl, rate := v3Plan(t, fq)
	m0, _ := tailStats(t, pl, rate)
	flat := fq
	for i := range flat.NLoads {
		flat.Loads[i].Tier = 1
	}
	pl, _ = v3Plan(t, flat)
	m1, _ := tailStats(t, pl, rate)
	if math.Abs(m1-m0) < 1e-6*m0 {
		t.Errorf("mean %g with each point's tier, %g with all at the mean: the tier ratio is not read", m0, m1)
	}
}

// A NoteAt window is held in time: eight hours of one-minute cycles keep the
// last FrontQueueSpan of them (six hours, 361 cycles with both ends), where
// Note keeps a count of cycles whatever their cadence.
func TestFrontQueueWindow_NoteAtHoldsSixHours(t *testing.T) {
	w, c := &FrontQueueWindow{}, &FrontQueueWindow{}
	t0 := time.Unix(1e9, 0)
	for i := range 480 {
		rows := frontQueueRows(i, true, func(u, _ float64) float64 { return 0.05 + 0.2*u/(1-u) })
		w.NoteAt(rows, t0.Add(time.Duration(i)*time.Minute))
		c.Note(rows)
	}
	if got, want := len(w.cycles), int(FrontQueueSpan/time.Minute)+1; got != want || len(w.whole) != got || len(w.ats) != got {
		t.Errorf("NoteAt kept %d cycles (%d wholes, %d times), want %d", got, len(w.whole), len(w.ats), want)
	}
	if w.ats[len(w.ats)-1].Sub(w.ats[0]) != FrontQueueSpan {
		t.Errorf("NoteAt spans %v, want %v", w.ats[len(w.ats)-1].Sub(w.ats[0]), FrontQueueSpan)
	}
	if len(c.cycles) != FrontQueueWindowCycles {
		t.Errorf("Note kept %d cycles, want %d", len(c.cycles), FrontQueueWindowCycles)
	}
}

// On a decode line with no hop fit and no learned rest, the hop is the
// assumed 20 ms, and every figure says so (RouterHopAssumed): the v3 path
// never falls back to it silently.
func TestV3_AnAssumedHopIsFlagged(t *testing.T) {
	fl := queueTailFleet(4, 1.3)
	fl.Prefill.FrontQueue, fl.Prefill.V3 = v3Law(t), true
	pf, u := fl.Prefill.check()
	if u != nil {
		t.Fatal(u)
	}
	termOn(DecodeTerm{EngineOmitted: true, HopAssumed: true, Hop: PromptLine{Base: AssumedRouterHopSeconds}}, &pf)
	if !slices.Contains(pf.flags, RouterHopAssumed) {
		t.Errorf("flags %v: an assumed hop is not flagged", pf.flags)
	}
}

// PrefillSideAt is the side queueTail prices, for a caller outside the
// package (the banded fallback): the same mean and quantiles.
func TestPrefillSideAt_IsTheQueueTailsSide(t *testing.T) {
	fq := v3Law(t)
	pl, rate := v3Plan(t, fq)
	pl.promptSlope, pl.decodeMean = 5e-6, 0
	m, p90 := tailStats(t, pl, rate)
	fl := queueTailFleet(4, 1.3)
	fl.Prefill.FrontQueue, fl.Prefill.V3 = fq, true
	s, ok := PrefillSideAt(fl.Prefill, rate, 5e-6, 0)
	if !ok {
		t.Fatal("no side")
	}
	nearRel(t, "mean", s.Mean, m, 1e-12)
	nearRel(t, "p90", s.Quantile(0.9), p90, 1e-12)
	nearRel(t, "law", fq.JointQueueMean(0.8, 0.05), fq.jointMean(0.8, 0.05), 0)
}
