package whatif

import (
	"math"
	"slices"
	"sort"
	"time"
)

// This file prices a step as the mixture of its minutes (issue
// llm-d-incubation/llm-d-scaling-manager#648, slo.SwitchTTFTStepMinuteMixture).
// A step is priced at one rate, its mean, as if that rate held for the whole
// step (the pointwise-stationary approximation). The rate moves inside the
// step, though, and the prefill queue's wait and processor sharing's stretch
// are convex in the rate: the minutes above the mean cost more than the
// minutes below it save, and they carry more of the requests. So a step
// priced at its mean reads its TTFT short.
//
// The mixture: each point of Prefill.StepMinutes is a minute at Rate times
// the step's rate, holding Share of the step's requests (a LoadPoint, the
// load mixture's point, with Load equal to Rate). The prefill side, under
// processor sharing (psStages) or first come (engineWait), is priced at each
// minute's rate and the minutes are mixed by their requests:
// P(T > t) = sum_m Share_m P(T_m > t). The knee, the imbalance, V_P's margin,
// the decode side and the pooled (optimistic) figure stay the step's.
//
// The points are read from the window's own cycles (StepMinuteWindow): each
// cycle's fleet request rate over the mean of its StepMinuteStep block, the
// spread of the counting noise taken out, pooled over the window. The time
// mean of every point's Rate is 1, so by Jensen's inequality a mixture never
// reads under the step's own figure: the wait and the stretch are convex and
// rising in the rate, and the request weights lean to the busier minutes.
//
// Near the knee a minute above it would price no finite wait. The minutes'
// spread is then narrowed, about 1, until the busiest minute's busiest pod
// is at maxLoadUtilization (stepMinutesAt): the time mean stays 1, so the
// figure still never reads under the step's, and at a step whose own
// utilization is at that cap or past it the step is priced at its mean.
//
// Not priced with it: a prompt body at the step budget (Prefill.ChunkedTail),
// whose split moves with the utilization (the step's mean prices it), and
// the measured sizes (Prefill.QueueTail), whose load mixture
// (FrontQueue.Loads) already prices each pod's per-cycle rate.

// DefaultStepMinuteMixture is the capacity planner's default of
// slo.SwitchTTFTStepMinuteMixture (learnreplay.PlannerSwitches): off until
// its pre-registered DEV score passes. The controller's constructor holds it
// off.
const DefaultStepMinuteMixture = false

// StepMinuteStep is the block a window's cycles are read against: the
// backtest's default step (whatifapi.DefaultBacktestStep), the length a step
// is priced over.
const StepMinuteStep = 5 * time.Minute

// MaxStepMinutePoints is the most points Prefill.StepMinutes holds:
// stepMinutePartPoints below the top loadTopShare of the requests and as
// many in it, where the tail is set.
const MaxStepMinutePoints = 2 * stepMinutePartPoints

// stepMinutePartPoints is the points of each of the mixture's two parts.
const stepMinutePartPoints = 4

// MinStepMinuteCycles is the fewest cycles a block of StepMinuteStep must
// hold to enter the mixture.
const MinStepMinuteCycles = 3

// MinStepMinuteBlocks is the fewest blocks a mixture is read from: fewer,
// and the window prices no mixture.
const MinStepMinuteBlocks = 6

// StepMinuteWindow is a prefill variant's latest cycles of fleet request
// rate, held to FrontQueueSpan, from which the step-minute mixture is read
// (Mixture). The zero value is empty.
type StepMinuteWindow struct {
	ats   []time.Time
	rates []float64
}

// NoteAt keeps the fleet's request rate read at at, a rate a second over a
// minute's window as the collector reads it; a rate that is not positive
// and finite, or a time not after the last, is not kept. Cycles older than
// FrontQueueSpan before at are dropped.
func (w *StepMinuteWindow) NoteAt(at time.Time, rate float64) {
	if !(rate > 0) || !Finite(rate) {
		return
	}
	if n := len(w.ats); n > 0 && !at.After(w.ats[n-1]) {
		return
	}
	w.ats, w.rates = append(w.ats, at), append(w.rates, rate)
	drop := 0
	for drop < len(w.ats)-1 && (at.Sub(w.ats[drop]) > FrontQueueSpan || len(w.ats)-drop > maxSpanCycles) {
		drop++
	}
	if drop > 0 {
		w.ats, w.rates = slices.Clone(w.ats[drop:]), slices.Clone(w.rates[drop:])
	}
}

// Clone is a copy of the window; nil is nil.
func (w *StepMinuteWindow) Clone() *StepMinuteWindow {
	if w == nil {
		return nil
	}
	return &StepMinuteWindow{ats: slices.Clone(w.ats), rates: slices.Clone(w.rates)}
}

// Mixture is the window's step-minute mixture (Prefill.StepMinutes) and the
// blocks it was read from. The cycles are split into blocks of
// StepMinuteStep from the first; a block with MinStepMinuteCycles cycles or
// more gives each cycle's rate over the block's mean, r. The counting noise
// of a rate read over a minute, a variance of m/(60 - c) (requests a second
// squared) at a mean of m and a cadence of c seconds, is not the rate
// moving: every ratio is narrowed about 1 by sqrt(max(0, 1 - N/V)), V the
// ratios' variance within their blocks and N the noise's share of it, each
// pooled over the blocks, so a window of Poisson arrivals at a steady rate
// reads every ratio near 1. (The readings of a minute's rate every c seconds
// overlap, so V reads a little low and the narrowing errs toward the step's
// mean.) The cycles are weighted by their rate, so a ratio's share is its
// requests', and merged into at most MaxStepMinutePoints points
// (mergeLoads). None (0 points) with fewer than MinStepMinuteBlocks blocks,
// or where every ratio is 1.
func (w *StepMinuteWindow) Mixture() ([MaxStepMinutePoints]LoadPoint, int, int) {
	var out [MaxStepMinutePoints]LoadPoint
	if w == nil || len(w.ats) < MinStepMinuteCycles {
		return out, 0, 0
	}
	cadence := w.cadence()
	var ratios []float64
	var v, noise float64
	blocks := 0
	flush := func(rates []float64) {
		if len(rates) < MinStepMinuteCycles {
			return
		}
		var m float64
		for _, r := range rates {
			m += r
		}
		m /= float64(len(rates))
		var bv float64
		for _, r := range rates {
			ratios = append(ratios, r/m)
			bv += (r/m - 1) * (r/m - 1)
		}
		v += bv / float64(len(rates)-1)
		noise += 1 / ((60 - cadence) * m)
		blocks++
	}
	start := w.ats[0]
	var cur []float64
	b := 0
	for i, at := range w.ats {
		if j := int(at.Sub(start) / StepMinuteStep); j != b {
			flush(cur)
			cur, b = nil, j
		}
		cur = append(cur, w.rates[i])
	}
	flush(cur)
	if blocks < MinStepMinuteBlocks || !(v > 0) {
		return out, 0, blocks
	}
	k := math.Sqrt(max(0, 1-noise/v))
	pts := make([]LoadPoint, 0, len(ratios))
	for _, r := range ratios {
		x := 1 + k*(r-1)
		pts = append(pts, LoadPoint{Load: x, Rate: x, Share: x})
	}
	var tot float64
	moved := false
	for _, p := range pts {
		tot += p.Share
		moved = moved || p.Rate != 1
	}
	if !(tot > 0) || !moved {
		return out, 0, blocks
	}
	sort.SliceStable(pts, func(i, j int) bool { return pts[i].Rate < pts[j].Rate })
	split := len(pts)
	var acc float64
	for i := range pts {
		pts[i].Share /= tot
		if split == len(pts) && acc >= 1-loadTopShare {
			split = i
		}
		acc += pts[i].Share
	}
	n := 0
	for _, part := range [][]LoadPoint{pts[:split], pts[split:]} {
		for _, m := range mergeLoads(part, stepMinutePartPoints) {
			out[n] = m
			n++
		}
	}
	return out, n, blocks
}

// cadence is the window's median interval between cycles, seconds, held to
// [0, 45]: the overlap a rate read over a minute keeps with the last.
func (w *StepMinuteWindow) cadence() float64 {
	if len(w.ats) < 2 {
		return 0
	}
	d := make([]float64, 0, len(w.ats)-1)
	for i := 1; i < len(w.ats); i++ {
		d = append(d, w.ats[i].Sub(w.ats[i-1]).Seconds())
	}
	slices.Sort(d)
	return min(max(d[len(d)/2], 0), 45)
}

// stepMinute is one minute of a step as priced: its rate over the step's
// and its share of the step's requests.
type stepMinute struct{ rate, share float64 }

// stepMinutesAt is the step's minutes at the busiest pod's utilization rho
// (prefillPlan.utilization at the step's rate), nil where p holds none or
// rho is not in (0, maxLoadUtilization). Where the busiest minute would put
// the busiest pod past maxLoadUtilization, every minute's rate is narrowed
// about 1 by the same factor until it does not, and its share is its time
// share times its narrowed rate: the time mean stays 1.
func (p Prefill) stepMinutesAt(rho float64) []stepMinute {
	if p.NStepMinutes == 0 || !(rho > 0) || !(rho < maxLoadUtilization) {
		return nil
	}
	pts := p.StepMinutes[:p.NStepMinutes]
	top := 1.0
	for _, m := range pts {
		top = max(top, m.Rate)
	}
	k := 1.0
	if rho*top > maxLoadUtilization {
		k = (maxLoadUtilization/rho - 1) / (top - 1)
	}
	out := make([]stepMinute, 0, len(pts))
	var tot float64
	for _, m := range pts {
		if !(m.Share > 0) || !(m.Rate > 0) {
			continue
		}
		r := 1 + k*(m.Rate-1)
		// The point's time share is its request share over its rate.
		s := m.Share / m.Rate * r
		out = append(out, stepMinute{rate: r, share: s})
		tot += s
	}
	if !(tot > 0) {
		return nil
	}
	for i := range out {
		out[i].share /= tot
	}
	return out
}

// psStagesMixed is psStages over the step's minutes (stepMinutesAt at the
// busiest pod's utilization rho): each minute's stages at its rate, the
// mixture's parts weighted by the minutes' shares and its stretches their
// request-weighted means. Pooled, or with no minutes, it is psStages.
func (pl prefillPlan) psStagesMixed(rate float64, decodePods int, pooled bool, minutes []stepMinute) (stageMix, psParts, *Unanswerable) {
	if pooled || len(minutes) == 0 {
		return pl.psStages(rate, decodePods, pooled)
	}
	var mix stageMix
	var parts psParts
	for _, m := range minutes {
		mm, pp, u := pl.psStages(rate*m.rate, decodePods, false)
		if u != nil {
			return stageMix{}, psParts{}, u
		}
		for i, w := range mm.w {
			mix.w = append(mix.w, m.share*w)
			mix.b = append(mix.b, mm.b[i])
		}
		parts.prefill += m.share * pp.prefill
		parts.pull += m.share * pp.pull
	}
	// The pull's utilization is the step's: the decode pods' own load.
	parts.pullRho = pl.pullUtilization(rate, decodePods)
	return mix, parts, nil
}

// pullUtilization is the KV pull stage's utilization on one of decodePods
// decode pods at rate, as psStages prices it: 0 with no pull.
func (pl prefillPlan) pullUtilization(rate float64, decodePods int) float64 {
	if decodePods > 0 && pl.pull > 0 {
		return rate / float64(decodePods) * pl.p.PromptTokens * pl.pull
	}
	return 0
}

// engineWaitMixed is the first-come wait over the step's minutes: each
// minute's engineWait at utilization rho times its rate, the pieces weighted
// by the minutes' shares (the mixture of the waits, exact, since a block's
// tail is linear in its wait's pieces), and the mean wait, the minutes'
// request-weighted rho times theta. ok is false where a minute's wait has no
// finite tail.
func (pl prefillPlan) engineWaitMixed(rho float64, minutes []stepMinute) (wait waitTail, mean float64, ok bool) {
	for _, m := range minutes {
		r := rho * m.rate
		w, tail := pl.engineWait(r)
		if r > 0 && (!Finite(tail) || !(tail > 0)) {
			return waitTail{}, 0, false
		}
		for i, p := range w.w {
			wait.w = append(wait.w, m.share*p)
			wait.r = append(wait.r, w.r[i])
			wait.s = append(wait.s, w.s[i])
		}
		mean += m.share * r * pl.waitScale(r)
	}
	return wait, mean, true
}
