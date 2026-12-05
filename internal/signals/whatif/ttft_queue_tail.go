package whatif

import (
	"math"
	"slices"
)

// This file prices the prefill side from the measured prompt sizes
// (Prefill.QueueTail, slo.SwitchTTFTPrefillQueueTail): the TTFT percentile is
// a quantile of the convolution of an engine queue wait W with the request's
// own time, both worked out per pod and mixed over the pods by their share
// of the requests, never from a gamma fitted to the histogram. The terms:
//
//  1. Own size. The own time of a prompt of x computed tokens is x times
//     the plan's own rate, at the histogram's points (PromptSizes) scaled to
//     the question's mean prompt.
//  2. Contention. A body prompt, x at most the step budget, is computed in
//     one step beside the tail's chunks: stretched by 1/(1 - rho_t), the
//     share of its pod the tail holds. A tail prompt, computed a chunk a
//     step, shares the pod: processor sharing's 1/(1 - rho).
//  3. Queue. The engine queue in front of the pod is the body's first-come
//     queue on the pod less the tail's share, a server at speed 1 - rho_t:
//     its utilization u = rho_b/(1 - rho_t), so 1 - u = (1 - rho)/(1 - rho_t).
//     Its wait is a mixture: none with probability 1 - u, else an
//     exponential of Kingman's conditional mean (Ca^2 + Cs_b^2)/2
//     E[S_b]/(1 - rho), at the body's measured mean work and spread: a tail
//     prompt, computed a chunk a step, is no residual a queued prompt waits
//     out. At no tail and Poisson arrivals the mean is Pollaczek-Khinchine's
//     for the body, exact; the exponential law given a wait is exact at an
//     exponential body and the approximation otherwise.
//
// With the measured front and queue laws (Prefill.FrontQueue) the queue of
// term 3 is the measured one instead, and a fourth term joins: each pod's
// front time (a_f + b_f x the whole prompt, at the whole-prompt histogram's
// points) and queue time (the law's mean at the pod's load, in the shape of
// the measured queue-time histogram at that load) are discrete times,
// convolved with the stretched own time (front_queue.go). The pods are then
// the points of the measured per-pod load mixture (FrontQueue.Loads), each
// at its ratios of the priced rate's per-pod load and requests, weighted by
// its share of the requests; its contention is held at the busiest pod's of
// the plan, so the knee stays the plan's, while its queue reads the law at
// its own load.
//
// rho is each pod's own utilization: the pods' shares of the requests are
// the plan's imbalance spread as podShares spreads it (the busiest at f/N),
// so the busiest pod's rho is the plan's, and the TTFT is the mixture of the
// pods' figures, weighted by their requests. No head-of-line term is priced
// (a long prompt is not a residual the queue waits out), and the slots
// (max_num_seqs) do not enter: the measured queue waits with slots free.
// W is independent of the own size (P(W + own > t) summed over the points,
// sizeBlock), so the percentile is a quantile of their convolution.
//
// The pods' utilizations, and so the knee and V_P, are the plan's: every
// term saturates where the busiest pod does, and none before it.

// PrefillQueueTail is a TTFT whose prefill side is priced from the measured
// prompt sizes (Prefill.QueueTail, slo.SwitchTTFTPrefillQueueTail): the
// sizes' own times stretched by their pod's contention, behind its queue's
// wait mixture, mixed over the pods. Not validated.
const PrefillQueueTail Flag = "PrefillQueueTail"

// queueTailPlan is the hybrid's parts at one rate.
type queueTailPlan struct {
	// pods is each pod's wait and own time, weighted by its requests.
	pods mixBlock
	// wait is the mean wait over the pods, and stretch the mean own time
	// stretched beyond the own work (E[own stretched] - E[own]).
	wait, stretch float64
	// front is the front's mean over the pods, the part of wait before the
	// queue (the measured front law, FrontQueue); 0 without one.
	front float64
}

// queueTail is the hybrid's parts at rate on the plan's own rate: each pod
// at its share of the requests (podShares of the plan's f, or one pod of the
// pooled utilization with pooled); false with no sizes or the busiest pod
// at or past 1.
func (pl prefillPlan) queueTail(rate float64, pooled bool) (queueTailPlan, bool) {
	s := pl.p.QueueTail
	if !s.Set() || !(rate >= 0) {
		return queueTailPlan{}, false
	}
	n := pl.p.Replicas
	shares, weights := []float64{1 / float64(n)}, []float64{1}
	if !pooled {
		shares = podShares(pl.f, n)
		weights = shares
	}
	ratio, share := s.normalized()
	mean := pl.p.PromptTokens
	var pb, wb, sb2, wt float64 // body request share; body and tail work (ratio units)
	for i, r := range ratio {
		if r*mean > s.Budget {
			wt += share[i] * r
			continue
		}
		pb += share[i]
		wb += share[i] * r
		sb2 += share[i] * r * r
	}
	var cs2, bodyWork float64
	if pb > 0 {
		bodyWork = pl.work * wb / pb
		cs2 = max(sb2/pb/((wb/pb)*(wb/pb))-1, 0)
	}
	ca2 := pl.ca2
	if ca2 == 0 {
		ca2 = 1
	}
	ownMean := mean * pl.ownRate
	if pl.p.FrontQueue.Set() {
		return pl.measuredTail(rate, pooled, ratio, share, wt)
	}
	var q queueTailPlan
	for k, w := range shares {
		if !(weights[k] > 0) {
			continue
		}
		rho := rate * w * pl.work
		if !(rho < 1) {
			return queueTailPlan{}, false
		}
		own := sizeOwn{t: make([]float64, len(ratio)), p: share}
		var stretched float64
		for i, r := range ratio {
			c := 1 / (1 - rho*wt)
			if r*mean > s.Budget {
				c = 1 / (1 - rho)
			}
			own.t[i] = ownMean * r * c
			stretched += share[i] * own.t[i]
		}
		own.sortByTime()
		var wait waitTail
		if rho > 0 && bodyWork > 0 {
			u := rho * (1 - wt) / (1 - rho*wt)
			wait = expWait(u, 2*(1-rho)/((ca2+cs2)*bodyWork))
		}
		q.pods.parts = append(q.pods.parts, sizeBlock{wait: wait, own: own})
		q.pods.w = append(q.pods.w, weights[k])
		q.wait += weights[k] * wait.mean()
		q.stretch += weights[k] * (stretched - ownMean)
	}
	return q, len(q.pods.parts) > 0
}

// measuredTail is queueTail with the measured front and queue laws
// (Prefill.FrontQueue), ratio and share the sizes' points and wt the tail's
// work share: each point of the per-pod load mixture (FrontQueue.Loads;
// podShares of the plan's imbalance where it holds none, and one pod of the
// pooled utilization with pooled) is a pod at Rate times the per-pod request
// rate and Load times the per-pod law x of the priced rate, weighted by its
// Share. Its own time is stretched at its utilization, held at the plan's
// busiest pod's; its queue is the law's mean at its x, in the shape of x's
// quarter; front, queue and own time are convolved. False with the busiest
// pod at or past 1.
func (pl prefillPlan) measuredTail(rate float64, pooled bool, ratio, share []float64, wt float64) (queueTailPlan, bool) {
	if pl.p.V3 && pl.p.FrontQueue.V3 {
		return pl.measuredTailV3(rate, pooled, ratio, share, wt)
	}
	fq := pl.p.FrontQueue
	n := float64(pl.p.Replicas)
	shares := podShares(pl.f, pl.p.Replicas)
	top := shares[0]
	var loads []LoadPoint
	switch {
	case pooled:
		loads, top = []LoadPoint{{Load: 1, Rate: 1, Share: 1}}, 1/n
	case fq.NLoads > 0:
		loads = fq.Loads[:fq.NLoads]
	default:
		for _, w := range shares {
			loads = append(loads, LoadPoint{Load: w * n, Rate: w * n, Share: w})
		}
	}
	rhoTop := rate * top * pl.work
	if !(rhoTop < 1) {
		return queueTailPlan{}, false
	}
	mean := pl.p.PromptTokens
	ownMean := mean * pl.ownRate
	// stretchedAt is the own time stretched at utilization rho, and its
	// mean.
	stretchedAt := func(rho float64) (sizeOwn, float64) {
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
	whole := fq.WholeMean
	if pl.p.WholePromptTokens > 0 {
		whole = pl.p.WholePromptTokens
	}
	front := fq.Whole.discrete(whole)
	for i := range front.t {
		front.t[i] = max(fq.FrontA+fq.FrontB*front.t[i], 0)
	}
	// xMean is the law's x of a rank of a pod at the per-pod mean rate: the
	// law reads a rank's load (FrontQueue.Ranks).
	lam := rate / n
	ranks := max(fq.Ranks, 1)
	xMean := lam / ranks * fq.LoadPerRequest
	// aIntercept is a less its overhead: the fixed part of the measured
	// prefill time.
	aIntercept := max(pl.p.FixedLatency-pl.p.FixedOverhead, 0)
	if fq.Form == QueueLawOccupancy {
		// The law was fitted on a rank's requests times its measured prefill
		// time, which holds a's intercept, not its overhead (the front, which
		// the front law prices): read at a with the overhead, the occupancy
		// read high by the front, about twice the fitted one on a fleet whose
		// front is as long as its prefill.
		_, m := stretchedAt(min(lam*pl.work, rhoTop))
		xMean = lam / ranks * (aIntercept + m)
	}
	var q queueTailPlan
	for _, lp := range loads {
		if !(lp.Share > 0) {
			continue
		}
		own, stretched := stretchedAt(min(lam*lp.Rate*pl.work, rhoTop))
		x := lp.Load * xMean
		if sh := fq.prefillShapeAt(x); sh.N > 0 {
			own = shapedOwn(sh, stretched, aIntercept)
		}
		queue := sizeOwn{t: []float64{0}, p: []float64{1}}
		if qm := fq.queueMean(x); qm > 0 {
			queue = fq.shapeAt(x).discrete(qm)
		}
		all := convolve(convolve(front, queue, frontQueuePoints), own, 4*frontQueuePoints)
		if fq.Coupling > 0 {
			com := comonotone(comonotone(front, queue), own).compress(4 * frontQueuePoints)
			all = mixed(all, com, fq.Coupling, 4*frontQueuePoints)
		}
		q.pods.parts = append(q.pods.parts, sizeBlock{own: all})
		q.pods.w = append(q.pods.w, lp.Share)
		q.wait += lp.Share * (front.mean() + queue.mean())
		q.front += lp.Share * front.mean()
		q.stretch += lp.Share * (stretched - ownMean)
	}
	return q, len(q.pods.parts) > 0
}

// shapedOwn is the own time in the measured prefill time's shape sh, at a
// stretched mean of stretched: the fixed part aIntercept of a is in the
// measured time, so the shape is read at the whole prefill time's mean and
// aIntercept taken back off (held at 0).
func shapedOwn(sh PromptSizes, stretched, aIntercept float64) sizeOwn {
	own := sh.discrete(stretched + aIntercept)
	for i := range own.t {
		own.t[i] = max(own.t[i]-aIntercept, 0)
	}
	return own
}

// frontQueuePoints is the most points the front and queue's convolution
// keeps (compress); the convolution with the own time keeps four times as
// many.
const frontQueuePoints = 64

// sizeOwn is a discrete own time: t[i] with probability p[i], t increasing.
type sizeOwn struct {
	t, p []float64
}

// sortByTime orders the points by time.
func (o *sizeOwn) sortByTime() {
	idx := make([]int, len(o.t))
	for i := range idx {
		idx[i] = i
	}
	slices.SortStableFunc(idx, func(a, b int) int {
		switch {
		case o.t[a] < o.t[b]:
			return -1
		case o.t[a] > o.t[b]:
			return 1
		}
		return 0
	})
	t, p := make([]float64, len(idx)), make([]float64, len(idx))
	for i, j := range idx {
		t[i], p[i] = o.t[j], o.p[j]
	}
	o.t, o.p = t, p
}

// mean is E[own].
func (o sizeOwn) mean() float64 {
	var m float64
	for i, t := range o.t {
		m += o.p[i] * t
	}
	return m
}

// exceeds is P(W > u).
func (a waitTail) exceeds(u float64) float64 {
	if u < 0 {
		return 1
	}
	var p float64
	for i, wi := range a.w {
		if x := u - a.s[i]; x < 0 {
			p += wi
		} else {
			p += wi * math.Exp(-a.r[i]*x)
		}
	}
	return p
}

// sizeBlock is the wait W followed by a discrete own time:
// P(W + own > t) = sum_i p_i P(W > t - t_i), exact for the two independent.
type sizeBlock struct {
	wait waitTail
	own  sizeOwn
}

func (bl sizeBlock) exceeds(t float64) float64 {
	if t <= 0 {
		return 1
	}
	var p float64
	for i, ti := range bl.own.t {
		p += bl.own.p[i] * bl.wait.exceeds(t-ti)
	}
	if math.IsNaN(p) {
		return 1
	}
	return min(max(p, 0), 1)
}

// mean is E[W + own].
func (bl sizeBlock) mean() float64 { return bl.own.mean() + bl.wait.mean() }

// quantile is the least t with P(W + own > t) <= alpha.
func (bl sizeBlock) quantile(alpha float64) float64 {
	return tailQuantile(bl.exceeds, bl.mean(), alpha)
}

// mixBlock is the pods' blocks mixed by their requests: a request lands on
// part k with probability w[k] (the weights sum to 1).
type mixBlock struct {
	parts []sizeBlock
	w     []float64
}

func (m mixBlock) exceeds(t float64) float64 {
	var p float64
	for k, b := range m.parts {
		p += m.w[k] * b.exceeds(t)
	}
	return min(max(p, 0), 1)
}

// mean is the mixture's mean.
func (m mixBlock) mean() float64 {
	var s float64
	for k, b := range m.parts {
		s += m.w[k] * b.mean()
	}
	return s
}

// quantile is the least t with P(T > t) <= alpha over the mixture.
func (m mixBlock) quantile(alpha float64) float64 {
	return tailQuantile(m.exceeds, m.mean(), alpha)
}

// withWait is the mixture with d after every part's wait, independent
// (waitTail.sum); false where a sum does not take the shapes.
func (m mixBlock) withWait(d waitTail) (mixBlock, bool) {
	out := mixBlock{w: m.w, parts: make([]sizeBlock, len(m.parts))}
	for k, b := range m.parts {
		s, ok := b.wait.sum(d)
		if !ok {
			return mixBlock{}, false
		}
		out.parts[k] = sizeBlock{wait: s, own: b.own}
	}
	return out, true
}

// minRate is the slowest decay of any part's wait, 0 with none.
func (m mixBlock) minRate() float64 {
	var r float64
	for _, b := range m.parts {
		for _, x := range b.wait.r {
			if r == 0 || x < r {
				r = x
			}
		}
	}
	return r
}
