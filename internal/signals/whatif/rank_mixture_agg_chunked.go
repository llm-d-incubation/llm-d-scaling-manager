package whatif

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strings"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// This file is the aggregated model's chunked-prefill step form
// (RankMixtureOptions.AggChunked, issue #636), off by default. An
// aggregated pod with chunked prefill carries at most b tokens a step (the
// step budget, max-num-batched-tokens); its running decodes take theirs
// first, one each plus the drafts a speculating step verifies, so a prompt
// of U uncached (computed) tokens takes
//
//	c(U) = ceil(U / P),  P = b - n_d (1 + s)
//
// steps of the pod's step time t to compute, and its first token comes at
// the end of the last. n_d is the running decodes by Little's law at the
// pod's rate (lambda t m_d, m_d a request's decode steps) and s the drafts
// a step verifies. Every term is one the aggregated model already learns or
// reads: t is the step cost's root at the rate (StepCost, the aggregated ITL
// line), b the engine's flags or the engine's own default, s the flags'
// num_speculative_tokens, m_d the requests' output over the drafts
// accepted. No term is fitted to a TTFT.
//
// Queue. A step schedules the oldest prompt first with what budget is
// left: the pod is a first-come server of prompts whose service is
// c(U) t. The wait is M/G/1's (Pollaczek-Khinchine): P(W > 0) = rho =
// lambda t E[c], E[W] = lambda t^2 E[c^2] / (2 (1 - rho)), and the waiting
// ones' wait a gamma of their mean and of the second moment
// E[W^2] = 2 E[W]^2 + lambda t^3 E[c^3] / (3 (1 - rho)). A request also
// waits out the step in progress, uniform on t, and the KV-deferral wait
// where it is fitted (v2agg's). The TTFT is the router's: that engine time,
// plus Z by part (v2agg's overhead and remainder lines).
//
// Knee. The pod saturates at the lowest rate where the step equation has no
// root or the KV fills (the aggregated step), the running decodes reach
// max-num-seqs (the batch cap), or the budget left cannot carry the prompts,
// P <= 0 or rho >= 1 (the step budget). Each is a limit in requests a
// second over the fleet, and the knee is their minimum by the shared
// knee's rule (KneeOfResources): a rate at or past it is refused, never
// priced.
//
// Fit window. v2agg's 12 h minimum is replaced by one in data terms
// (aggDataShort): at least MinAggFitSteps steps that read their prefill
// tokens a step, spread by at least MinAggPrefillSpread (their cv) across
// the steps, so that the step cost's prefill term is fitted on load that
// moved. A shorter or flatter window abstains and says so in those terms.
//
// Non-streamed requests. A request sent with no stream gets its first byte
// at the end of its generation. Their share s_ns is read as the router's
// TTFT observations with no streaming-TPOT one, 1 - TPOT count / TTFT count
// (the prefill v2 work's reading, prefill.RestFit.Share): the remainder is
// fitted net of s_ns times the generation, and priced as the mixture, the
// generation (m_d steps of t) added to a share s_ns of the draws.
//
// Bucket read. A percentile is read off the bounds of the router's TTFT
// histogram the figure is scored on, as histogram_quantile reads it
// (bucketRead, the prefill v2 work's); the continuous one is
// AggChunkedFigures.Continuous. The mean is not read off any bound.

// AggServiceChunkStep is the chunked-prefill step form (this file).
const AggServiceChunkStep AggService = "chunk-step"

// MinAggFitSteps is the fewest fit steps reading their prefill tokens a
// step that the chunked form fits on: two hours of five-minute steps.
const MinAggFitSteps = 24

// MinAggPrefillSpread is the least cv of those steps' prefill tokens a step:
// under it the window's load did not move, and the step cost's prefill
// term is a level, not a slope.
const MinAggPrefillSpread = 0.1

// aggChunkPoints is the stratified points E[c^k] is read on.
const aggChunkPoints = 512

// The bounds a chunked knee names.
const (
	// BoundAggregatedStep is the aggregated step's own limit: the step
	// equation has no root, or the KV fills.
	BoundAggregatedStep Bound = "aggregated step"
	// BoundStepBudget is the step budget left after the running decodes,
	// too small to carry the prompts.
	BoundStepBudget Bound = "step budget"
)

// AggBudgetDefault is the step budget's source where the flags state none
// and the engine's own default is read (capacity.EngineParams
// EffectiveMaxBatchedTokens).
const AggBudgetDefault = "the engine's default (max-num-batched-tokens not stated)"

// AggChunked is the chunked form's own reading, as a report carries it.
type AggChunked struct {
	// Budget is b and BudgetFrom where it came from; DraftTokens the drafts
	// a step verifies a running decode (s), and DraftsFrom where they came
	// from.
	Budget      float64 `json:"budget"`
	BudgetFrom  string  `json:"budgetFrom"`
	DraftTokens float64 `json:"draftTokens"`
	DraftsFrom  string  `json:"draftsFrom"`
	// Steps is the fit steps that read their prefill tokens a step and
	// Spread their cv (aggDataShort); Short says why the window is too
	// short in data terms, "" where it is not.
	Steps  int     `json:"steps"`
	Spread float64 `json:"spread"`
	Short  string  `json:"short,omitempty"`
	// NonStreamed is s_ns, the fit window's median non-streamed share;
	// NonStreamedRead says a step read it.
	NonStreamed     float64 `json:"nonStreamed"`
	NonStreamedRead bool    `json:"nonStreamedRead"`
	// ReadBounds is the router TTFT histogram's finite bounds percentiles
	// are read off; none reads them continuous.
	ReadBounds []float64 `json:"readBounds,omitempty"`
}

// aggChunkedOf is the chunked form's budget and drafts from the classes and
// the flags eng: the flags' budget, else the engine's default; the flags'
// drafts, else the drafts accepted where the fleet speculates (a lower
// bound on those verified). why is not "" where no budget is read.
func aggChunkedOf(class AggClass, eng AggEngine) (AggChunked, string) {
	var c AggChunked
	switch {
	case class.Budget > 0:
		c.Budget, c.BudgetFrom = class.Budget, class.BudgetFrom
	case eng.Read && eng.DefaultBudget > 0:
		c.Budget, c.BudgetFrom = float64(eng.DefaultBudget), AggBudgetDefault
	default:
		return c, "the step budget is not read (no engine flags, or no max-num-batched-tokens nor engine default): the chunked-prefill TTFT is unsupported"
	}
	switch {
	case eng.Read && eng.DraftTokens > 0:
		c.DraftTokens, c.DraftsFrom = float64(eng.DraftTokens), "num_speculative_tokens"
	case class.Speculative:
		c.DraftTokens, c.DraftsFrom = max(class.SpecPerStep, 0), "drafts accepted (a lower bound on those verified)"
	default:
		c.DraftsFrom = "not speculating"
	}
	return c, ""
}

// stepPrefillTokens is a step's prefill tokens a step, its usable pods'
// rate x computed prompt x ITL weighted by rate; ok false with none read.
func stepPrefillTokens(st MixtureStep) (float64, bool) {
	var s, w float64
	for i, r := range st.Ranks {
		d := rankDecode(st.RankDecodes, i)
		if !r.usable() || !(d.ITL > 0) {
			continue
		}
		s += r.Rate * r.Rate * r.Computed * d.ITL
		w += r.Rate
	}
	if !(w > 0) {
		return 0, false
	}
	return s / w, true
}

// aggDataShort is the fit window's minimum in data terms: the steps that
// read their prefill tokens a step, their cv, and why the window is too
// short ("" where it is not).
func aggDataShort(steps []MixtureStep) (n int, spread float64, why string) {
	var xs []float64
	for _, st := range steps {
		if x, ok := stepPrefillTokens(st); ok {
			xs = append(xs, x)
		}
	}
	n, spread = len(xs), cvOf(xs)
	switch {
	case n < MinAggFitSteps:
		why = fmt.Sprintf("fit window holds %d steps that read their prefill tokens a step, under %d", n, MinAggFitSteps)
	case !(spread >= MinAggPrefillSpread):
		why = fmt.Sprintf("the fit window's prefill tokens a step spread cv %.3g, under %g: its load did not move", spread, MinAggPrefillSpread)
	}
	return n, spread, why
}

// nonStreamedOf is the fit steps' median non-streamed share, read where a
// step read it (MixtureStep.NonStreamedRead).
func nonStreamedOf(steps []MixtureStep) (float64, bool) {
	var s []float64
	for _, st := range steps {
		if st.NonStreamedRead {
			s = append(s, st.NonStreamed)
		}
	}
	if len(s) == 0 {
		return 0, false
	}
	return medianOf(s), true
}

// readBoundsOf is the last fit step's router TTFT bounds that any step
// read.
func readBoundsOf(steps []MixtureStep) []float64 {
	for i := len(steps) - 1; i >= 0; i-- {
		if len(steps[i].RouterBounds) > 0 {
			return steps[i].RouterBounds
		}
	}
	return nil
}

// stepGeneration is a step's generation time a request, its decode steps
// at the pods' mean ITL; 0 with none read.
func stepGeneration(st MixtureStep) float64 {
	var itl, md, w float64
	for i, r := range st.Ranks {
		d := rankDecode(st.RankDecodes, i)
		if !(r.Rate > 0) || !(d.ITL > 0) || !(d.Output > 0) {
			continue
		}
		itl += r.Rate * d.ITL
		md += r.Rate * d.Output / (1 + max(d.SpecPerStep, 0))
		w += r.Rate
	}
	if !(w > 0) {
		return 0
	}
	return itl / w * md / w
}

// chunkRank is one pod's chunked step at its rate: the step time t, the
// budget left P, the moments of c = ceil(U/P), rho and the M/G/1 wait.
type chunkRank struct {
	t, p, md       float64
	c1, c2, c3     float64
	rho            float64
	wait, waitVar2 float64
}

// chunkAt is a pod's chunked step at lam requests a second on it, with
// computed the prompts' computed tokens; by and why name the limit it is
// past, "" with none.
func (sc *StepCost) chunkAt(lam float64, ld aggLoad, hx cumHist, slots int) (chunkRank, Bound, string) {
	var r chunkRank
	a := sc.A * lam * ld.md * ld.kvq * sc.InvKV
	if sc.PerSeq {
		a = sc.A * lam * ld.md
	}
	den := 1 - a - sc.C*lam*ld.xc
	if !(den > 0) {
		return r, BoundAggregatedStep, "the step-time equation t = B + A k(t) + c x(t) has no root at this rate: the aggregated knee"
	}
	r.t, r.md = sc.B/den, ld.md
	if !sc.PerSeq && sc.InvKV > 0 {
		if k := lam * r.t * ld.md * ld.kvq * sc.InvKV; k >= 1 {
			return r, BoundAggregatedStep, fmt.Sprintf("the KV cache fills (fill %.3g) at this rate: the aggregated knee", k)
		}
	}
	nd := lam * r.t * ld.md
	if slots > 0 && nd >= float64(slots) {
		return r, BoundBatchCap, fmt.Sprintf("the running decodes (%.4g) reach max-num-seqs %d: the aggregated knee", nd, slots)
	}
	ch := sc.Chunked
	r.p = ch.Budget - nd*(1+ch.DraftTokens)
	if !(r.p >= 1) {
		return r, BoundStepBudget, fmt.Sprintf("the running decodes' tokens (%.4g) fill the step budget %.4g: the aggregated knee", nd*(1+ch.DraftTokens), ch.Budget)
	}
	for j := range aggChunkPoints {
		c := math.Ceil(hx.ppf((float64(j)+0.5)/aggChunkPoints) / r.p)
		c = max(c, 1)
		r.c1 += c / aggChunkPoints
		r.c2 += c * c / aggChunkPoints
		r.c3 += c * c * c / aggChunkPoints
	}
	r.rho = lam * r.t * r.c1
	if !(r.rho < 1) {
		return r, BoundStepBudget, fmt.Sprintf("the prompts' chunks fill the step budget left (%.4g tokens, utilization %.3g): the aggregated knee", r.p, r.rho)
	}
	r.wait = lam * r.t * r.t * r.c2 / (2 * (1 - r.rho))
	r.waitVar2 = 2*r.wait*r.wait + lam*r.t*r.t*r.t*r.c3/(3*(1-r.rho))
	return r, "", ""
}

// chunkedFeasible is whether every pod is under its limits at the fleet's
// rate (only the limit by counts where by is not ""), and why the first pod
// past one is.
func (m RankMixture) chunkedFeasible(rate float64, ld aggLoad, hx cumHist, by Bound) (bool, string) {
	for _, p := range m.sharesAt(rate) {
		if _, b, why := m.Step.chunkAt(rate*p, ld, hx, m.Slots); why != "" && (by == "" || b == by) {
			return false, why
		}
	}
	return true, ""
}

// chunkedKnee is the fleet rate at which pods first pass limit by, NaN
// where none is passed under 1e6 requests a second.
func (m RankMixture) chunkedKnee(ld aggLoad, hx cumHist, by Bound) float64 {
	hi := 1.0
	for {
		if ok, _ := m.chunkedFeasible(hi, ld, hx, by); !ok {
			break
		}
		if hi *= 2; hi > 1e6 {
			return math.NaN()
		}
	}
	lo := 0.0
	for range 60 {
		mid := (lo + hi) / 2
		if ok, _ := m.chunkedFeasible(mid, ld, hx, by); ok {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// AggChunkedKnee is the aggregated knee of the chunked form at the prompts
// computed and prompt, in requests a second over the fleet: the shared
// knee's minimum (KneeOfResources) over the aggregated step, the batch cap
// and the step budget, each derived from the step cost (the batch cap
// stated by the flags). OK is false where m is not the chunked form.
func (m RankMixture) AggChunkedKnee(computed, prompt map[float64]float64) Least {
	if m.Step == nil || m.Step.Service != AggServiceChunkStep {
		return Least{}
	}
	ld, why := m.Step.loadOf(computed, prompt)
	hx, ok := newCumHist(computed)
	if why != "" || !ok {
		return Least{}
	}
	batch := Limit{By: BoundBatchCap, Value: math.NaN(), Source: LimitStated}
	if m.Slots > 0 {
		batch.Value = m.chunkedKnee(ld, hx, BoundBatchCap)
	}
	return KneeOfResources(nil,
		Limit{By: BoundAggregatedStep, Value: m.chunkedKnee(ld, hx, BoundAggregatedStep), Source: LimitDerived},
		batch,
		Limit{By: BoundStepBudget, Value: m.chunkedKnee(ld, hx, BoundStepBudget), Source: LimitDerived})
}

// chunkedDraws is Draws for the chunked form: n requests at fleet rate,
// each the step in progress, the first-come wait, its chunks and the
// KV-deferral wait (QP), Z by part, and the non-streamed generation (NS).
// A rate at or past the knee (AggChunkedKnee) is refused Saturated.
func (m RankMixture) chunkedDraws(rate float64, hx, hl cumHist, ld aggLoad, n int) (RankMixtureDraws, *Unanswerable) {
	if ok, why := m.chunkedFeasible(rate, ld, hx, ""); !ok {
		u := refuse(Saturated, fmt.Sprintf("at %.4g r/s: %s", rate, why))
		return RankMixtureDraws{}, &u
	}
	shares := m.sharesAt(rate)
	per := max(n/len(shares), 50)
	rng := rand.New(rand.NewPCG(mixtureSeed, uint64(len(shares))))
	out := RankMixtureDraws{Per: per, QP: make([]float64, 0, per*len(shares)), L: make([]float64, 0, per*len(shares)),
		W: make([]float64, 0, per*len(shares))}
	ns := m.Step.Chunked.NonStreamed
	var gen []float64
	if ns > 0 {
		gen = make([]float64, 0, per*len(shares))
	}
	var rhoSum float64
	for i, p := range shares {
		lam := rate * p
		r, _, _ := m.Step.chunkAt(lam, ld, hx, m.Slots)
		out.Checks.Rho = append(out.Checks.Rho, r.rho)
		rhoSum += r.rho
		if i == 0 {
			out.Checks.Relaxation = r.t * r.c1 / ((1 - r.rho) * (1 - r.rho))
		}
		pd, mdk := m.KV.at(r.rho)
		// The waiting requests' wait: E[W] / rho, its second moment
		// E[W^2] / rho.
		var shape, scale float64
		if r.rho > 0 && r.wait > 0 {
			mc := r.wait / r.rho
			vc := max(r.waitVar2/r.rho-mc*mc, 1e-12)
			shape, scale = mc*mc/vc, vc/mc
		}
		w := p / float64(per)
		for j := range per {
			u := (float64(j) + rng.Float64()) / float64(per)
			c := max(math.Ceil(hx.ppf(u)/r.p), 1)
			t := rng.Float64()*r.t + c*r.t
			if shape > 0 && rng.Float64() < r.rho {
				t += gammaDraw(rng, shape, scale)
			}
			if m.KV.Known && rng.Float64() < pd {
				t += rng.ExpFloat64() * mdk
			}
			out.QP = append(out.QP, t)
			out.L = append(out.L, hl.ppf(rng.Float64()))
			out.W = append(out.W, w)
			if gen != nil {
				g := 0.0
				if rng.Float64() < ns {
					g = r.md * r.t
				}
				gen = append(gen, g)
			}
		}
	}
	out.Z = m.Parts.draws(out.L)
	if out.Z == nil {
		// Z read as its lines, drawn here so that NS has a Z to sit on.
		out.Z = make([]float64, len(out.L))
		for i := range out.Z {
			out.Z[i] = m.A0 + m.Spread*m.Beta*out.L[i]
		}
	}
	out.NS = gen
	if m.KV.Known {
		mean := rhoSum / float64(len(shares))
		out.Checks.KVOutside = mean < m.KV.RhoLo || mean > m.KV.RhoHi
	}
	return out, nil
}

// AggChunkedFigures is the chunked form's figures read off the scored
// histogram's bounds: Continuous the quantiles before the read.
type AggChunkedFigures struct {
	Mean                  float64
	Quantiles, Continuous []float64
}

// chunkedStats is DrawStats for the chunked form: the quantiles read off
// the router histogram's bounds where the fit read them (bucketRead), the
// continuous ones kept.
func (m RankMixture) chunkedStats(d RankMixtureDraws, qs ...float64) AggChunkedFigures {
	mean, cont := d.Stats(m.A0, m.Spread*m.Beta, qs...)
	out := AggChunkedFigures{Mean: mean, Quantiles: cont, Continuous: cont}
	b := m.Step.Chunked.ReadBounds
	if len(b) == 0 || len(qs) == 0 {
		return out
	}
	ys := make([]float64, len(d.QP))
	var tw float64
	for i := range d.QP {
		ys[i] = d.ttft(i, m.A0, m.Spread*m.Beta)
		tw += d.W[i]
	}
	exceeds := func(x float64) float64 {
		var s float64
		for i, y := range ys {
			if y > x {
				s += d.W[i]
			}
		}
		return s / tw
	}
	out.Quantiles = make([]float64, len(qs))
	for k, q := range qs {
		out.Quantiles[k] = bucketRead(b, exceeds, q, cont[k])
	}
	return out
}

// AggChunkedStats is chunkedStats where m is the chunked form, and
// DrawStats's figures (Continuous the same) otherwise.
func (m RankMixture) AggChunkedStats(d RankMixtureDraws, qs ...float64) AggChunkedFigures {
	if m.Step == nil || m.Step.Service != AggServiceChunkStep {
		mean, q := m.DrawStats(d, qs...)
		return AggChunkedFigures{Mean: mean, Quantiles: q, Continuous: q}
	}
	return m.chunkedStats(d, qs...)
}

// assumedChunked is the chunked form's service in words, for assumedAgg.
func (sc *StepCost) assumedChunked(slots int) string {
	c := sc.Chunked
	parts := []string{fmt.Sprintf("S(U) = ceil(U / P) t, P = %.0f tokens (%s) - n_d (1 + %.3g drafts, %s), n_d = lambda t m_d",
		c.Budget, c.BudgetFrom, c.DraftTokens, c.DraftsFrom),
		"first come (M/G/1) on the budget left", fmt.Sprintf("fit window: %d steps, prefill tokens a step cv %.3g", c.Steps, c.Spread)}
	if slots > 0 {
		parts = append(parts, fmt.Sprintf("max-num-seqs %d bounds the running decodes", slots))
	}
	if c.NonStreamedRead {
		parts = append(parts, fmt.Sprintf("non-streamed share %.3g (1 - TPOT count / TTFT count) takes its generation", c.NonStreamed))
	}
	if len(c.ReadBounds) > 0 {
		parts = append(parts, fmt.Sprintf("percentiles read off the router histogram's %d bounds", len(c.ReadBounds)))
	}
	return strings.Join(parts, "; ")
}

// p90Of is the draws' p90 at m: read off the router histogram's bounds for
// the chunked form (chunkedStats), Stats's otherwise.
func (m RankMixture) p90Of(d RankMixtureDraws) float64 {
	if m.Step != nil && m.Step.Service == AggServiceChunkStep {
		return m.chunkedStats(d, 0.9).Quantiles[0]
	}
	_, q := d.Stats(m.A0, m.Beta, 0.9)
	return q[0]
}

// chunkedMedianP90 is the fit steps' median p90 ratio, priced over
// measured, each priced p90 read off the bounds (p90Of).
func (m RankMixture) chunkedMedianP90(all []pricedStep) float64 {
	var r []float64
	for _, p := range all {
		if p.priceError || !(p.p90 > 0) {
			continue
		}
		r = append(r, m.p90Of(p.d)/p.p90)
	}
	if len(r) == 0 {
		return 0
	}
	return medianOf(r)
}

// routerMixOf is the router's non-streamed share at a step's anchor, 1 -
// TPOT count / TTFT count held to [0, 1] (read where both counts are), and
// its TTFT histogram's finite bounds (MixtureStep.NonStreamed,
// RouterBounds).
func routerMixOf(r *domain.RouterLatency) (share float64, read bool, bounds []float64) {
	if r == nil {
		return 0, false, nil
	}
	if r.TTFTCountRate > 0 && r.TPOTCountRate > 0 {
		share, read = min(max(1-r.TPOTCountRate/r.TTFTCountRate, 0), 1), true
	}
	if h, ok := LatencyHistOf(r.TTFTBuckets); ok {
		for _, b := range h.Buckets {
			if !math.IsInf(b.UpperBound, 1) && b.UpperBound > 0 {
				bounds = append(bounds, b.UpperBound)
			}
		}
	}
	return share, read, bounds
}

// DefaultRankMixtureAggChunked is the planner's
// RankMixtureSwitches.AggChunked for the aggregated model, and
// learnreplay.PlannerSwitches's slo.SwitchV2AggChunked: off. The chunked
// form failed its pre-registered DEV score (issue #636, 2026-12-04): on
// every cell it read its own fit window's mean at 0.35 to 0.89 of measured
// and abstained by its own check, so it priced no step. It stays an off
// switch (backtest --rank-mixture-agg-chunked), and aggregated TTFT is
// unsupported by default. The slo analyzer's constructor leaves it off too.
const DefaultRankMixtureAggChunked = false
