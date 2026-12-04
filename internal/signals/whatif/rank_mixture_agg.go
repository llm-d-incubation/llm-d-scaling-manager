package whatif

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// This file is the experimental rank-mixture TTFT model for an aggregated
// fleet (QueueRankMixtureAgg): pods that serve prefill and decode on one
// engine ("both" role), where every TTFT model of the P/D fleet prices a
// prefill pool of its own (issue #481). The queue, the mixture over the
// pods' shares, the KV-deferral wait and Z measured part by part are
// v2nl-line's (rank_mixture.go, rank_mixture_nl.go); what differs is where
// a prompt's service comes from, and what load it is priced at.
//
// Step time. An aggregated pod runs the prompts it admits as chunks inside
// its decode steps, so a step takes the aggregated ITL line's
// (itl_aggregated_shape.go)
//
//	t = B + A k + c x
//
// B the weight read, k the KV fill and x the prefill tokens the step
// computes. At a pod's request rate lambda both are Little's: x = lambda Xc t
// (Xc the mean computed prompt) and k = lambda t m_d KVreq InvKV (m_d the
// decode steps of a request, its output over 1 + the drafts accepted per
// step; KVreq the prompt plus half the output; InvKV one over the KV
// capacity, read from the fill). So
//
//	t = B / (1 - A lambda m_d KVreq InvKV - c lambda Xc)
//
// and a rate at which the denominator is not positive has no step time: it
// is refused as saturated, the aggregated knee. With a step budget b (the
// engine's max-num-batched-tokens as its flags state it; where they state
// none, the prior is a budget that never binds) a step carries at most b
// prefill tokens: past
// lambda Xc t = b the step is (B + c b)/(1 - A lambda m_d KVreq InvKV), and a
// rate whose prefill tokens a step cannot carry is refused too. Neither is
// fitted to a TTFT: B, A and c are the ITL line on the pods' own ITL, KV
// fill and prefill tokens a step (FitStepCost), InvKV Little's on the fill.
//
// Load. The pods' request rate is what they completed, and a pod past its
// knee completes no more than its capacity: a model priced at it never
// reads a load past the knee. The aggregated model is priced at the
// router's arrival rate (MixtureStep.Arrival), split over the pods by
// their measured shares; it is fitted on the completions of stationary
// steps, where the two agree.
//
// Service of a prompt of x computed tokens, one of three forms selected on
// the fit window (never fixed): "hybrid", the PS-inverted service line
// (FitPSInversion, the line serviceline.go fits) with its intercept split
// into a fixed floor and the step the prompt rides in, S0Floor + t_d + x/V;
// "pt", the step plus a fitted cost a token, t_d + c_pt x; "chunk", one step
// a budget's worth of tokens, ceil(x/b) t_d + c x, offered only where the
// flags state a budget. t_d = B + A k is the step's decode part. The
// queue in front of the service is the rank mixture's M/G/1-LPS(K), K the
// engine's max-num-seqs where the flags are read, else selected on the fit
// window from first come (K 1) and processor sharing; a request also waits
// out the residual of the step in progress, uniform on the step.
//
// Non-queue part. Z is v2nl-line's measured by part with no decode part: the
// engine's pre-queue overhead (its TTFT less its queue and prefill time) as
// a line in each request's prompt, lognormal with v2nl-line's sigma; and the
// router's remainder (its mean less the engine's TTFT) as a line at the
// step's mean prompt, drawn on the router's request-processing law where it
// is recorded (v2nl-line's remainder spread), else lognormal with a sigma
// fitted so that the fit window's router p90 reads 1, which is flagged.
//
// Model classes. Every branch above is taken on a class the planner reads
// from the recording or the engine's flags, never from a model's or a
// fleet's name (AggClass, DetectAggClass): aggregated from the pods' roles;
// K from max-num-seqs and chunked prefill; the step budget from
// max-num-batched-tokens, or the prior; speculative decoding from the
// spec-decode metrics; the KV term from the KV-fill reading; MoE
// data-parallel lockstep from the flags (named, not modelled). The classes
// detected are named in the report and the assumed line.
//
// Abstention (identifiedAgg): v2nl-line's checks on the fit window's own
// mean and p90 and its length, and the step cost's own: c or A not
// identified (the pods' prefill tokens a step or KV fill did not spread, or
// fitted at 0), or the fill not read. A model with no c or A has no knee.

// QueueRankMixtureAgg is the experimental TTFT model of an aggregated fleet
// (rank_mixture_agg.go). Experimental; only a caller that asks prices it.
const QueueRankMixtureAgg QueueModel = "rank-mixture-agg"

// AggService is the form of an aggregated prompt's service.
type AggService string

// The service forms, selected on the fit window.
const (
	AggServiceHybrid AggService = "hybrid"
	AggServicePT     AggService = "pt"
	AggServiceChunk  AggService = "chunk"
)

// AggEngine is what the aggregated pods' engine flags state, as the model
// reads them; Read false is no flags read, and every field is then 0.
type AggEngine struct {
	Read bool `json:"read"`
	// Slots is K, max-num-seqs with chunked prefill, 1 without, 0 not
	// stated (capacity.EngineParams.PrefillSlots).
	Slots int `json:"slots,omitempty"`
	// Chunked is chunked prefill on.
	Chunked bool `json:"chunked,omitempty"`
	// Budget is the tokens a step schedules (max-num-batched-tokens), 0
	// not stated.
	Budget int64 `json:"budget,omitempty"`
	// DataParallel is the ranks of a data-parallel group and ExpertParallel
	// MoE expert parallelism on: with both, the ranks step in lockstep.
	DataParallel   int  `json:"dataParallel,omitempty"`
	ExpertParallel bool `json:"expertParallel,omitempty"`
	// DefaultBudget is the engine's own step budget where the flags state
	// none (capacity.EngineParams.EffectiveMaxBatchedTokens), and
	// DraftTokens the drafts a speculating step verifies
	// (num_speculative_tokens), 0 not speculating or not read. Only the
	// chunked form reads them (RankMixtureOptions.AggChunked).
	DefaultBudget int64 `json:"defaultBudget,omitempty"`
	DraftTokens   int   `json:"draftTokens,omitempty"`
}

// StepCost is an aggregated pod's step: t = B + A k + C x seconds, k the KV
// fill and x the prefill tokens of the step; InvKV is one over the KV
// capacity in tokens (k = lambda t m_d KVreq InvKV). S0Floor, CPT and
// Budget are the service forms' (AggService): the hybrid's floor, seconds;
// pt's cost a token, seconds; the tokens a step carries, 0 none bound.
// Output and Spec are the requests' mean output and drafts accepted a step
// (the fit window's, or the priced step's: AtStep); Xc and L the mean
// computed and whole prompt priced, 0 read from the histograms priced.
type StepCost struct {
	B, A, C, InvKV float64
	S0Floor, CPT   float64
	Budget         float64
	Service        AggService
	Output, Spec   float64
	Xc, L          float64
	// AIdentified and CIdentified say A and C were fitted above 0 on a
	// KV fill and prefill tokens a step that spread (MinComputedCV); R2 is
	// the ITL line's on the Rows pod-steps it was fitted on.
	AIdentified, CIdentified bool
	R2                       float64
	Rows                     int
	// SelectScore is the selected form's score on the fit window
	// (selectScore), Class the model classes detected, and
	// RemainderSigmaFitted says the remainder's spread was calibrated to
	// the fit window's router p90 (no router processing law recorded).
	SelectScore          float64
	Class                AggClass
	RemainderSigmaFitted bool
	// PerSeq says A is a cost a running sequence, not a KV fill: k is then
	// the running sequences, lambda t m_d by Little's law, and no KV cap
	// binds it (AggTPOTLine's running axis); false on v2agg's own.
	PerSeq bool
	// Structural is the structural level fitted beside the step cost
	// (RankMixtureOptions.AggStructural); nil where it is off.
	Structural *AggStructural
	// Chunked is the chunked form's reading (AggServiceChunkStep,
	// rank_mixture_agg_chunked.go); its zero value where the form is off.
	Chunked AggChunked
}

// AggClass is the model classes the aggregated fit detected, each from
// the recording or the engine's flags (DetectAggClass).
type AggClass struct {
	// EngineRead says the pods' engine flags were read.
	EngineRead bool `json:"engineRead"`
	// Slots is K priced; SlotsFrom where it came from: the flags
	// ("max-num-seqs"), or "selected on the fit window".
	Slots     int    `json:"slots"`
	SlotsFrom string `json:"slotsFrom"`
	// Chunked is chunked prefill as the flags state it (false not read).
	Chunked bool `json:"chunked,omitempty"`
	// Budget is the step budget priced, 0 none; BudgetFrom
	// "max-num-batched-tokens" or AggBudgetPrior; BindsShare the share of
	// the fit window's computed prompts over it.
	Budget     float64 `json:"budget,omitempty"`
	BudgetFrom string  `json:"budgetFrom"`
	BindsShare float64 `json:"bindsShare,omitempty"`
	// Speculative is speculative decoding, read from the spec-decode
	// metrics; SpecPerStep the drafts accepted a step.
	Speculative bool    `json:"speculative,omitempty"`
	SpecPerStep float64 `json:"specPerStep,omitempty"`
	// KVRead is the KV fill read on the pods.
	KVRead bool `json:"kvRead"`
	// Lockstep is MoE expert parallelism over a data-parallel group, from
	// the flags: its ranks step together. Named, not modelled.
	Lockstep bool `json:"lockstep,omitempty"`
}

// Names is the classes in words, for the assumed line.
func (c AggClass) Names() []string {
	out := []string{"aggregated (pods of the both role)"}
	if c.EngineRead {
		out = append(out, "engine flags read")
	} else {
		out = append(out, "engine flags not read")
	}
	out = append(out, fmt.Sprintf("K %d from %s", c.Slots, c.SlotsFrom))
	if c.Chunked {
		out = append(out, "chunked prefill")
	}
	switch {
	case c.Budget > 0:
		out = append(out, fmt.Sprintf("step budget %.0f tokens from %s (%.2g%% of computed prompts over it)", c.Budget, c.BudgetFrom,
			100*c.BindsShare))
	default:
		out = append(out, "step budget "+c.BudgetFrom)
	}
	if c.Speculative {
		out = append(out, fmt.Sprintf("speculative decoding (%.3g drafts accepted a step, from the spec-decode metrics)", c.SpecPerStep))
	}
	if c.KVRead {
		out = append(out, "KV fill read")
	} else {
		out = append(out, "KV fill not read")
	}
	if c.Lockstep {
		out = append(out, "MoE data-parallel lockstep (from the flags; not modelled)")
	}
	return out
}

// DetectAggClass is the classes steps and the engine's flags eng read: K,
// chunked prefill, the step budget where the flags state it, speculative
// decoding, the KV fill and lockstep. A budget not stated is left to
// FitStepCost's prior (BudgetFrom ""), and K not stated is selected
// ("selected on the fit window").
func DetectAggClass(steps []MixtureStep, eng AggEngine) AggClass {
	c := AggClass{EngineRead: eng.Read, Chunked: eng.Read && eng.Chunked, SlotsFrom: "selected on the fit window"}
	if eng.Read && eng.Slots > 0 {
		c.Slots, c.SlotsFrom = eng.Slots, "max-num-seqs"
	}
	if eng.Read && eng.Chunked && eng.Budget > 0 {
		c.Budget, c.BudgetFrom = float64(eng.Budget), "max-num-batched-tokens"
	}
	c.Lockstep = eng.Read && eng.ExpertParallel && eng.DataParallel > 1
	var spec []float64
	kv, rows := 0, 0
	for _, st := range steps {
		for i := range st.Ranks {
			d := rankDecode(st.RankDecodes, i)
			if !(d.ITL > 0) {
				continue
			}
			rows++
			if d.KVFill >= 0 {
				kv++
			}
			if d.SpecPerStep >= 0 {
				spec = append(spec, d.SpecPerStep)
			}
		}
	}
	c.KVRead = rows > 0 && 2*kv >= rows
	if rows > 0 && 2*len(spec) >= rows {
		c.Speculative, c.SpecPerStep = true, medianOf(spec)
	}
	if c.Budget > 0 {
		c.BindsShare = budgetShare(steps, c.Budget)
	}
	return c
}

// budgetShare is the share of steps' pooled computed prompts over b tokens.
func budgetShare(steps []MixtureStep, b float64) float64 {
	pooled := map[float64]float64{}
	for _, st := range steps {
		for le, v := range st.Computed {
			pooled[le] += v
		}
	}
	h, ok := newCumHist(pooled)
	if !ok {
		return 0
	}
	// The share at or under b, read inside its bucket as the draws are.
	lo, hi := 0.0, 1.0
	for range 40 {
		mid := (lo + hi) / 2
		if h.ppf(mid) <= b {
			lo = mid
		} else {
			hi = mid
		}
	}
	return 1 - lo
}

// aggLoad is one priced step's means: computed and whole prompt, the decode
// steps of a request and its KV tokens.
type aggLoad struct{ xc, l, md, kvq float64 }

// loadOf is the load the step cost prices at: its own Xc and L where set,
// else the histograms' means. why is not "" where neither is read.
func (sc *StepCost) loadOf(computed, prompt map[float64]float64) (aggLoad, string) {
	xc, l := sc.Xc, sc.L
	if !(xc > 0) {
		xc, _ = CumulativeMean(computed)
	}
	if !(l > 0) {
		l, _ = CumulativeMean(prompt)
	}
	if !(xc > 0) || !(l > 0) || !(sc.Output > 0) {
		return aggLoad{}, "the aggregated step cost needs the computed and whole prompts and the output length"
	}
	return aggLoad{xc: xc, l: l, md: sc.Output / (1 + max(sc.Spec, 0)), kvq: l + sc.Output/2}, ""
}

// solve is the step time t and its decode part td at a pod's rate lam; why
// is not "" where the rate has none (the aggregated knee).
func (sc *StepCost) solve(lam float64, ld aggLoad) (t, td float64, why string) {
	a := sc.A * lam * ld.md * ld.kvq * sc.InvKV
	if sc.PerSeq {
		a = sc.A * lam * ld.md
	}
	den := 1 - a - sc.C*lam*ld.xc
	switch {
	case den > 0 && (sc.Budget <= 0 || lam*ld.xc*sc.B/den <= sc.Budget):
		t = sc.B / den
	case sc.Budget > 0 && 1-a > 0:
		t = (sc.B + sc.C*sc.Budget) / (1 - a)
		if lam*ld.xc*t > sc.Budget {
			return 0, 0, fmt.Sprintf("its prefill tokens a step (%.4g) exceed the step budget (%.4g): the aggregated knee", lam*ld.xc*t, sc.Budget)
		}
	default:
		return 0, 0, "the step-time equation t = B + A k(t) + c x(t) has no root at this rate: the aggregated knee"
	}
	k := lam * t * ld.md * ld.kvq * sc.InvKV
	if sc.PerSeq {
		k = lam * t * ld.md
	}
	if sc.InvKV > 0 && k >= 1 && !sc.PerSeq {
		return 0, 0, fmt.Sprintf("the KV cache fills (fill %.3g) at this rate: the aggregated knee", k)
	}
	return t, sc.B + sc.A*k, ""
}

// service is a prompt's service of x computed tokens in a step whose
// decode part is td, on the service line's rate v (the hybrid's).
func (sc *StepCost) service(x, td, v float64) float64 {
	switch sc.Service {
	case AggServiceChunk:
		n := 1.0
		if sc.Budget > 0 {
			n = math.Ceil(x / sc.Budget)
		}
		return n*td + sc.C*x
	case AggServicePT:
		return td + sc.CPT*x
	}
	return sc.S0Floor + td + x/v
}

// atStep is m priced at st's own load (AtStep), or m where it is neither
// the aggregated model nor the structural TTFT, as the model or as its
// level.
func (m RankMixture) atStep(st MixtureStep) RankMixture {
	if m.Step == nil && m.Structural == nil && m.StructuralLevel == nil {
		return m
	}
	return m.AtStep(st)
}

// AtScaledStep is AtStep for a step priced on a fleet other than the fit's,
// scale being the fit's prefill pods over the step's. The structural TTFT's
// level (StructuralLevel) stays the step's own, at its measured inputs,
// but v2's draws under it are taken at the step's rate times scale, the
// load on the fitted ranks, as v2 alone is priced. Any other model is
// AtStep's.
func (m RankMixture) AtScaledStep(st MixtureStep, scale float64) RankMixture {
	m = m.AtStep(st)
	if m.StructuralLevel == nil || m.StructuralLevel.at == nil {
		return m
	}
	s, at := *m.StructuralLevel, *m.StructuralLevel.at
	at.rate *= scale
	s.at = &at
	m.StructuralLevel = &s
	return m
}

// AtStep is the aggregated model priced at st's own means: its computed
// and whole prompt, and its pods' output and accepted drafts where read;
// what st does not read stays the fit window's. The structural TTFT
// (RankMixture.Structural, or StructuralLevel for the level alone) is
// priced at st's measured queue, hop and token means. Any other model is m.
func (m RankMixture) AtStep(st MixtureStep) RankMixture {
	if m.Structural != nil {
		m.Structural = m.Structural.atStep(st)
		return m
	}
	if m.StructuralLevel != nil {
		m.StructuralLevel = m.StructuralLevel.atStep(st)
		return m
	}
	if m.Step == nil {
		return m
	}
	sc := *m.Step
	if x := st.xbar(); x > 0 {
		sc.Xc = x
	}
	if st.PromptMean > 0 {
		sc.L = st.PromptMean
	}
	var ol, wol, sp, wsp float64
	for i, r := range st.Ranks {
		d := rankDecode(st.RankDecodes, i)
		if r.Rate > 0 && d.Output > 0 {
			ol += r.Rate * d.Output
			wol += r.Rate
		}
		if r.Rate > 0 && d.SpecPerStep >= 0 && d.ITL > 0 {
			sp += r.Rate * d.SpecPerStep
			wsp += r.Rate
		}
	}
	if wol > 0 {
		sc.Output = ol / wol
	}
	if wsp > 0 && sc.Class.Speculative {
		sc.Spec = sp / wsp
	}
	m.Step = &sc
	return m
}

// PriceRate is the rate the aggregated model prices st at: the router's
// arrivals where read, else the pods' completions with arrivalKnown false
// (a rate past the knee then reads as one under it).
func (st MixtureStep) PriceRate() (rate float64, arrivalKnown bool) {
	if st.ArrivalKnown && st.Arrival > 0 && Finite(st.Arrival) {
		return st.Arrival, true
	}
	return st.Rate, false
}

// aggRow is one usable aggregated rank-step of the step-cost fit.
type aggRow struct {
	itl, k, x, w, rate, xc, l, ol, spec, s, n float64
}

// aggRows is the usable aggregated ranks of steps.
func aggRows(steps []MixtureStep) []aggRow {
	var out []aggRow
	for _, st := range steps {
		for i, r := range st.Ranks {
			d := rankDecode(st.RankDecodes, i)
			if !r.usable() || !(d.ITL > 0) || !(d.Output > 0) || !(r.Prompt > 0) {
				continue
			}
			w := d.GenRate
			if !(w > 0) {
				w = r.Rate * d.Output
			}
			out = append(out, aggRow{itl: d.ITL, k: d.KVFill, x: r.Rate * r.Computed * d.ITL, w: w, rate: r.Rate, xc: r.Computed,
				l: r.Prompt, ol: d.Output, spec: d.SpecPerStep, s: r.PrefillTime / (1 + r.Rate*r.PrefillTime), n: d.Running})
		}
	}
	return out
}

// nnls is the weighted least-squares fit of y on the columns of x with
// every coefficient held at 0 or above: the best of the free fits on each
// subset of the columns whose coefficients are all non-negative (exact for
// the few columns it is used on). ok is false where no subset fits.
func nnls(x [][]float64, y, w []float64) (coef []float64, ok bool) {
	p := len(x)
	best, bestE := []float64(nil), math.Inf(1)
	for mask := 1; mask < 1<<p; mask++ {
		var cols []int
		for j := range p {
			if mask&(1<<j) != 0 {
				cols = append(cols, j)
			}
		}
		c, fit := wls(x, y, w, cols)
		if !fit || slices.ContainsFunc(c, func(v float64) bool { return v < 0 }) {
			continue
		}
		full := make([]float64, p)
		for i, j := range cols {
			full[j] = c[i]
		}
		var e float64
		for i := range y {
			r := y[i]
			for j := range p {
				r -= full[j] * x[j][i]
			}
			e += w[i] * r * r
		}
		if e < bestE {
			best, bestE = full, e
		}
	}
	return best, best != nil
}

// wls is the weighted least-squares coefficients of y on the columns cols
// of x, by the normal equations; ok false where they are singular.
func wls(x [][]float64, y, w []float64, cols []int) ([]float64, bool) {
	n := len(cols)
	a := make([][]float64, n)
	for i := range a {
		a[i] = make([]float64, n+1)
	}
	for r := range y {
		for i, ci := range cols {
			for j, cj := range cols {
				a[i][j] += w[r] * x[ci][r] * x[cj][r]
			}
			a[i][n] += w[r] * x[ci][r] * y[r]
		}
	}
	for i := range n {
		piv := i
		for r := i + 1; r < n; r++ {
			if math.Abs(a[r][i]) > math.Abs(a[piv][i]) {
				piv = r
			}
		}
		a[i], a[piv] = a[piv], a[i]
		if math.Abs(a[i][i]) < 1e-300 {
			return nil, false
		}
		for r := range n {
			if r == i {
				continue
			}
			f := a[r][i] / a[i][i]
			for c := i; c <= n; c++ {
				a[r][c] -= f * a[i][c]
			}
		}
	}
	out := make([]float64, n)
	for i := range n {
		out[i] = a[i][n] / a[i][i]
		if !Finite(out[i]) {
			return nil, false
		}
	}
	return out, true
}

// AggBudgetPrior is the step budget's source where the flags state none:
// the prior, a budget that never binds. A budget is not fitted from the
// service: a chunked service, ceil(x/b) t_d, and the line's x/V read the
// same at b about t_d V, so the two are not told apart.
const AggBudgetPrior = "not stated: priced as never binding (the prior; the service does not identify a budget)"

// FitStepCost fits an aggregated pod's step cost on steps' usable ranks:
// the ITL line t = B + A k + C x by non-negative weighted least squares
// (weights the ranks' generation tokens a second), InvKV by Little's law on
// the fill, and the service forms' S0Floor (from the service line s0, v,
// FitPSInversion) and CPT. The step budget is class's where the flags
// state one; otherwise it is the prior, never binding (AggBudgetPrior).
func FitStepCost(steps []MixtureStep, class AggClass, s0, v float64) (StepCost, error) {
	rows := aggRows(steps)
	if len(rows) < 8 {
		return StepCost{}, fmt.Errorf("the aggregated step cost needs the pods' ITL, KV fill, output, prompt and prefill time on 8 rank-steps, got %d",
			len(rows))
	}
	sc := StepCost{Rows: len(rows), Class: class}
	var ks, xs, ys, ws, ones []float64
	for _, r := range rows {
		if class.KVRead && r.k < 0 {
			continue
		}
		ks = append(ks, max(r.k, 0))
		xs, ys, ws, ones = append(xs, r.x), append(ys, r.itl), append(ws, r.w), append(ones, 1)
	}
	cols := [][]float64{ones, xs}
	if class.KVRead {
		cols = [][]float64{ones, ks, xs}
	}
	coef, ok := nnls(cols, ys, ws)
	if !ok {
		return StepCost{}, errors.New("the aggregated ITL line did not fit")
	}
	if class.KVRead {
		sc.B, sc.A, sc.C = coef[0], coef[1], coef[2]
	} else {
		sc.B, sc.C = coef[0], coef[1]
	}
	var ybar, wt float64
	for i := range ys {
		ybar += ws[i] * ys[i]
		wt += ws[i]
	}
	ybar /= wt
	var sse, sst float64
	for i := range ys {
		p := sc.B + sc.C*xs[i]
		if class.KVRead {
			p += sc.A * ks[i]
		}
		sse += ws[i] * (ys[i] - p) * (ys[i] - p)
		sst += ws[i] * (ys[i] - ybar) * (ys[i] - ybar)
	}
	if sst > 0 {
		sc.R2 = 1 - sse/sst
	}
	sc.CIdentified = sc.C > 0 && cvOf(xs) >= MinComputedCV
	sc.AIdentified = class.KVRead && sc.A > 0 && cvOf(ks) >= MinComputedCV
	var inv, ols, specs, tds []float64
	for _, r := range rows {
		ols = append(ols, r.ol)
		if r.spec >= 0 {
			specs = append(specs, r.spec)
		}
		md := r.ol / (1 + max(r.spec, 0))
		if r.k > 0 {
			inv = append(inv, r.k/(r.rate*r.itl*md*(r.l+r.ol/2)))
		}
		tds = append(tds, sc.B+sc.A*max(r.k, 0))
	}
	if class.KVRead && len(inv) > 0 {
		sc.InvKV = medianOf(inv)
	}
	sc.Output = medianOf(ols)
	if class.Speculative && len(specs) > 0 {
		sc.Spec = medianOf(specs)
	}
	sc.S0Floor = max(s0-medianOf(tds), 0)
	var num, den float64
	for i, r := range rows {
		num += (r.s - tds[i]) * r.xc
		den += r.xc * r.xc
	}
	if den > 0 {
		sc.CPT = max(num/den, 0)
	}
	sc.Budget = class.Budget
	if class.BudgetFrom == "" {
		// The service alone does not identify a budget: ceil(x/b) t_d and
		// x/V read the same at b about t_d V. A budget not stated is the
		// prior, never binding, and named.
		sc.Class.BudgetFrom = AggBudgetPrior
	}
	return sc, nil
}

// aggSelectSteps is the most fit steps the form selection prices.
const aggSelectSteps = 60

// aggSelectDraws is the draws a step is priced with in the selection.
const aggSelectDraws = 1500

// MeasuredQueuePrefill is a step's measured queue and prefill time, the
// pods' mean weighted by rate, seconds; ok false with none read.
func MeasuredQueuePrefill(st MixtureStep) (float64, bool) {
	var s, w float64
	for _, r := range st.Ranks {
		if r.usable() {
			s += r.Rate * (r.QueueTime + r.PrefillTime)
			w += r.Rate
		}
	}
	if !(w > 0) {
		return 0, false
	}
	return s / w, true
}

// QueuePrefillMean is the draws' mean queue and prefill time, seconds:
// the engine side, Z left out.
func (d RankMixtureDraws) QueuePrefillMean() float64 {
	var s, w float64
	for i := range d.QP {
		s += d.QP[i] * d.W[i]
		w += d.W[i]
	}
	return s / w
}

// subsample is at most n of steps, evenly spaced.
func subsample(steps []MixtureStep, n int) []MixtureStep {
	if len(steps) <= n {
		return steps
	}
	out := make([]MixtureStep, 0, n)
	for i := range n {
		out = append(out, steps[i*len(steps)/n])
	}
	return out
}

// selectScore is the median |log| of priced over measured queue and
// prefill time on steps, at m with its KV-deferral wait fitted; a step m
// refuses scores 5 (as the prototype did: a refusal on a fit step is a bad
// fit).
func selectScore(m RankMixture, steps []MixtureStep) float64 {
	var errs []float64
	for _, st := range steps {
		meas, ok := MeasuredQueuePrefill(st)
		if !ok || !(meas > 0) {
			continue
		}
		d, u := m.atStep(st).Draws(st.Rate, st.Computed, st.Prompt, aggSelectDraws)
		if u != nil {
			errs = append(errs, 5)
			continue
		}
		errs = append(errs, math.Abs(math.Log(d.QueuePrefillMean()/meas)))
	}
	if len(errs) == 0 {
		return math.Inf(1)
	}
	return medianOf(errs)
}

// fitKVAgg is the KV-deferral wait fitted at the utilization the
// aggregated model prices each step at, held at its top (KVHold).
func fitKVAgg(m RankMixture, steps []MixtureStep) KVDeferral {
	m.KV = KVDeferral{}
	kv, err := fitKVDeferralAt(steps, func(st MixtureStep) (float64, bool) {
		d, u := m.atStep(st).Draws(st.Rate, st.Computed, st.Prompt, 600)
		if u != nil || len(d.Checks.Rho) == 0 {
			return 0, false
		}
		var s float64
		for _, r := range d.Checks.Rho {
			s += r
		}
		return s / float64(len(d.Checks.Rho)), true
	})
	if err != nil {
		return KVDeferral{}
	}
	kv.RhoHold = kv.RhoHi
	return kv
}

// FitRankMixtureAgg fits QueueRankMixtureAgg on the fit window's steps (in
// time order): the core's shares and service line (FitCore, with v2nl-line's
// fit-step fixes and stratified draws on), the step cost (FitStepCost), K
// and the service form selected on the fit steps' measured queue and
// prefill time (selectScore) among the candidates the classes allow, the
// KV-deferral wait at the model's own utilization, and Z by part. o.Agg is
// the engine's flags as read.
func FitRankMixtureAgg(steps []MixtureStep, o RankMixtureOptions) (RankMixture, RankMixtureFit, error) {
	if len(steps) < 8 {
		return RankMixture{}, RankMixtureFit{}, fmt.Errorf("the rank mixture needs at least 8 steps to fit, got %d", len(steps))
	}
	eng := AggEngine{}
	if o.Agg != nil {
		eng = *o.Agg
	}
	co := o
	co.CleanFitSteps, co.SharesAtLoad, co.StratifiedMoments, co.NoKV, co.NoPrompt = true, true, true, true, true
	m, cv, err := FitCore(steps, co)
	if err != nil {
		return RankMixture{}, RankMixtureFit{}, err
	}
	class := DetectAggClass(steps, eng)
	sc, err := FitStepCost(steps, class, m.S0, m.V)
	if err != nil {
		return RankMixture{}, RankMixtureFit{}, err
	}
	diag := RankMixtureFit{Steps: len(steps), ShareCV: cv}
	if len(steps) > 1 {
		diag.Span = steps[len(steps)-1].At.Sub(steps[0].At) + stepLength(steps)
	}
	diag.SpreadDefaulted = diag.Span < o.MinSpreadSpan
	slots := []int{1, 0}
	if class.SlotsFrom == "max-num-seqs" {
		slots = []int{class.Slots}
	}
	services := []AggService{AggServiceHybrid, AggServicePT}
	if sc.Budget > 0 {
		services = append(services, AggServiceChunk)
	}
	if o.AggChunked {
		// The chunked form alone, on the budget it reads; its fit window's
		// minimum is in data terms, not hours (rank_mixture_agg_chunked.go).
		ch, why := aggChunkedOf(class, eng)
		if why != "" {
			return RankMixture{}, RankMixtureFit{}, errors.New(why)
		}
		ch.Steps, ch.Spread, ch.Short = aggDataShort(steps)
		ch.NonStreamed, ch.NonStreamedRead = nonStreamedOf(steps)
		ch.ReadBounds = readBoundsOf(steps)
		sc.Chunked = ch
		diag.SpreadDefaulted = false
		services = []AggService{AggServiceChunkStep}
		if class.Slots == 0 {
			// K not stated by the flags: no batch cap.
			slots = []int{0}
		}
	}
	sub := subsample(steps, aggSelectSteps)
	bestScore := math.Inf(1)
	var best RankMixture
	for _, k := range slots {
		for _, svc := range services {
			c := m
			s := sc
			s.Service = svc
			c.Step, c.Slots = &s, k
			c.KV = fitKVAgg(c, steps)
			if score := selectScore(c, sub); score < bestScore {
				bestScore, best = score, c
			}
		}
	}
	if best.Step == nil {
		return RankMixture{}, RankMixtureFit{}, errors.New("no service form priced the fit window")
	}
	m = best
	m.Step.SelectScore = bestScore
	if o.AggStructural != AggStructuralOff {
		s, err := FitAggStructural(steps, o.AggStructural)
		if err != nil {
			return RankMixture{}, RankMixtureFit{}, err
		}
		m.Step.Structural = &s
	}
	m.Step.Class.Slots = m.Slots
	m.KVHold, m.RemainderSpread = true, true
	parts, unid, err := fitZPartsAgg(steps, m.Step.Service == AggServiceChunkStep && m.Step.Chunked.NonStreamedRead)
	if err != nil {
		return RankMixture{}, RankMixtureFit{}, err
	}
	m.BetaUnidentified = unid
	m.Parts = &parts
	m.A0 = parts.Overhead.A + parts.Remainder.A
	m.BetaOverhead, m.BetaRemainder = parts.Overhead.B, parts.Remainder.B
	m.Beta = m.BetaOverhead + m.BetaRemainder
	m.fitSigmas(steps)
	parts.Remainder.Shape, parts.Remainder.ShapeMean = remainderShape(steps)
	if parts.Remainder.Shape == nil {
		m.fitRemainderSigma(steps)
		m.Step.RemainderSigmaFitted = true
	}
	all := drawSteps(m, steps)
	var means []float64
	for _, p := range all {
		if p.priceError || !(p.mean > 0) {
			continue
		}
		mean, _ := p.d.Stats(m.A0, m.Beta)
		means = append(means, mean/p.mean)
	}
	if len(means) == 0 {
		return RankMixture{}, RankMixtureFit{}, errors.New("the fit window prices no step with a measured mean")
	}
	diag.FitMean = medianOf(means)
	diag.FitP90, _ = medianP90(all, m.A0, 1)
	if m.Step.Service == AggServiceChunkStep {
		// The fit window's p90 read as it is scored, off the router
		// histogram's bounds.
		diag.FitP90 = m.chunkedMedianP90(all)
	}
	return m, diag, nil
}

// fitZPartsAgg is Z by part on aggregated steps: the engine's pre-queue
// overhead on each rank's mean prompt (as FitZParts), and the router's
// remainder, its mean less the engine's TTFT, on the step's mean prompt,
// read at the requests' mean prompt (ZPart.AtMean). There is no decode
// engine: the decode part is 0, named "decode (aggregated)". With
// nonStreamed (the chunked form, rank_mixture_agg_chunked.go) the remainder
// is taken net of each step's non-streamed share times its generation,
// which the form prices apart.
func fitZPartsAgg(steps []MixtureStep, nonStreamed bool) (ZParts, []string, error) {
	lo, ov, _, _, _ := zSeries(steps)
	var ls, rem []float64
	for _, st := range steps {
		if st.PromptMean > 0 && st.PrefillTTFT > 0 && st.RouterMean > 0 {
			r := st.RouterMean - st.PrefillTTFT
			if nonStreamed && st.NonStreamedRead {
				r -= st.NonStreamed * stepGeneration(st)
			}
			ls = append(ls, st.PromptMean)
			rem = append(rem, r)
		}
	}
	if len(lo) == 0 || len(ls) == 0 {
		return ZParts{}, nil, errors.New("the non-queue parts need the pods' TTFT and the steps' router means")
	}
	p := ZParts{Overhead: fitZPart(lo, ov), Remainder: fitZPart(ls, rem)}
	p.Remainder.AtMean = true
	unid := []string{"decode (aggregated)"}
	if !p.Overhead.Identified {
		unid = append(unid, "overhead")
	}
	if !p.Remainder.Identified {
		unid = append(unid, "remainder")
	}
	return p, unid, nil
}

// fitRemainderSigma sets the remainder's lognormal sigma so that the fit
// window's median router p90 ratio is 1, where the router's processing law
// is not recorded: a calibration, flagged (StepCost.RemainderSigmaFitted).
func (m *RankMixture) fitRemainderSigma(steps []MixtureStep) {
	all := drawSteps(*m, steps)
	ratio := func(sigma float64) float64 {
		m.Parts.Remainder.Sigma = sigma
		var r []float64
		for _, p := range all {
			if p.priceError || !(p.p90 > 0) {
				continue
			}
			d := p.d
			if z := m.Parts.draws(d.L); z != nil || d.NS == nil {
				d.Z = z
			}
			r = append(r, m.p90Of(d)/p.p90)
		}
		if len(r) == 0 {
			return 1
		}
		return medianOf(r)
	}
	lo, hi := 0.0, MaxPartSigma
	switch {
	case ratio(lo) >= 1:
		m.Parts.Remainder.Sigma = 0
		return
	case ratio(hi) < 1:
		m.Parts.Remainder.Sigma = hi
		return
	}
	for range spreadIterations {
		mid := (lo + hi) / 2
		if ratio(mid) < 1 {
			lo = mid
		} else {
			hi = mid
		}
	}
	m.Parts.Remainder.Sigma = (lo + hi) / 2
}

// identifiedAgg is Identified for QueueRankMixtureAgg: v2nl-line's checks
// on the fit window's own mean and p90 and its length, and the step cost's
// identification; K not read is selected, not abstained on.
func (rq *RankMixtureFitted) identifiedAgg() *RankMixtureFitted {
	r := rq.Report
	var why []string
	if a := r.Aggregated; a != nil {
		if !a.CIdentified {
			why = append(why, "the step's prefill-token cost c not identified (the pods' prefill tokens a step did not spread, or c fitted 0)")
		}
		switch {
		case !a.Class.KVRead:
			why = append(why, "the pods' KV fill not read: the step's KV term A not identified")
		case !a.AIdentified:
			why = append(why, "the step's KV term A not identified (the pods' KV fill did not spread, or A fitted 0)")
		}
	}
	if r.ServiceProportional {
		why = append(why, "prefill service not identified (one prompt length)")
	}
	if a := r.Aggregated; a != nil && a.Structural != nil && a.Structural.Unidentified != "" {
		why = append(why, "the structural level not identified: "+a.Structural.Unidentified)
	}
	if a := r.Aggregated; a != nil && a.Chunked != nil && a.Chunked.Short != "" {
		why = append(why, a.Chunked.Short+": too little data for its own checks")
	}
	if r.SpreadDefaulted {
		why = append(why, fmt.Sprintf("fit window under %s: too short for its own checks", r.Window()))
	}
	switch a := r.Aggregated; {
	case a != nil && a.Structural != nil && a.Structural.Mode.OwnSpread():
		// A mode that prices its own spread replaces v2agg's checks on its line
		// by its own.
		if a.Structural.Unidentified == "" {
			why = append(why, a.Structural.spreadChecks()...)
		}
	default:
		if !(r.FitMean >= MinNLFitMean && r.FitMean <= MaxNLFitMean) {
			why = append(why, fmt.Sprintf("the fit window's own mean not priced (median ratio %.3g, outside %g-%g)",
				r.FitMean, MinNLFitMean, MaxNLFitMean))
		}
		if !(r.FitP90 >= MinNLFitP90 && r.FitP90 <= MaxNLFitMean) {
			why = append(why, fmt.Sprintf("the fit window's own p90 not priced (median ratio %.3g, outside %g-%g)",
				r.FitP90, MinNLFitP90, MaxNLFitMean))
		}
	}
	if len(why) == 0 {
		return rq
	}
	rq.Report.Abstained = strings.Join(why, "; ")
	return rq
}

// RankMixtureAgg is the aggregated model's step cost and classes, as a
// report carries it (RankMixtureReport.Aggregated).
type RankMixtureAgg struct {
	B           float64    `json:"b"`
	A           float64    `json:"a"`
	C           float64    `json:"c"`
	InvKV       float64    `json:"invKV"`
	S0Floor     float64    `json:"s0Floor"`
	CPT         float64    `json:"cpt"`
	Budget      float64    `json:"budget,omitempty"`
	Service     AggService `json:"service"`
	Output      float64    `json:"output"`
	Spec        float64    `json:"spec,omitempty"`
	AIdentified bool       `json:"aIdentified"`
	CIdentified bool       `json:"cIdentified"`
	R2          float64    `json:"r2"`
	Rows        int        `json:"rows"`
	SelectScore float64    `json:"selectScore"`
	Class       AggClass   `json:"class"`
	// Classes is Class in words.
	Classes []string `json:"classes"`
	// RemainderSigmaFitted says the remainder's spread was calibrated to
	// the fit window's router p90, the router's processing law not
	// recorded.
	RemainderSigmaFitted bool    `json:"remainderSigmaFitted,omitempty"`
	RemainderSigma       float64 `json:"remainderSigma,omitempty"`
	// Structural is the structural level where it was asked
	// (RankMixtureOptions.AggStructural); nil where it is off.
	Structural *AggStructural `json:"structural,omitempty"`
	// Chunked is the chunked form's reading where it was asked
	// (RankMixtureOptions.AggChunked); nil where it is off.
	Chunked *AggChunked `json:"chunked,omitempty"`
}

// aggReport is m's step cost as a report carries it; nil where m is not
// the aggregated model.
func (m RankMixture) aggReport() *RankMixtureAgg {
	sc := m.Step
	if sc == nil {
		return nil
	}
	r := &RankMixtureAgg{B: sc.B, A: sc.A, C: sc.C, InvKV: sc.InvKV, S0Floor: sc.S0Floor, CPT: sc.CPT, Budget: sc.Budget,
		Service: sc.Service, Output: sc.Output, Spec: sc.Spec, AIdentified: sc.AIdentified, CIdentified: sc.CIdentified, R2: sc.R2,
		Rows: sc.Rows, SelectScore: sc.SelectScore, Class: sc.Class, Classes: sc.Class.Names(),
		RemainderSigmaFitted: sc.RemainderSigmaFitted, Structural: sc.Structural}
	if m.Parts != nil {
		r.RemainderSigma = m.Parts.Remainder.Sigma
	}
	if sc.Service == AggServiceChunkStep {
		c := sc.Chunked
		r.Chunked = &c
	}
	return r
}

// assumedAgg is Assumed for QueueRankMixtureAgg.
func (m RankMixture) assumedAgg() string {
	sc := m.Step
	busiest := 0.0
	if len(m.Shares) > 0 {
		busiest = m.Shares[0] * float64(len(m.Shares))
	}
	kv := noKVDeferral
	if m.KV.Known {
		kv = fmt.Sprintf("KV-deferral wait p_d = %.3g + %.3g rho, m_d = %.3g + %.3g rho s (fitted over rho %.3g-%.3g, held past it)",
			m.KV.P0, m.KV.P1, m.KV.M0, m.KV.M1, m.KV.RhoLo, m.KV.RhoHi)
	}
	queue := fmt.Sprintf("%s (K = %d)", QueueLimitedProcessorSharing, m.Slots)
	if m.Slots <= 0 {
		queue = string(QueueProcessorSharing)
	}
	svc := map[AggService]string{
		AggServiceHybrid: fmt.Sprintf("S(x) = %.3g s + t_d + x / %.4g tok/s", sc.S0Floor, m.V),
		AggServicePT:     fmt.Sprintf("S(x) = t_d + %.3g us x x", sc.CPT*1e6),
		AggServiceChunk:  fmt.Sprintf("S(x) = ceil(x / %.0f) t_d + %.3g us x x", sc.Budget, sc.C*1e6),
	}[sc.Service]
	if sc.Service == AggServiceChunkStep {
		svc, queue = sc.assumedChunked(m.Slots), "the chunked step's first-come queue"
	}
	rem := "on the router's processing law"
	if p := m.Parts; p != nil && p.Remainder.Shape == nil {
		rem = fmt.Sprintf("lognormal, sigma %.3g calibrated to the fit window's router p90", p.Remainder.Sigma)
	}
	p := m.Parts
	return fmt.Sprintf("experimental TTFT model %s (OUTSIDE VALIDATED REGION): classes %s; step t = %.4g s + %.4g x k + %.4g us x x "+
		"(R2 %.2g on %d pod-steps), k = lambda t m_d KVreq / %.4g tokens, no root refused as saturated; priced at the router's arrivals; "+
		"%s per pod on %d pods (busiest share %.3g of the mean), service %s (form %s, selected on the fit window), plus the residual "+
		"of the step in progress; %s; Z measured by part, not calibrated: overhead %.3g s + %.3g us x L (sigma %.3g), no decode part, "+
		"router remainder %.3g s + %.3g us x the mean prompt (%s)",
		QueueRankMixtureAgg, strings.Join(sc.Class.Names(), ", "), sc.B, sc.A, sc.C*1e6, sc.R2, sc.Rows, 1/math.Max(sc.InvKV, 1e-300),
		queue, len(m.Shares), busiest, svc, sc.Service, kv, p.Overhead.A, p.Overhead.B*1e6, p.Overhead.Sigma,
		p.Remainder.A, p.Remainder.B*1e6, rem)
}

// ArrivalIn is the router's mean arrival rate over the cycles in (from,
// to], requests a second: known only where every such cycle read the
// router's rate (FitCycle.RateKnown) and one read a positive rate.
func ArrivalIn(cycles []FitCycle, from, to time.Time) (rate float64, known bool) {
	n := 0
	for i := range cycles {
		c := cycles[i]
		if !c.At.After(from) || c.At.After(to) {
			continue
		}
		if !c.RateKnown || !Finite(c.Rate) {
			return 0, false
		}
		rate += c.Rate
		n++
	}
	if n == 0 || !(rate > 0) {
		return 0, false
	}
	return rate / float64(n), true
}

// RankMixtureAggHeldOut is RankMixtureHeldOut for QueueRankMixtureAgg: on
// the same folds, each fold's model fitted with FitRankMixtureAgg on the
// steps before its cut alone and priced as fitted.
func RankMixtureAggHeldOut(steps []MixtureStep, o RankMixtureOptions, tolerance float64) HeldOutScore {
	return heldOutFolds(steps, tolerance, func(train []MixtureStep) (RankMixture, float64, bool) {
		fm, _, err := FitRankMixtureAgg(train, o)
		return fm, fm.A0, err == nil
	})
}

// AggregatedAtCompletions is an aggregated TTFT priced at the pods'
// completions because the step did not read the router's arrivals: a rate
// past the knee reads there as one at about the knee, and is not refused.
const AggregatedAtCompletions Flag = "AggregatedAtCompletions"
