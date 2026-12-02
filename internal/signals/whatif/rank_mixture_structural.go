package whatif

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"time"
)

// Structural TTFT (RankMixtureOptions.Structural, switch F), off by default
// and v2's only: the variant QueueRankMixtureNLLine does not read it. A
// request's TTFT is
//
//	T = F + hop + Q + c_u u + c_dev d + c_host h
//
//	F      the fixed latency, the fit window's median of the router's mean
//	       less every other term (StructuralTTFT.Fixed);
//	hop    the router's request processing: the step's own measured mean,
//	       or the fit window's median where the step records none;
//	Q      the step's measured engine queue: its prefill ranks' mean queue
//	       time, weighted by their rates;
//	u, d, h the request's uncached, device-cached and host-cached prompt
//	       tokens, from the prefill pods' computed-token rate and their
//	       cached-token rate by source (vllm:prompt_tokens_cached_by_source),
//	       each over the pod's request rate;
//	c_*    each tier's seconds a token.
//
// The costs are fitted by a regression across the prefill pods within each
// step, one intercept per step: each pod's engine TTFT less its queue time
// against its uncached, device-cached and host-cached tokens a request, one
// row a pod a cycle (TokenRow), weighted by the pod's request rate. So only
// how the pods of one step differ sets a cost, and nothing that moves every
// pod of a step together (its load, its hour) does.
//
// Each cost is fitted only where its n_eff over the fit window is at least
// MinStructuralNEff: the sum over the rows of the rate-weighted squared
// deviation of its tokens from their step's mean, over the rows' mean
// weight and the tokens' squared mean level. A cost under the gate is not
// fitted: the previous value is held where the caller has one
// (RankMixtureOptions.StructuralHeld), and every figure is flagged
// RankMixtureStructuralHeld; with no previous value the cost is not known,
// and a step whose tokens of that tier are not 0 is refused with the reason.
//
// A step is priced at its own measured means: its queue, its hop and its
// three token means. The per-request shape is the step's own uncached-token
// histogram, scaled to the step's measured uncached mean; the cached tiers
// and the queue are priced at their means, since no recorded series holds a
// request's own. Every input is a per-step or a per-pod marginal the
// recording carries: no request's (prompt, TTFT) pair and no trace is read.
//
// F replaces v2's whole equation: its A0, its between-step Beta (and so the
// spread that calibrates it), its single cost per whole-prompt token, which
// charges a cached token as an uncached one, its KV-deferral wait (by the
// measured queue) and its limited-PS prefill sojourn (c_u u is fitted on
// the engine's TTFT less its queue, so it holds the prefill time). It keeps
// v2's ranks: each step's draws are split over the fit window's rank shares,
// identical by rank, so that a read at the slowest rank (SlowestPod) has
// ranks to read. With the p90 closure (FitP90Closure) the fit window's own
// p90 is closed by the shape's scale (RankMixture.ShapeScale), which moves
// no mean; F's level is its own costs, so the closure's floor on A0 does
// not apply. F does not read the measured shape, the KV-wait mean or the
// per-request slope: each changes a part F replaces.
//
// F prices a step's measured queue, which a rate other than the step's own
// does not have: it refuses any other rate.
//
// F's level with v2's shape (RankMixtureOptions.StructuralLevel, switch G),
// off by default and v2's only: v2 is fitted as with it off, and F is
// fitted on the same window beside it. At a step, v2's draws give its mean
// and its quantiles; the mean is moved onto F's level there, and each
// quantile by the same ratio (RankMixtureDraws.leveled), so every quantile
// over the mean is v2's and the mean is F's. A step is priced only where
// both price it. With the slowest pod (SlowestPod) the quantiles moved are
// the slowest pod's. It does not read the measured shape, the p90 closure,
// the KV-wait mean or the per-request slope, which change the shape whose
// ratios it reads, nor F itself, whose shape it replaces.
//
// G at another load (CarryLevel): a fleet is priced at loads no step
// measured, so G's level, which holds the step's measured queue, is carried
// as an offset. At an anchor step (the window pooled, or a day-plan
// bucket's window) the offset is G's level less v2's mean there, at the
// step's own rate on the fit's ranks; at any rate the mean is v2's plus
// that offset, and each quantile moves by the same ratio. At the anchor's
// own rate it is G's figure; elsewhere the load response is v2's queue and
// KV-deferral wait, and the level's correction (the fixed latency, the hop
// and the tiers' costs, against v2's a0 and slope) is held as measured.

// The structural TTFT's flags.
const (
	// RankMixtureStructural is on every TTFT v2 priced with the structural
	// TTFT (RankMixtureSwitches.Structural).
	RankMixtureStructural Flag = "RankMixtureStructural"
	// RankMixtureStructuralHeld is on every TTFT the structural TTFT priced
	// with a per-token cost held at its previous value, the fit window's
	// n_eff for it under MinStructuralNEff.
	RankMixtureStructuralHeld Flag = "RankMixtureStructuralHeld"
	// RankMixtureStructuralLevel is on every TTFT v2 priced at the
	// structural TTFT's level, its quantiles over the mean v2's
	// (RankMixtureSwitches.StructuralLevel).
	RankMixtureStructuralLevel Flag = "RankMixtureStructuralLevel"
)

// MinStructuralNEff is the least n_eff over the fit window at which a
// per-token cost of the structural TTFT is fitted.
const MinStructuralNEff = 500.0

// minStructuralRows is the fewest pod rows a step needs to enter the
// within-step regression: under it its pods' deviations from their own
// mean say little.
const minStructuralRows = 6

// The structural TTFT's token tiers, in StructuralCosts' order.
const (
	TierUncached = iota
	TierDevice
	TierHost
	structuralTiers
)

// tierNames is each tier's name in words.
var tierNames = [structuralTiers]string{"uncached", "device-cached", "host-cached"}

// TokenRow is one prefill pod's reading at one cycle, as the structural
// TTFT fits it: its request rate, its engine TTFT less its queue time,
// seconds, and its uncached, device-cached and host-cached prompt tokens a
// request (MixtureCycleOf).
type TokenRow struct {
	Rate, Engine           float64
	Uncached, Device, Host float64
}

// tokens is r's tokens a request by tier.
func (r TokenRow) tokens() [structuralTiers]float64 {
	return [structuralTiers]float64{r.Uncached, r.Device, r.Host}
}

// usable says each of r's figures is read.
func (r TokenRow) usable() bool {
	return r.Rate > 0 && Finite(r.Rate) && Finite(r.Engine) && Finite(r.Uncached) && Finite(r.Device) && Finite(r.Host) &&
		r.Uncached >= 0 && r.Device >= 0 && r.Host >= 0
}

// StructuralCosts is the structural TTFT's seconds a token by tier
// (TierUncached, TierDevice, TierHost), and which are known.
type StructuralCosts struct {
	Cost  [structuralTiers]float64
	Known [structuralTiers]bool
}

// StructuralTTFT is the structural TTFT's fit (above).
type StructuralTTFT struct {
	// Costs is each tier's cost, fitted or held; Held says which were held
	// at the previous value, and Off why a cost is neither, "" where known.
	Costs StructuralCosts
	Held  [structuralTiers]bool
	Off   [structuralTiers]string
	// Fixed is F, seconds; Hop the fit window's median router hop, seconds,
	// priced on a step that records none (0 where no fit step recorded one:
	// the hop is then in Fixed).
	Fixed, Hop float64
	// at is the step priced (AtStep); nil on the fit itself.
	at *structuralStep
}

// structuralStep is one step's inputs, as the structural TTFT prices it:
// its mean TTFT (level), its uncached tokens' mean cost (uCost, c_u times
// its uncached mean), its rate, and why it is refused, "" where priced.
type structuralStep struct {
	level, uCost, rate float64
	why                string
}

// StructuralFit is the structural TTFT's fit diagnostics: each tier's n_eff
// over the fit window (NEff), whether its cost was fitted on it (Fitted);
// the pod rows and the steps the regression read; and the steps F was
// fitted on.
type StructuralFit struct {
	NEff      [structuralTiers]float64
	Fitted    [structuralTiers]bool
	Rows      int
	Steps     int
	FixedFrom int
}

// structuralInputs is a step's measured inputs: its queue and hop, seconds,
// and its token means a request by tier.
type structuralInputs struct {
	queue, hop float64
	tokens     [structuralTiers]float64
}

// inputsOf is st's measured inputs; why says which is not read, "" where all
// are. A step that records no hop of its own is priced at s.Hop.
func (s StructuralTTFT) inputsOf(st MixtureStep) (in structuralInputs, why string) {
	var qw, w float64
	for _, r := range st.Ranks {
		if r.Rate > 0 && r.QueueTime >= 0 && Finite(r.QueueTime) {
			qw += r.Rate * r.QueueTime
			w += r.Rate
		}
	}
	if !(w > 0) {
		return in, "the step's engine queue time is not measured"
	}
	in.queue = qw / w
	var tw float64
	for _, r := range st.TokenRows {
		if !r.usable() {
			continue
		}
		t := r.tokens()
		for j := range t {
			in.tokens[j] += r.Rate * t[j]
		}
		tw += r.Rate
	}
	if !(tw > 0) {
		return in, "no prefill pod of the step recorded its uncached and its cached tokens by tier"
	}
	for j := range in.tokens {
		in.tokens[j] /= tw
	}
	in.hop = s.Hop
	if st.RouterProcessingMean > 0 && Finite(st.RouterProcessingMean) {
		in.hop = st.RouterProcessingMean
	}
	return in, ""
}

// levelOf is the mean TTFT at in, and why it is not priced: a tier whose
// cost is not known, with tokens of that tier in the step, or a mean at or
// below 0.
func (s StructuralTTFT) levelOf(in structuralInputs) (float64, string) {
	level, why := s.sumOf(in)
	if why != "" {
		return 0, why
	}
	if !(level > 0) || !Finite(level) {
		// The fixed latency is a median residual and the costs carry no
		// sign constraint, so their sum can fall to 0 or below: that is no
		// TTFT, and no ratio to move a quantile by.
		return 0, fmt.Sprintf("its mean at the step's inputs is %.4g s, not a TTFT", level)
	}
	return level, ""
}

// sumOf is the fixed latency, the hop, the queue and each known cost times
// its tokens at in, of any sign, and why it is not read: a tier whose cost
// is not known, with tokens of that tier in the step. The fit reads it with
// the fixed latency still 0, to take each step's residual.
func (s StructuralTTFT) sumOf(in structuralInputs) (float64, string) {
	level := s.Fixed + in.hop + in.queue
	for j, x := range in.tokens {
		if !s.Costs.Known[j] {
			if x > 0 {
				return 0, fmt.Sprintf("the %s tokens' cost is not known (%s)", tierNames[j], s.Off[j])
			}
			continue
		}
		level += s.Costs.Cost[j] * x
	}
	return level, ""
}

// atStep is s priced at st's own measured inputs.
func (s StructuralTTFT) atStep(st MixtureStep) *StructuralTTFT {
	p := &structuralStep{rate: st.Rate}
	in, why := s.inputsOf(st)
	if why == "" {
		p.level, why = s.levelOf(in)
	}
	p.why = why
	if s.Costs.Known[TierUncached] {
		p.uCost = s.Costs.Cost[TierUncached] * in.tokens[TierUncached]
	}
	s.at = p
	return &s
}

// demeanedRow is one pod row less its step's rate-weighted means.
type demeanedRow struct {
	w, y float64
	x    [structuralTiers]float64
}

// FitStructural fits the structural TTFT on steps (above), holding a cost
// under the gate at held's where held knows it.
func FitStructural(steps []MixtureStep, held *StructuralCosts) (StructuralTTFT, StructuralFit, error) {
	var s StructuralTTFT
	var f StructuralFit
	var rows []demeanedRow
	var level [structuralTiers]float64
	for _, st := range steps {
		var use []TokenRow
		for _, r := range st.TokenRows {
			if r.usable() {
				use = append(use, r)
			}
		}
		if len(use) < minStructuralRows {
			continue
		}
		var w, my float64
		var mx [structuralTiers]float64
		for _, r := range use {
			t := r.tokens()
			w += r.Rate
			my += r.Rate * r.Engine
			for j := range t {
				mx[j] += r.Rate * t[j]
			}
		}
		my /= w
		for j := range mx {
			mx[j] /= w
		}
		for _, r := range use {
			t := r.tokens()
			d := demeanedRow{w: r.Rate, y: r.Engine - my}
			for j := range t {
				d.x[j] = t[j] - mx[j]
				level[j] += t[j]
			}
			rows = append(rows, d)
		}
		f.Steps++
	}
	f.Rows = len(rows)
	if f.Rows == 0 {
		return s, f, fmt.Errorf("no fit step has %d pod readings of the engine's TTFT less its queue and the uncached and cached "+
			"tokens by tier", minStructuralRows)
	}
	var sw float64
	for _, r := range rows {
		sw += r.w
	}
	meanW := sw / float64(f.Rows)
	var fitted []int
	for j := range level {
		lv := level[j] / float64(f.Rows)
		if lv > 0 {
			var ss float64
			for _, r := range rows {
				ss += r.w * r.x[j] * r.x[j]
			}
			f.NEff[j] = ss / meanW / (lv * lv)
		}
		switch {
		case f.NEff[j] >= MinStructuralNEff:
			fitted = append(fitted, j)
		case held != nil && held.Known[j]:
			s.Costs.Cost[j], s.Costs.Known[j], s.Held[j] = held.Cost[j], true, true
		default:
			s.Off[j] = fmt.Sprintf("n_eff %.0f over the fit window, under %.0f, and no previous value", f.NEff[j], MinStructuralNEff)
		}
	}
	if len(fitted) > 0 {
		c, ok := weightedLeastSquares(rows, fitted, s.Costs)
		for k, j := range fitted {
			if !ok {
				s.Off[j] = "the within-step regression is singular"
				continue
			}
			s.Costs.Cost[j], s.Costs.Known[j], f.Fitted[j] = c[k], true, true
		}
	}
	var hops []float64
	for _, st := range steps {
		if st.RouterProcessingMean > 0 && Finite(st.RouterProcessingMean) {
			hops = append(hops, st.RouterProcessingMean)
		}
	}
	if len(hops) > 0 {
		s.Hop = medianOf(hops)
	}
	var resid []float64
	for _, st := range steps {
		if !(st.RouterMean > 0) {
			continue
		}
		in, why := s.inputsOf(st)
		if why != "" {
			continue
		}
		lv, why := s.sumOf(in)
		if why != "" {
			continue
		}
		resid = append(resid, st.RouterMean-lv)
	}
	f.FixedFrom = len(resid)
	if len(resid) == 0 {
		why := []string{"no fit step reads the router's mean with the structural TTFT's inputs and known costs"}
		for j, off := range s.Off {
			if off != "" {
				why = append(why, fmt.Sprintf("the %s tokens' cost is not known (%s)", tierNames[j], off))
			}
		}
		return s, f, errors.New(strings.Join(why, "; "))
	}
	s.Fixed = medianOf(resid)
	return s, f, nil
}

// weightedLeastSquares is the costs of the tiers fitted, in its order, by
// weighted least squares on rows, each row's regressand less the known
// costs of the tiers not fitted (held). ok is false where the system is
// singular.
func weightedLeastSquares(rows []demeanedRow, fitted []int, known StructuralCosts) ([]float64, bool) {
	n := len(fitted)
	a := make([][]float64, n)
	for i := range a {
		a[i] = make([]float64, n+1)
	}
	for _, r := range rows {
		y := r.y
		for j := range r.x {
			if known.Known[j] {
				y -= known.Cost[j] * r.x[j]
			}
		}
		for i, ji := range fitted {
			for k, jk := range fitted {
				a[i][k] += r.w * r.x[ji] * r.x[jk]
			}
			a[i][n] += r.w * r.x[ji] * y
		}
	}
	// Gaussian elimination with partial pivoting; a pivot under 1e-12 of
	// the largest diagonal entry is a singular system.
	var scale float64
	for i := range n {
		scale = max(scale, math.Abs(a[i][i]))
	}
	for col := range n {
		p := col
		for r := col + 1; r < n; r++ {
			if math.Abs(a[r][col]) > math.Abs(a[p][col]) {
				p = r
			}
		}
		if !(math.Abs(a[p][col]) > 1e-12*scale) {
			return nil, false
		}
		a[col], a[p] = a[p], a[col]
		for r := range n {
			if r == col {
				continue
			}
			k := a[r][col] / a[col][col]
			for c := col; c <= n; c++ {
				a[r][c] -= k * a[col][c]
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

// structuralDraws is Draws for the structural TTFT: n requests at m's step
// (AtStep), each its uncached tokens drawn from computed, split over the
// ranks' shares. It refuses a step whose inputs are not read, and a rate
// other than the step's own.
func (m RankMixture) structuralDraws(rate float64, computed map[float64]float64, n int) (RankMixtureDraws, *Unanswerable) {
	p, u := m.Structural.pricedAt(rate)
	if u != nil {
		return RankMixtureDraws{}, u
	}
	hx, ok := newCumHist(computed)
	if !ok {
		u := refuse(NoPrefillCapacity, "the structural TTFT draws each request's uncached tokens from the computed-token histogram, "+
			"which holds nothing")
		return RankMixtureDraws{}, &u
	}
	if n <= 0 {
		n = DefaultMixtureDraws
	}
	shares := m.sharesAt(rate)
	if len(shares) == 0 {
		shares = []float64{1}
	}
	per := max(n/len(shares), 50)
	if m.Stratified {
		per = stratifiedPer(per, len(shares))
	}
	total := per * len(shares)
	rng := rand.New(rand.NewPCG(mixtureSeed, uint64(len(shares))))
	out := RankMixtureDraws{Per: per, QP: make([]float64, total), L: make([]float64, 0, total), W: make([]float64, 0, total),
		Structural: true, Level: p.level, ShapeScale: m.ShapeScale}
	for _, sh := range shares {
		w := sh / float64(per)
		for j := range per {
			u := rng.Float64()
			if m.Stratified {
				u = (float64(j) + u) / float64(per)
			}
			out.L = append(out.L, hx.ppf(u))
			out.W = append(out.W, w)
		}
	}
	// The uncached draws, scaled to the step's measured mean: each request's
	// cost about it is c_u U (x / mean x - 1), weighted mean 0.
	out.LMean = weightedMean(out.L, out.W)
	if out.LMean > 0 {
		out.Slope = p.uCost / out.LMean
	}
	return out, nil
}

// pricedAt is s's step (AtStep) priced at rate, refused where s is not at a
// step, where the step's inputs are not read, and at a rate other than the
// step's own (for the level, the step's own times RankMixture.AtScaledStep's
// scale).
func (s *StructuralTTFT) pricedAt(rate float64) (*structuralStep, *Unanswerable) {
	p := s.at
	switch {
	case p == nil:
		u := refuse(NoPrefillCapacity, "the structural TTFT prices a step at its own measured inputs only")
		return nil, &u
	case p.why != "":
		u := refuse(NoPrefillCapacity, "the structural TTFT: "+p.why)
		return nil, &u
	case !(math.Abs(rate-p.rate) <= 1e-9*p.rate):
		u := refuse(NoPrefillCapacity, fmt.Sprintf("the structural TTFT prices the step's measured queue at the step's own rate "+
			"(%.4g r/s), not at %.4g r/s", p.rate, rate))
		return nil, &u
	}
	return p, nil
}

// structuralLevelDraws is Draws with the structural TTFT's level
// (RankMixture.StructuralLevel): v2's draws at rate, carrying the
// structural TTFT's level at m's step (LevelOn). It refuses what either
// refuses.
func (m RankMixture) structuralLevelDraws(rate float64, computed, prompt map[float64]float64, n int) (RankMixtureDraws,
	*Unanswerable) {
	p, u := m.StructuralLevel.pricedAt(rate)
	if u != nil {
		return RankMixtureDraws{}, u
	}
	v2 := m
	v2.StructuralLevel = nil
	d, u := v2.Draws(rate, computed, prompt, n)
	if u != nil {
		return RankMixtureDraws{}, u
	}
	d.LevelOn, d.Level = true, p.level
	return d, nil
}

// leveled is v2's mean and quantiles on d moved onto the structural TTFT's
// level (LevelOn): the mean is Level and each quantile is Level times its
// ratio to v2's mean. Without the level, or with no finite v2 mean above 0
// to take the ratio to, they are returned as given; with that mean NaN, as
// Stats gives on draws with no weight.
func (d RankMixtureDraws) leveled(mean float64, quantiles []float64) (float64, []float64) {
	if !d.LevelOn || !(mean > 0) || !Finite(mean) {
		return mean, quantiles
	}
	k := d.Level / mean
	for i := range quantiles {
		quantiles[i] *= k
	}
	return d.Level, quantiles
}

// CarryLevel is m, v2 with the structural TTFT's level (StructuralLevel),
// as a fleet prices it at any load: v2 with the level's offset at st, the
// anchor step, carried (LevelShift). The offset is the level at st's own
// measured inputs less v2's mean at st's rate times scale (the fit's prefill
// pods over st's: the load on the fitted ranks, as AtScaledStep reads it),
// drawn from st's histograms. It refuses where the level does not price st
// or v2 refuses its rate. A model without the level is returned as it is.
func (m RankMixture) CarryLevel(st MixtureStep, scale float64) (RankMixture, *Unanswerable) {
	if m.StructuralLevel == nil {
		return m, nil
	}
	p := m.StructuralLevel.atStep(st).at
	if p.why != "" {
		u := refuse(NoPrefillCapacity, "the structural TTFT's level at the anchor step: "+p.why)
		return RankMixture{}, &u
	}
	v2 := m
	v2.StructuralLevel = nil
	d, u := v2.Draws(st.Rate*scale, st.Computed, st.Prompt, DefaultMixtureDraws)
	if u != nil {
		return RankMixture{}, u
	}
	mean, _ := v2.DrawStats(d)
	if !(mean > 0) || !Finite(mean) {
		u := refuse(NoPrefillCapacity, "v2 prices no mean TTFT at the anchor step to carry the structural TTFT's level from")
		return RankMixture{}, &u
	}
	v2.LevelShiftOn, v2.LevelShift = true, p.level-mean
	return v2, nil
}

// shiftedLevel is a mean and its quantiles with shift added to the mean and
// each quantile moved by the same ratio (RankMixture.LevelShift). A mean
// that is not above 0 is returned as given; one the shift takes to 0 or
// below is no TTFT, and every figure is then NaN, which the callers refuse.
func shiftedLevel(mean float64, quantiles []float64, shift float64) (float64, []float64) {
	if !(mean > 0) || !Finite(mean) {
		return mean, quantiles
	}
	nm := mean + shift
	if !(nm > 0) {
		for i := range quantiles {
			quantiles[i] = math.NaN()
		}
		return math.NaN(), quantiles
	}
	k := nm / mean
	for i := range quantiles {
		quantiles[i] *= k
	}
	return nm, quantiles
}

// assumedCarriedLevel is Assumed for v2 with the structural TTFT's level
// carried (CarryLevel): v2's line, and the offset.
func (m RankMixture) assumedCarriedLevel() string {
	v2 := m
	v2.LevelShiftOn, v2.LevelShift = false, 0
	return v2.Assumed() + fmt.Sprintf("; the mean moved by %+.3g s, the structural TTFT's level less v2's mean at the anchor "+
		"step's measured load, carried to every load, each quantile by the same ratio", m.LevelShift)
}

// fitStructuralLevel sets m's level to the structural TTFT's, fitted on
// steps as RankMixtureOptions.Structural fits it (FitStructural, with o's
// held costs), m having been fitted as v2 (RankMixtureOptions
// StructuralLevel). diag gets the structural fit and the window's median
// ratio of the priced mean, now the level, to the router's (LevelFitMean).
func (m *RankMixture) fitStructuralLevel(steps []MixtureStep, o RankMixtureOptions, diag *RankMixtureFit) error {
	s, sf, err := FitStructural(steps, o.StructuralHeld)
	if err != nil {
		return err
	}
	m.StructuralLevel = &s
	diag.Structural = &sf
	var r []float64
	for _, p := range drawSteps(*m, steps) {
		if p.priceError || !(p.mean > 0) {
			continue
		}
		if mean, _ := m.DrawStats(p.d); Finite(mean) {
			r = append(r, mean/p.mean)
		}
	}
	if len(r) > 0 {
		diag.LevelFitMean = medianOf(r)
	}
	return nil
}

// assumedStructuralLevel is Assumed for v2 with the structural TTFT's level
// (RankMixture.StructuralLevel): v2's line, and the level's.
func (m RankMixture) assumedStructuralLevel() string {
	v2 := m
	v2.StructuralLevel = nil
	s := m.StructuralLevel
	return v2.Assumed() + fmt.Sprintf("; each step's mean moved onto the structural TTFT's level (%.3g s fixed + the router's hop "+
		"+ the step's measured engine queue + each tier's cost a token times the step's measured tokens a request: %s), each "+
		"quantile by the same ratio, so every quantile over the mean is v2's", s.Fixed, s.costWords())
}

// costWords is s's costs in words, tier by tier: fitted, held or not known.
func (s StructuralTTFT) costWords() string {
	costs := make([]string, 0, len(tierNames))
	for j := range tierNames {
		switch {
		case !s.Costs.Known[j]:
			costs = append(costs, tierNames[j]+" not known ("+s.Off[j]+")")
		case s.Held[j]:
			costs = append(costs, fmt.Sprintf("%s %.3g us (held)", tierNames[j], 1e6*s.Costs.Cost[j]))
		default:
			costs = append(costs, fmt.Sprintf("%s %.3g us", tierNames[j], 1e6*s.Costs.Cost[j]))
		}
	}
	return strings.Join(costs, ", ")
}

// structuralTTFT is draw i's TTFT on the structural TTFT's draws: the step's
// level plus the shape's scale times its uncached tokens' cost about their
// mean.
func (d RankMixtureDraws) structuralTTFT(i int) float64 {
	return d.Level + d.ShapeScale*d.Slope*(d.L[i]-d.LMean)
}

// fitStructuralMixture is FitRankMixture with the structural TTFT
// (RankMixtureOptions.Structural): the fit window's rank shares, the
// structural TTFT's fit, and, where asked, the p90 closure on the shape's
// scale and the slowest pod's excess.
func fitStructuralMixture(steps []MixtureStep, o RankMixtureOptions) (RankMixture, RankMixtureFit, error) {
	shares, cv, err := ShareProfile(steps)
	if err != nil {
		return RankMixture{}, RankMixtureFit{}, err
	}
	s, sf, err := FitStructural(steps, o.StructuralHeld)
	if err != nil {
		return RankMixture{}, RankMixtureFit{}, fmt.Errorf("the structural TTFT: %w", err)
	}
	m := RankMixture{Shares: shares, Slots: o.Slots, Stratified: o.StratifiedMoments, Structural: &s, ShapeScale: 1}
	if o.SharesAtLoad {
		m.ShareRows = shareRowsOf(steps, len(shares))
	}
	diag := RankMixtureFit{Steps: len(steps), ShareCV: cv, Structural: &sf}
	start := steps[0].At.Add(-time.Nanosecond)
	diag.Span = steps[len(steps)-1].At.Sub(start) + stepLength(steps)
	diag.SpreadDefaulted = diag.Span < o.MinSpreadSpan
	all := drawSteps(m, steps)
	diag.FitP90, _ = medianP90(all, 0, 0)
	diag.FitMean = medianMeanRatio(all)
	if o.FitP90Closure && !diag.SpreadDefaulted {
		c := &FitP90Closure{FitP90Before: diag.FitP90}
		if k, atBound, ok := scaleFor(all, 0, 0); ok {
			m.ShapeScale, c.ScaleAtBound = k, atBound
		}
		diag.FitP90, _ = medianP90(scaled(all, m.ShapeScale, true), 0, 0)
		diag.Closure = c
	}
	if o.SlowestPod {
		f := fitSlowestPod(steps)
		m.SlowestPodOn, m.SlowestPodExcess = f.Off == "", f.Excess
		diag.SlowestPod = &f
	}
	return m, diag, nil
}

// medianMeanRatio is the median over ps of the priced mean over the measured
// one; 0 where no step is priced with a measured mean.
func medianMeanRatio(ps []pricedStep) float64 {
	var r []float64
	for _, p := range ps {
		if p.priceError || !(p.mean > 0) {
			continue
		}
		if m, _ := p.d.Stats(0, 0); Finite(m) {
			r = append(r, m/p.mean)
		}
	}
	if len(r) == 0 {
		return 0
	}
	return medianOf(r)
}

// RankMixtureStructuralHeldOut is RankMixtureHeldOut for the structural
// TTFT, and for v2 at its level (RankMixtureOptions.StructuralLevel): on
// the same folds, each fold's model is fitted with FitRankMixture on the
// steps before its cut alone and priced at each step after it, at its own
// A0 (which the structural TTFT does not read), its mean against the
// router's measured mean.
func RankMixtureStructuralHeldOut(steps []MixtureStep, o RankMixtureOptions, tolerance float64) HeldOutScore {
	return heldOutFolds(steps, tolerance, func(train []MixtureStep) (RankMixture, float64, bool) {
		fm, _, err := FitRankMixture(train, o)
		return fm, fm.A0, err == nil
	})
}

// assumedStructural is Assumed for the structural TTFT.
func (m RankMixture) assumedStructural() string {
	s := m.Structural
	return fmt.Sprintf("experimental TTFT model %s with the structural TTFT (OUTSIDE VALIDATED REGION): TTFT = %.3g s fixed + the "+
		"router's hop (the step's, else %.3g s) + the step's measured engine queue + each tier's cost a token times the step's "+
		"measured tokens a request, the costs fitted across the prefill pods within each step (%s), each request's uncached tokens "+
		"drawn from the step's histogram on %d ranks%s", QueueRankMixture, s.Fixed, s.Hop, s.costWords(), len(m.Shares),
		m.fitStepsAssumed())
}
