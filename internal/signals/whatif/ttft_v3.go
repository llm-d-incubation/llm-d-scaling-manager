package whatif

import (
	"math"
	"slices"
	"sort"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// This file prices the prefill side's v3 parts (Prefill.V3,
// slo.SwitchTTFTPrefillV3), on top of the measured front and queue laws
// (ttft_queue_tail.go, front_queue.go). Each part is a request's own, so
// each moves the percentiles and none moves the mean, except the queue
// law's level:
//
//  1. One prompt term. A request's whole prompt drives its front (a_f +
//     b_f I) and the rest's prompt-linear steps: the router's request
//     processing and both API servers' intake (prefill.RestFit.PromptSlope,
//     b_r seconds a whole-prompt token, learned per fleet). The rest is
//     priced as a constant at the mean prompt; v3 adds b_r (I - E[I]) to
//     the front's point at I, the same request, so the two are co-monotone
//     and the mean is unchanged.
//  2. The decode pod's TTFT. Its mean is priced as before; v3 spreads it
//     in the measured decode-pod TTFT histogram's shape (pooled over the
//     window, FrontQueue.DecodeShape), scaled to the priced mean and
//     convolved, independent of the prefill side, its mean taken back off.
//  3. The queue. One law on both loads, fitted jointly:
//     Q = q0 + q1 L + q2 L^2 + q3 u/(1 - u), L a rank's occupancy (its
//     requests a second times its mean prefill time) and u its load path's
//     busy share (the CPU tier's fetch), every load coefficient held at or
//     above 0 so that the queue never falls as either load rises (the
//     least-squares fit over the subsets of the load terms whose
//     coefficients are all non-negative, the lowest error kept). The load
//     mixture keeps both ratios per point. Within a load point the queue is
//     ranked with the request's whole prompt: front (the prompt) and queue
//     are the mixture (1 - w) independent + w co-monotone, w = QueueRank,
//     fitted on the window's rows from each row's whole-prompt, queue-time,
//     prefill-time and TTFT histograms (fitQueueRank). Below
//     FrontQueueMinRows such rows w is the prior 1, flagged QueueRankPrior.
//     This replaces Coupling, the queue-prefill weight at a row's mean
//     front, which cannot see a request's own prompt.
//  4. The occupancy the law is read at is a rank's requests times its
//     prefill time: a less its overhead (the front, which the front law
//     prices) plus the stretched own time. measuredTail priced it at a
//     with the overhead, the front counted in the load (a bug, fixed for
//     every caller there).

// PrefillV3 flags a TTFT priced with the v3 parts (Prefill.V3): on in the
// planner by default, provisional (PrefillV3Provisional).
const PrefillV3 Flag = "PrefillV3"

// PrefillV3Provisional is what a figure flagged PrefillV3 rests on, in
// words: the v3 parts passed their pre-registered DEV score and wait for the
// sealed days' confirmation, which keeps them or reverts them. It starts
// with ProvisionalPrefix, as a provisional class-table entry's evidence does.
const PrefillV3Provisional = ProvisionalPrefix + " prefill TTFT v3, DEV-validated (pre-registration 56f23e0a, " +
	"amendments 1b81e42d and 26176624, scored 2026-12-04T17:53:32Z), sealed confirmation pending"

// QueueLawJoint is LawV3's form: the queue on both loads together.
const QueueLawJoint QueueLawForm = "joint"

// QueueRankPrior flags a TTFT whose queue is ranked with the prompt at the
// prior weight (FrontQueue.QueueRankPrior): too few rows read their
// whole-prompt, queue, prefill and TTFT histograms to fit it. The figure's
// band is widened by QueueRankPriorBand.
const QueueRankPrior Flag = "QueueRankPrior"

// QueueRankPriorBand is the factor a QueueRankPrior figure's band is
// widened by, in log space: about two independent blocks' bandWidening.
const QueueRankPriorBand = 1.8

// queueRankPrior is the queue's co-monotone weight with the prompt before
// rows enough read it: the queue fully ranked with the prompt.
const queueRankPrior = 1.0

// FrontQueueSpan is the time a window fed by NoteAt keeps: six hours, the
// planner's learning window (prefill.Retention, the rest level's planner
// half-life). Held in time, not cycles, so the law reads the same hours at
// any cadence; FrontQueueWindowCycles' 360 cycles are 90 minutes at 15 s.
// It bounds the planner's window; a backtest's fit window shorter than it is
// read whole.
const FrontQueueSpan = prefill.Retention

// maxSpanCycles caps a NoteAt window's cycles: FrontQueueSpan at a 5 s
// cadence.
const maxSpanCycles = int(FrontQueueSpan / (5 * time.Second))

// NoteAt is Note for a window held in time (FrontQueueSpan): the cycle read
// at at, and the cycles older than FrontQueueSpan before it dropped.
func (w *FrontQueueWindow) NoteAt(rows []domain.ReplicaMetrics, at time.Time) {
	if !w.noteRows(rows) {
		return
	}
	w.ats = append(w.ats, at)
	drop := 0
	for drop < len(w.ats)-1 && (at.Sub(w.ats[drop]) > FrontQueueSpan || len(w.ats)-drop > maxSpanCycles) {
		drop++
	}
	if drop > 0 && len(w.ats) == len(w.cycles) {
		w.cycles, w.whole, w.ats = slices.Clone(w.cycles[drop:]), slices.Clone(w.whole[drop:]), slices.Clone(w.ats[drop:])
	}
}

// NoteDecode folds one cycle's decode rows, read at at, into the window:
// their pooled TTFT histogram and request-weighted mean (LawV3's decode
// shape), held to FrontQueueSpan as NoteAt holds the rows. Rows that do not
// serve or read no TTFT are skipped; a cycle with none adds nothing.
func (w *FrontQueueWindow) NoteDecode(rows []domain.ReplicaMetrics, at time.Time) {
	h := map[float64]float64{}
	var sum, rate float64
	for _, rm := range rows {
		if !prefill.Serving(rm) || !rm.RequestRateKnown || !rm.AvgTTFTKnown || len(rm.TTFTBuckets) == 0 {
			continue
		}
		if !(rm.RequestRate > 0) || !Finite(rm.RequestRate) || !(rm.AvgTTFT > 0) || !Finite(rm.AvgTTFT) {
			continue
		}
		h = addLatencyBuckets(h, rm.TTFTBuckets)
		sum += rm.RequestRate * rm.AvgTTFT
		rate += rm.RequestRate
	}
	if !(rate > 0) || len(h) == 0 {
		return
	}
	w.decode = append(w.decode, h)
	w.decodeSums = append(w.decodeSums, [2]float64{sum, rate})
	w.decodeAts = append(w.decodeAts, at)
	drop := 0
	for drop < len(w.decodeAts)-1 && (at.Sub(w.decodeAts[drop]) > FrontQueueSpan || len(w.decodeAts)-drop > maxSpanCycles) {
		drop++
	}
	if drop > 0 {
		w.decode, w.decodeSums = slices.Clone(w.decode[drop:]), slices.Clone(w.decodeSums[drop:])
		w.decodeAts = slices.Clone(w.decodeAts[drop:])
	}
}

// LawV3 is Law with the v3 queue (the file's comment): the front, the whole
// prompt and the ranks as Law reads them; the joint queue law, its load
// mixture and shapes on the law's own mean; the queue's rank weight; and
// the decode shape. False where Law is.
func (w *FrontQueueWindow) LawV3(contextTokens float64) (FrontQueue, bool) {
	q, ok := w.Law(contextTokens)
	if !ok {
		return FrontQueue{}, false
	}
	var rows []frontQueueRow
	for _, c := range w.cycles {
		rows = append(rows, c...)
	}
	occ := func(r frontQueueRow) float64 { return r.rate * r.prefill / r.ranks }
	allLoad := true
	var sLoad, sw float64
	for _, r := range rows {
		allLoad = allLoad && r.loadRead
		sLoad += r.loadBusy
		sw += r.rate
	}
	tierRead := allLoad && sLoad > 0
	tier := func(r frontQueueRow) float64 {
		if !tierRead {
			return 0
		}
		return min(r.loadBusy/r.ranks, maxLoadUtilization)
	}
	q.LoadPerRequest = 0
	if tierRead {
		q.LoadPerRequest = sLoad / sw
	}
	coef, sse, ok := fitJoint(rows, occ, tier, tierRead)
	if !ok {
		return FrontQueue{}, false
	}
	q.V3, q.Form = true, QueueLawJoint
	q.Q0, q.Q1, q.Q2, q.Q3 = coef[0], coef[1], coef[2], coef[3]
	q.SSEA, q.SSEB = -1, sse
	law := func(r frontQueueRow) float64 { return q.jointMean(occ(r), tier(r)) }
	q.Loads, q.NLoads, q.LoadQuantiles, q.HotShare = [MaxLoadPoints]LoadPoint{}, 0, [3]float64{}, 0
	q.loadMixtureV3(rows, occ, tier, law)
	sort.SliceStable(rows, func(i, j int) bool { return law(rows[i]) < law(rows[j]) })
	q.Edges, q.Shapes, q.PrefillShapes = [frontQueueBins - 1]float64{}, [frontQueueBins]PromptSizes{}, [frontQueueBins]PromptSizes{}
	if !q.readShapes(rows, law, sw) {
		return FrontQueue{}, false
	}
	q.Coupling, q.CouplingRows = 0, 0
	q.QueueRank, q.QueueRankRows = fitQueueRank(rows, q.FrontB, contextTokens)
	if q.QueueRankRows < FrontQueueMinRows {
		q.QueueRank, q.QueueRankPrior = queueRankPrior, true
	}
	q.DecodeShape = w.decodeShape()
	return q, true
}

// decodeShape is the window's pooled decode-pod TTFT histogram as points
// over its mean; N 0 with none.
func (w *FrontQueueWindow) decodeShape() PromptSizes {
	h := map[float64]float64{}
	var sum, rate float64
	for i, c := range w.decode {
		for b, v := range c {
			h[b] += v
		}
		sum += w.decodeSums[i][0]
		rate += w.decodeSums[i][1]
	}
	if !(rate > 0) || !(sum > 0) {
		return PromptSizes{}
	}
	s, ok := ReadPromptSizes(h, sum/rate, 0)
	if !ok {
		return PromptSizes{}
	}
	return s
}

// jointMean is the joint law's mean queue time at occupancy l and load-path
// busy share u (held to maxLoadUtilization), at least 0.
func (q FrontQueue) jointMean(l, u float64) float64 {
	l = max(l, 0)
	u = min(max(u, 0), maxLoadUtilization)
	return max(q.Q0+q.Q1*l+q.Q2*l*l+q.Q3*u/(1-u), 0)
}

// fitJoint is the joint law's q0..q3 (the file's comment) and its weighted
// mean squared error: the request-weighted least squares of the queue on an
// intercept and each subset of L, L^2 and, where tierRead, u/(1 - u), over
// the subsets whose load coefficients are all at or above 0, the lowest
// error kept (the intercept alone always stands). A term left out reads 0.
func fitJoint(rows []frontQueueRow, occ, tier func(frontQueueRow) float64, tierRead bool) ([4]float64, float64, bool) {
	terms := []func(frontQueueRow) float64{
		occ,
		func(r frontQueueRow) float64 { l := occ(r); return l * l },
		func(r frontQueueRow) float64 { u := tier(r); return u / (1 - u) },
	}
	nTerms := 2
	if tierRead {
		nTerms = 3
	}
	wt := func(r frontQueueRow) float64 { return r.rate }
	y := func(r frontQueueRow) float64 { return r.queue }
	var best [4]float64
	bestSSE := math.Inf(1)
	found := false
	for mask := range 1 << nTerms {
		var used []int
		for k := range nTerms {
			if mask&(1<<k) != 0 {
				used = append(used, k)
			}
		}
		c, sse, ok := fitRows(rows, wt, func(r frontQueueRow) []float64 {
			f := make([]float64, 1, 1+len(used))
			f[0] = 1
			for _, k := range used {
				f = append(f, terms[k](r))
			}
			return f
		}, y)
		if !ok || !Finite(sse) {
			continue
		}
		var coef [4]float64
		coef[0] = c[0]
		admissible := true
		for i, k := range used {
			if !(c[i+1] >= 0) {
				admissible = false
			}
			coef[k+1] = c[i+1]
		}
		// The lower error wins; the fewer terms on a tie (the mask order).
		if admissible && sse < bestSSE {
			best, bestSSE, found = coef, sse, true
		}
	}
	return best, bestSSE, found
}

// loadMixtureV3 is loadMixture for the joint law: each row's occupancy and
// load-path busy share over their per-pod means (Load and Tier) and its rate
// over the per-pod mean rate, at its share of the requests, sorted by the
// law's mean at the row and merged as loadMixture merges them. LoadQuantiles
// and HotShare are read on Load.
func (q *FrontQueue) loadMixtureV3(rows []frontQueueRow, occ, tier, law func(frontQueueRow) float64) {
	var sumL, sumU, sumR float64
	for _, r := range rows {
		sumL += occ(r)
		sumU += tier(r)
		sumR += r.rate
	}
	if !(sumL > 0) || !(sumR > 0) {
		return
	}
	n := float64(len(rows))
	type pt struct {
		p   LoadPoint
		key float64
	}
	pts := make([]pt, 0, len(rows))
	var tot, hot float64
	for _, r := range rows {
		p := LoadPoint{Load: occ(r) * n / sumL, Rate: r.rate * n / sumR, Share: r.rate}
		if sumU > 0 {
			p.Tier = tier(r) * n / sumU
		}
		pts = append(pts, pt{p: p, key: law(r)})
		tot += r.rate
		if occ(r) >= 1 {
			hot += r.rate
		}
	}
	if !(tot > 0) || !Finite(tot) {
		return
	}
	byLoad := make([]float64, 0, len(pts))
	shareOf := map[float64]float64{}
	for i := range pts {
		pts[i].p.Share /= tot
		byLoad = append(byLoad, pts[i].p.Load)
		shareOf[pts[i].p.Load] += pts[i].p.Share
	}
	slices.Sort(byLoad)
	byLoad = slices.Compact(byLoad)
	var acc float64
	k := 0
	for _, l := range byLoad {
		acc += shareOf[l]
		for k < len(loadQuantileLevels) && acc >= loadQuantileLevels[k] {
			q.LoadQuantiles[k] = l
			k++
		}
	}
	for ; k < len(loadQuantileLevels); k++ {
		q.LoadQuantiles[k] = byLoad[len(byLoad)-1]
	}
	q.HotShare = hot / tot
	sort.SliceStable(pts, func(i, j int) bool { return pts[i].key < pts[j].key })
	split := len(pts)
	acc = 0
	sorted := make([]LoadPoint, len(pts))
	for i := range pts {
		if split == len(pts) && acc >= 1-loadTopShare {
			split = i
		}
		acc += pts[i].p.Share
		sorted[i] = pts[i].p
	}
	for _, part := range [][]LoadPoint{sorted[:split], sorted[split:]} {
		for _, m := range mergeLoads(part, loadPartPoints) {
			q.Loads[q.NLoads] = m
			q.NLoads++
		}
	}
}

// fitQueueRank is the queue's co-monotone weight with the whole prompt
// (FrontQueue.QueueRank) and the rows it was read on: on each row with its
// whole-prompt (read up to contextTokens), queue-time, prefill-time and
// TTFT histograms, its front at
// each whole-prompt point (the row's mean front plus frontB times the
// point's distance from the row's mean prompt), its queue and its prefill
// time as discrete times; the share at or under each finite bound of its
// TTFT histogram, measured (m), of front + queue + prefill independent (i)
// and of front and queue co-monotone plus prefill (c); w minimises the
// request-weighted sum of (m - (1-w) i - w c)^2, held to [0, 1]. A row
// whose front has no spread says nothing of w and is not counted.
func fitQueueRank(rows []frontQueueRow, frontB, contextTokens float64) (float64, int) {
	var num, den float64
	n := 0
	for _, r := range rows {
		if len(r.promptBuckets) == 0 || len(r.queueBuckets) == 0 || len(r.prefillBuckets) == 0 || !(frontB > 0) {
			continue
		}
		h, ok := LatencyHistOf(r.ttft)
		if !ok {
			continue
		}
		ps, ok := ReadPromptSizes(r.promptBuckets, r.whole, contextTokens)
		if !ok {
			continue
		}
		front := ps.discrete(r.whole)
		for i := range front.t {
			front.t[i] = r.front + frontB*(front.t[i]-r.whole)
		}
		qd, okQ := partOf(r.queueBuckets, r.queue)
		pd, okP := partOf(r.prefillBuckets, r.prefill)
		if !okQ || !okP {
			continue
		}
		ind := convolve(convolve(front, qd, frontQueuePoints), pd, 4*frontQueuePoints)
		com := convolve(comonotone(front, qd).compress(frontQueuePoints), pd, 4*frontQueuePoints)
		used := false
		for _, b := range h.Buckets {
			if math.IsInf(b.UpperBound, 1) {
				continue
			}
			m := b.Rate / h.Total
			fi, fc := ind.atOrUnder(b.UpperBound), com.atOrUnder(b.UpperBound)
			num += r.rate * (m - fi) * (fc - fi)
			den += r.rate * (fc - fi) * (fc - fi)
			used = true
		}
		if used {
			n++
		}
	}
	if n == 0 || !(den > 0) || !Finite(num/den) {
		return queueRankPrior, 0
	}
	return min(max(num/den, 0), 1), n
}

// stretchedOwn is the own time at the sizes' points ratio and share (wt the
// tail's work share) stretched at utilization rho, and its mean: a body
// prompt beside the tail's chunks, a tail prompt as processor sharing.
func (pl prefillPlan) stretchedOwn(rho float64, ratio, share []float64, wt float64) (sizeOwn, float64) {
	mean := pl.p.PromptTokens
	ownMean := mean * pl.ownRate
	own := sizeOwn{t: make([]float64, len(ratio)), p: share}
	var m float64
	for i, r := range ratio {
		c := 1 / (1 - rho*wt)
		if r*mean > pl.p.QueueTail.Budget {
			c = 1 / (1 - rho)
		}
		own.t[i] = ownMean * r * c
		m += share[i] * own.t[i]
	}
	own.sortByTime()
	return own, m
}

// measuredTailV3 is measuredTail with the v3 parts (the file's comment).
func (pl prefillPlan) measuredTailV3(rate float64, pooled bool, ratio, share []float64, wt float64) (queueTailPlan, bool) {
	fq := pl.p.FrontQueue
	n := float64(pl.p.Replicas)
	shares := podShares(pl.f, pl.p.Replicas)
	top := shares[0]
	var loads []LoadPoint
	switch {
	case pooled:
		loads, top = []LoadPoint{{Load: 1, Rate: 1, Share: 1, Tier: 1}}, 1/n
	case fq.NLoads > 0:
		loads = fq.Loads[:fq.NLoads]
	default:
		for _, w := range shares {
			loads = append(loads, LoadPoint{Load: w * n, Rate: w * n, Share: w, Tier: w * n})
		}
	}
	rhoTop := rate * top * pl.work
	if !(rhoTop < 1) {
		return queueTailPlan{}, false
	}
	ownMean := pl.p.PromptTokens * pl.ownRate
	whole := fq.WholeMean
	if pl.p.WholePromptTokens > 0 {
		whole = pl.p.WholePromptTokens
	}
	// 1. The front and the rest's prompt-linear steps at each whole-prompt
	// point: the same request, so co-monotone; b_r's part has mean 0.
	front := fq.Whole.discrete(whole)
	for i, x := range front.t {
		front.t[i] = max(fq.FrontA+fq.FrontB*x, 0) + pl.promptSlope*(x-whole)
	}
	// 2. The decode pod's TTFT around its mean, in its measured shape.
	var dec sizeOwn
	if fq.DecodeShape.N > 0 && pl.decodeMean > 0 && Finite(pl.decodeMean) {
		dec = fq.DecodeShape.discrete(pl.decodeMean)
		for i := range dec.t {
			dec.t[i] -= pl.decodeMean
		}
	}
	// 3 and 4. The joint law at a rank's occupancy and load-path busy share
	// at the per-pod mean rate: the occupancy at the prefill time the law
	// was fitted on (a less its overhead, and the stretched own time).
	lam := rate / n
	ranks := max(fq.Ranks, 1)
	aIntercept := max(pl.p.FixedLatency-pl.p.FixedOverhead, 0)
	_, m := pl.stretchedOwn(min(lam*pl.work, rhoTop), ratio, share, wt)
	lMean := lam / ranks * (aIntercept + m)
	uMean := lam / ranks * fq.LoadPerRequest
	var q queueTailPlan
	for _, lp := range loads {
		if !(lp.Share > 0) {
			continue
		}
		own, stretched := pl.stretchedOwn(min(lam*lp.Rate*pl.work, rhoTop), ratio, share, wt)
		qm := fq.jointMean(lp.Load*lMean, lp.Tier*uMean)
		if sh := fq.prefillShapeAt(qm); sh.N > 0 {
			own = shapedOwn(sh, stretched, aIntercept)
		}
		queue := sizeOwn{t: []float64{0}, p: []float64{1}}
		if qm > 0 {
			queue = fq.shapeAt(qm).discrete(qm)
		}
		fqd := convolve(front, queue, frontQueuePoints)
		if fq.QueueRank > 0 {
			fqd = mixed(fqd, comonotone(front, queue).compress(frontQueuePoints), fq.QueueRank, frontQueuePoints)
		}
		all := convolve(fqd, own, 4*frontQueuePoints)
		if len(dec.t) > 0 {
			all = convolve(all, dec, 4*frontQueuePoints)
		}
		q.pods.parts = append(q.pods.parts, sizeBlock{own: all})
		q.pods.w = append(q.pods.w, lp.Share)
		q.wait += lp.Share * (front.mean() + queue.mean())
		q.front += lp.Share * front.mean()
		q.stretch += lp.Share * (stretched - ownMean)
	}
	return q, len(q.pods.parts) > 0
}

// JointQueueMean is the joint law's mean queue time, seconds, at a rank's
// occupancy (its requests a second times its prefill time) and its load
// path's busy share: the v3 per-rank law, for callers outside the package
// (the banded TTFT fallback).
func (q FrontQueue) JointQueueMean(occupancy, busyShare float64) float64 {
	return q.jointMean(occupancy, busyShare)
}

// PrefillSide is the prefill pod's side of a TTFT at one rate
// (PrefillSideAt): the front, the queue and the own time convolved over the
// load mixture, with the v3 parts where they price it.
type PrefillSide struct {
	// Mean is the side's mean, seconds; Front, Queue and Stretch the parts'
	// means over the pods (the stretch the own time's beyond its work).
	Mean, Front, Queue, Stretch float64
	mix                         mixBlock
}

// Quantile is the side's q-quantile, seconds (q 0.9 for p90).
func (s PrefillSide) Quantile(q float64) float64 { return s.mix.quantile(1 - q) }

// PrefillSideAt is p's prefill side at rate, for callers outside the package
// (the banded TTFT fallback): with p.V3 and a FrontQueue read by LawV3, the
// v3 parts at promptSlope (prefill.RestFit.PromptSlope) and decodeMean (the
// decode pod's TTFT mean to spread; 0 none); else the queue tail's. a and
// the decode and router terms are not in it. False where p does not plan or
// prices no queue tail at rate.
func PrefillSideAt(p Prefill, rate, promptSlope, decodeMean float64) (PrefillSide, bool) {
	pf, u := p.check()
	if u != nil || !p.QueueTail.Set() {
		return PrefillSide{}, false
	}
	pf = pf.atRate(rate)
	pf.promptSlope, pf.decodeMean = promptSlope, decodeMean
	q, ok := pf.queueTail(rate, false)
	if !ok {
		return PrefillSide{}, false
	}
	return PrefillSide{Mean: q.pods.mean(), Front: q.front, Queue: q.wait - q.front, Stretch: q.stretch, mix: q.pods}, true
}
