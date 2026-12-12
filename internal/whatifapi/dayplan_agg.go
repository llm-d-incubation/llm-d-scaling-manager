package whatifapi

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The day plan and POST /v1/size on a fleet with no prefill role: an
// aggregated fleet, whose pods serve prefill and decode on one engine, or a
// decode variant alone. The P/D search sizes two roles on the planner's
// prefill and decode models; here one count is sized, the pods', in
// DayNeeded.Decode, and Prefill is absent: the fleet has no prefill role.
// New pricing for a fleet type that had none, so every figure is
// provisional (DayAggregated.Provisional).
//
// The models are the ones the backtest scores an aggregated fleet with,
// fitted once on the inputs' window: the aggregated TTFT model
// (whatif.QueueRankMixtureAgg, its step cost and classes detected from the
// recording, DetectAggClass) and the aggregated TPOT line fitted on the
// same steps (whatif.FitAggTPOTLine, its axis selected). Each bucket is
// priced at its own step: its cycles pooled (whatif.MixtureStepOf), the
// aggregated TTFT model at the step's prompts, outputs and accepted drafts
// (RankMixture.AtStep), the TPOT line at its pods' measured shares.
//
// A count N is priced by splitting the bucket's rate over N pods:
//
//	TTFT(N, r) = the aggregated model at r x fitPods / N, fitPods the
//	             window's median pods (the rate its fitted ranks take);
//	TPOT(N, r) = the planner's own decode line at N pods where it prices,
//	             else the aggregated TPOT line at r x pods / N, pods the
//	             bucket's median serving pods (the rate its ranks take).
//
// Per-pod KV fill and running batch are not held at what the bucket
// measured: both models solve them from the pod's own rate by Little's law
// (StepCost.solve: k = lambda t m_d KVreq InvKV, n = lambda t m_d), so they
// fall as N grows and rise as it shrinks, and a rate whose step time has no
// root is the aggregated knee. N's limit is the highest rate at which every
// priced term holds: TTFT at its target, TPOT at its target, and the rate
// at most headroom times the knee (the planner's decode knee at N, held at
// its safe edge as the planner's fleet limit holds it, Fleet.DecodeHold;
// else the line's knee at the bucket's pods times N / pods). The bucket's
// need is the fewest pods whose limit reaches its sized rate.
//
// Always an answer: a term that cannot be priced is dropped and said
// (Refused), never the count. Where the aggregated TTFT model abstains, or
// the fleet is a decode variant alone, the count is sized on TPOT and the
// knee alone and is a lower bound (DayNeeded.AtLeast); where neither TPOT
// model prices, it is sized on TTFT and, where it is read, the knee.

// The fleet a day plan sized with no prefill role (DayAggregated.Role).
const (
	// AggregatedRoleBoth is an aggregated fleet: pods that serve prefill
	// and decode on one engine, priced on TTFT and TPOT.
	AggregatedRoleBoth = "aggregated"
	// AggregatedRoleDecodeOnly is a decode variant alone, with no prefill
	// variant: priced on TPOT and the knee only.
	AggregatedRoleDecodeOnly = "decode-only"
)

// roleAggregated is the role an aggregated fleet's refusal names.
const roleAggregated = "aggregated"

// The flags an aggregated bucket carries.
const (
	// FlagAggregatedFleet is a bucket of a fleet with no prefill role: its
	// need is the pods' count (DayNeeded.Decode), priced on the aggregated
	// models, and provisional.
	FlagAggregatedFleet = "AggregatedFleet"
	// FlagTTFTNotPriced is an aggregated bucket sized without its TTFT
	// target: the aggregated TTFT model abstained, or the fleet is a decode
	// variant alone. Its need is a lower bound.
	FlagTTFTNotPriced = "TTFTNotPriced"
	// FlagAssumedITLBFromFloor is an aggregated bucket whose TPOT and knee
	// are the planner's decode line on a B read from the floor below its
	// band, neither the line as read nor the aggregated TPOT line pricing
	// them (aggFloorB): an assumed term.
	FlagAssumedITLBFromFloor = "AssumedITLBFromFloor"
)

// Reasons an aggregated plan's refusal names.
const (
	// ReasonAggregatedTTFTNotPriced is the aggregated TTFT model abstaining,
	// or the source giving no per-rank series to fit it on.
	ReasonAggregatedTTFTNotPriced = "AggregatedTTFTNotPriced"
	// ReasonDecodeOnlyFleet is a decode variant alone: no TTFT is priced.
	ReasonDecodeOnlyFleet = "DecodeOnlyFleet"
	// ReasonAggregatedTPOTNotPriced is neither the planner's decode line
	// nor the aggregated TPOT line pricing the TPOT target.
	ReasonAggregatedTPOTNotPriced = "AggregatedTPOTNotPriced"
	// ReasonAggregatedNothingPriced is no term priced: nothing bounds the
	// pods.
	ReasonAggregatedNothingPriced = "AggregatedNothingPriced"
)

// aggPodLoad is the modelling decision on how a pod's load moves with N, in
// words (DayAggregated.PodLoad).
const aggPodLoad = "A count of N pods takes the bucket's rate split evenly over N in the bucket's measured share profile: " +
	"each pod's KV fill and running batch are solved from its own rate by Little's law, not held at what the bucket measured, " +
	"so they fall as N grows; the aggregated knee is the rate whose step time has no root."

// DayAggregated is how a day plan priced a fleet with no prefill role
// (DayPlanResponse.Aggregated): its role, how each term was priced, in
// words, and the models as fitted. Every figure of such a plan is
// provisional: new pricing for a fleet type that had none.
type DayAggregated struct {
	// Role is AggregatedRoleBoth or AggregatedRoleDecodeOnly. The counts
	// are the pods' (DayNeeded.Decode); Prefill is absent.
	Role        string `json:"role"`
	Provisional bool   `json:"provisional"`
	// TTFT, TPOT and Knee say what priced each term, or why nothing did.
	TTFT string `json:"ttft"`
	TPOT string `json:"tpot"`
	Knee string `json:"knee"`
	// PodLoad is how a pod's load, KV fill and batch move with the count.
	PodLoad string `json:"podLoad"`
	// TTFTModel is the aggregated TTFT model as fitted, an abstention
	// included; absent where the source gave no per-rank series.
	TTFTModel *TTFTModelInfo `json:"ttftModel,omitempty"`
	// TPOTLine is the aggregated TPOT line as fitted; Unidentified says why
	// it does not price.
	TPOTLine *whatif.AggTPOTLine `json:"tpotLine,omitempty"`
}

// aggModels is the aggregated models fitted once on a source with no
// prefill role (aggModelsOf).
type aggModels struct {
	role string
	// mm is the aggregated TTFT model, nil where the source gave no
	// per-rank series (noSeries says so).
	mm       *mainMixture
	noSeries string
	line     whatif.AggTPOTLine
	// lineOwnSteps says the line was fitted on the window's own steps, the
	// TTFT model having fitted none (aggModelsOf).
	lineOwnSteps bool
	// cycles is every cycle of the source, for a bucket's step; window the
	// whole window's step, priced where a bucket's own reads no pods.
	cycles []whatif.FitCycle
	window whatif.MixtureStep
	// fitPods is the window's median pods: the rate the TTFT model's
	// fitted ranks take is a fleet rate times fitPods over the count.
	fitPods int
}

// aggModelsOf fits the aggregated models on e, nil where e has a prefill
// role or no cycles.
func aggModelsOf(e *inputsEntry) *aggModels {
	if e.doc.Fleet.Prefill != nil || len(e.series) == 0 {
		return nil
	}
	m := &aggModels{role: AggregatedRoleBoth, line: whatif.AggTPOTLine{Asked: whatif.AggTPOTSelect}}
	if ClassOfInputs(&e.doc)[whatif.ClassAxisRoles] == AggregatedRoleDecodeOnly {
		m.role = AggregatedRoleDecodeOnly
	}
	m.fitPods = actualOf(e.series).Decode
	if len(e.mixture) != len(e.series) {
		m.noSeries = "the source did not give the per-rank series the aggregated models are fitted on"
		m.line.Unidentified = m.noSeries
		return m
	}
	all := make([]int, len(e.series))
	for i := range all {
		all[i] = i
	}
	m.cycles = fitCycles(e, all)
	m.window = m.stepIn(e.series[0].At.Add(-time.Nanosecond), e.series[len(e.series)-1].At)
	m.mm = fitMainMixture(e, TTFTModelOptions{Model: string(whatif.QueueRankMixtureAgg), Stratified: whatif.DefaultRankMixtureStratified}.switches())
	// The TPOT line is fitted on the steps and classes the aggregated TTFT
	// model fitted on, as the backtest fits it; where that model fitted no
	// step (it needs the router's TTFT, which the line does not), on the
	// window's own stationary steps, its classes detected on them.
	steps := m.mm.steps
	var class whatif.AggClass
	if s := m.mm.rq; s != nil && s.m.Step != nil && len(steps) > 0 {
		class = s.m.Step.Class
	} else {
		steps = whatif.AggLineSteps(m.cycles, DefaultBacktestStep)
		class = whatif.DetectAggClass(steps, aggEngineOf(e.engine.Aggregated))
		m.lineOwnSteps = true
	}
	l, err := whatif.FitAggTPOTLine(steps, class, whatif.AggTPOTSelect)
	if err != nil {
		l = whatif.AggTPOTLine{Asked: whatif.AggTPOTSelect, Unidentified: err.Error()}
	}
	m.line = l
	return m
}

// aggOnce is an inputs entry's aggregated models, fitted once on the first
// ask (inputsEntry.aggModels): a server shares the entry between requests.
type aggOnce struct {
	once sync.Once
	m    *aggModels
}

// aggModels is e's aggregated models: fitted once where e keeps them, else
// for this ask; nil where e has a prefill role or no cycles.
func (e *inputsEntry) aggModels() *aggModels {
	if e.agg == nil {
		return aggModelsOf(e)
	}
	e.agg.once.Do(func() { e.agg.m = aggModelsOf(e) })
	return e.agg.m
}

// stepIn is the source's cycles in (from, to] pooled into one step, with
// the router's arrivals over them.
func (m *aggModels) stepIn(from, to time.Time) whatif.MixtureStep {
	st := whatif.MixtureStepOf(whatif.MixtureCyclesIn(m.cycles, from, to), to)
	st.Arrival, st.ArrivalKnown = whatif.ArrivalIn(m.cycles, from, to)
	return st
}

// ttftWhy is why the aggregated TTFT model does not price, "" where it
// does.
func (m *aggModels) ttftWhy() string {
	switch {
	case m.role == AggregatedRoleDecodeOnly:
		return "a decode variant alone: its TTFT is not priced on a fleet with no prefill role and no aggregated pods"
	case m.mm == nil:
		return m.noSeries
	case !m.mm.priced():
		return "the aggregated TTFT model abstained: " + m.mm.info.Abstained
	}
	return ""
}

// info is the models as fitted, for the response.
func (m *aggModels) info() *DayAggregated {
	out := &DayAggregated{Role: m.role, Provisional: true, PodLoad: aggPodLoad}
	if m.mm != nil {
		i := m.mm.info
		out.TTFTModel = &i
	}
	l := m.line
	out.TPOTLine = &l
	return out
}

// aggGroup is one bucket's aggregated sizing: its step, the terms that
// price, and each count's limit, priced once.
type aggGroup struct {
	m *aggModels
	// k is the planner's own knobs at the bucket's shape, at no prefill.
	k Knobs
	// st is the bucket's step (the window's where windowStep), and pods
	// the serving pods its ranks split the rate over.
	st         whatif.MixtureStep
	pods       int
	windowStep bool
	// ttft and tpot say the term is priced; tpotClassic that the planner's
	// own decode line prices it, else the aggregated TPOT line does; floorB
	// that the planner's line is priced on a B read from the floor below
	// its band (aggFloorB).
	ttft, tpot, tpotClassic, floorB bool
	// kneeFrom is "planner" (the planner's decode knee), "line" (the
	// aggregated TPOT line's) or "" (none read); lineKnee is the line's at
	// the bucket's pods.
	kneeFrom string
	lineKnee float64
	// ttftQ and tpotMean are the targets' statistics; ttftTarget and
	// tpotTarget the targets, 0 where not asked.
	ttftQ                  float64
	tpotMean               bool
	ttftTarget, tpotTarget float64
	ttftModel              whatif.RankMixture
	ttftFlags              []whatif.Flag
	// ttftUnit and tpotUnit are the highest rate one pod serves under the
	// TTFT and the aggregated TPOT line's terms, nil until searched
	// (perPod): either term prices n pods at the rate over n, so n pods
	// serve n times it.
	ttftUnit, tpotUnit *float64
	fleets             map[int]Fleet
	limits             map[aggLimitKey]whatif.Result
}

// aggLimitKey is one count's limit at one headroom.
type aggLimitKey struct {
	n int
	h float64
}

// Where an aggregated knee came from (aggGroup.kneeFrom).
const (
	aggKneePlanner = "planner"
	aggKneeLine    = "line"
)

// aggGroup builds the aggregated sizing of the cycles in (from, to] (a
// bucket's, or a size's whole window), whose median serving pods are pods,
// at the planner's knobs k (its shape): which terms price, probed at rate.
// A term that does not price is refused once (refused) and the bucket
// flagged.
func (q *dayQuestion) aggGroup(from, to time.Time, k Knobs, pods int, rate float64, refused *[]DayRefusal) (*dayGroup, error) {
	m := q.agg
	a := &aggGroup{m: m, k: k, pods: pods, fleets: map[int]Fleet{}, limits: map[aggLimitKey]whatif.Result{}}
	a.k.Prefill = 0
	g := &dayGroup{agg: a, flags: []string{FlagAggregatedFleet}, limits: map[int]whatif.Result{}}
	if m.cycles != nil {
		a.st = m.stepIn(from, to)
	}
	if !(a.st.Rate > 0) || len(a.st.Ranks) == 0 || a.pods < 1 {
		a.st, a.pods, a.windowStep = m.window, m.fitPods, true
	}
	if a.windowStep && m.cycles != nil {
		g.flags = append(g.flags, FlagWindowShape)
	}
	role := roleAggregated
	if m.role == AggregatedRoleDecodeOnly {
		role = roleDecode
	}
	// TTFT: the aggregated model, where the plan asks a target.
	if !q.noTTFT {
		a.ttftTarget = q.sc.TTFT.Target
		var err error
		if a.ttftQ, err = parseStatistic("ttft.statistic", q.sc.TTFT.Statistic); err != nil {
			return nil, err
		}
		switch why := m.ttftWhy(); {
		case why != "":
			reason := ReasonAggregatedTTFTNotPriced
			if m.role == AggregatedRoleDecodeOnly {
				reason = ReasonDecodeOnlyFleet
			}
			addRefusal(refused, DayRefusal{Role: role, Term: termTTFT, Reason: reason, Detail: why,
				Hint: "Record the pods' per-rank series (an aggregated fleet's recording carries them) so that the aggregated TTFT model can be " +
					"fitted, or ask no TTFT target (--ttft none).",
				Effect: "TTFT is not priced: the pods are sized on TPOT and the knee alone, a lower bound (at least)."})
			g.flags = append(g.flags, FlagTTFTNotPriced)
		default:
			a.ttft = true
			a.ttftModel = m.mm.rq.m.AtStep(a.st)
			a.ttftFlags = m.mm.modelFlags()
		}
	}
	// TPOT and the knee: the planner's own decode line first, else the
	// aggregated TPOT line, else the planner's line on a B read from the
	// floor below its band (assumed, and flagged so).
	probe, err := a.fleet(q, max(q.bound.Decode, 1))
	if err != nil {
		return nil, err
	}
	if q.aggFloorB(a, probe, rate) {
		g.flags = append(g.flags, FlagAssumedITLBFromFloor)
		if probe, err = a.fleet(q, max(q.bound.Decode, 1)); err != nil {
			return nil, err
		}
	}
	if _, ok := valueOf(probe.DecodeKnee()); ok {
		a.kneeFrom = aggKneePlanner
	} else if x, ok := m.line.KneeRate(a.st); ok && a.pods > 0 {
		a.kneeFrom, a.lineKnee = aggKneeLine, x
	}
	if t := q.sc.TPOT; t != nil {
		a.tpotTarget, a.tpotMean = t.Target, t.Statistic == statisticMean
		mean, pct := probe.TPOTAt(rate)
		r := mean
		if !a.tpotMean {
			r = pct
		}
		// The line's refusal at the bucket's own pods, other than a rate
		// past its knee (which more pods lift), holds at every count.
		_, lineWhy, saturated := m.line.MeanTPOT(a.st, rate)
		// The planner's line prices the term where it prices both the TPOT
		// and decode's limit at the target, which is what sizes the pods.
		d, _, _ := probe.PlainLimits(a.ttftTarget, a.tpotTarget, q.sc.Headroom)
		if _, ok := valueOf(d); r != nil && !isRefusal(r) && !ok {
			r = d
		}
		switch {
		case r != nil && !isRefusal(r):
			a.tpot, a.tpotClassic = true, true
		case a.tpotMean && m.line.Unidentified == "" && (lineWhy == "" || saturated):
			a.tpot = true
		default:
			why := "the planner's decode line refuses it (" + reasonOf(r) + ")"
			switch {
			case !a.tpotMean:
				why += ", and the aggregated TPOT line prices the mean only"
			case m.line.Unidentified != "":
				why += ", and the aggregated TPOT line is not identified (" + m.line.Unidentified + ")"
			default:
				why += ", and the aggregated TPOT line refuses the bucket's step (" + lineWhy + ")"
			}
			effect := "TPOT is not priced: the pods are sized on TTFT and the knee times headroom."
			if a.kneeFrom == "" {
				effect = "TPOT is not priced, and no knee is read: the pods are sized on TTFT alone."
			}
			addRefusal(refused, DayRefusal{Role: role, Term: termTPOT, Reason: ReasonAggregatedTPOTNotPriced, Detail: why,
				Hint:   refusalHint(termTPOT, whatif.Reason(reasonOf(r))),
				Effect: effect})
			g.flags = append(g.flags, FlagTPOTNotPriced)
		}
	}
	if !a.ttft && !a.tpot && a.kneeFrom == "" {
		addRefusal(refused, DayRefusal{Role: role, Term: termDecodeKnee, Reason: ReasonAggregatedNothingPriced,
			Detail: "neither TTFT nor TPOT is priced, and no knee is read: nothing bounds the pods",
			Hint:   "Record a window in which the pods' load varies, so that a decode line or the aggregated models can be fitted.",
			Effect: nothingBoundsEffect})
		g.refused, g.refusedFor = true, ReasonAggregatedNothingPriced
	}
	return g, nil
}

// aggFloorB says the group falls back to the planner's decode line on a B
// read from the floor below its band (Assume.ITLBFromFloor), and switches
// its knobs to it: where the line as read prices neither the TPOT asked nor
// the knee, the aggregated TPOT line cannot stand in, no B is stated, and
// the floor's line prices them. The answer is the planner's own on an
// assumed term, flagged AssumedITLBFromFloor, never a refusal.
func (q *dayQuestion) aggFloorB(a *aggGroup, probe Fleet, rate float64) bool {
	if a.k.Assume.ITLB != nil || a.k.Assume.ITLBFromFloor {
		return false
	}
	_, kneeOK := valueOf(probe.DecodeKnee())
	t := q.sc.TPOT
	tpotOK := t == nil
	if t != nil {
		mean, pct := probe.TPOTAt(rate)
		r := mean
		if t.Statistic != statisticMean {
			r = pct
		}
		tpotOK = r != nil && !isRefusal(r)
	}
	_, lineWhy, saturated := a.m.line.MeanTPOT(a.st, rate)
	lineOK := a.m.line.Unidentified == "" && (lineWhy == "" || saturated) && (t == nil || t.Statistic == statisticMean)
	if (kneeOK && tpotOK) || lineOK {
		return false
	}
	k := a.k
	k.Prefill, k.Decode = 0, max(q.bound.Decode, 1)
	k.Assume.ITLBFromFloor = true
	fl, err := q.e.pricer.Fleet(k)
	if err != nil {
		return false
	}
	if _, ok := valueOf(fl.DecodeKnee()); !ok {
		return false
	}
	if t != nil {
		mean, pct := fl.TPOTAt(rate)
		r := mean
		if t.Statistic != statisticMean {
			r = pct
		}
		if r == nil || isRefusal(r) {
			return false
		}
	}
	a.k.Assume.ITLBFromFloor, a.floorB = true, true
	a.fleets = map[int]Fleet{}
	return true
}

// fleet is the planner's own fleet at n pods and no prefill, priced once.
func (a *aggGroup) fleet(q *dayQuestion, n int) (Fleet, error) {
	if fl, ok := a.fleets[n]; ok {
		return fl, nil
	}
	k := a.k
	k.Prefill, k.Decode = 0, n
	fl, err := q.e.pricer.Fleet(k)
	if err != nil {
		return nil, err
	}
	a.fleets[n] = fl
	return fl, nil
}

// knee is the aggregated knee at n pods: the planner's decode knee, else
// the line's at the bucket's pods times n over them; nil where none is
// read.
func (a *aggGroup) knee(q *dayQuestion, n int) (whatif.Result, error) {
	switch a.kneeFrom {
	case aggKneePlanner:
		fl, err := a.fleet(q, n)
		if err != nil {
			return nil, err
		}
		return fl.DecodeKnee(), nil
	case aggKneeLine:
		return whatif.Answer{Value: a.lineKnee * float64(n) / float64(a.pods), Flags: []whatif.Flag{whatif.AggregatedTPOTLine}}, nil
	}
	return nil, nil
}

// ttftAt is the TTFT at n pods and rate, at the target's statistic; nil
// where TTFT is not priced.
func (a *aggGroup) ttftAt(n int, rate float64) whatif.Result {
	if !a.ttft {
		return nil
	}
	computed, prompt := a.st.Computed, a.st.Prompt
	if len(computed) == 0 || len(prompt) == 0 {
		computed, prompt = a.m.window.Computed, a.m.window.Prompt
	}
	x := rate * float64(a.m.fitPods) / float64(n)
	v, _, u := a.ttftModel.Price(x, computed, prompt, a.ttftQ)
	if u != nil {
		u.Flags = append(u.Flags, a.ttftFlags...)
		return *u
	}
	flags := append([]whatif.Flag(nil), a.ttftFlags...)
	if top := a.m.mm.top; top > 0 && x > top*(1+1e-9) {
		flags = append(flags, whatif.RankMixtureLoadExtrapolated)
	}
	return whatif.Answer{Value: v, Flags: flags}
}

// tpotAt is the TPOT at n pods and rate, at the target's statistic; nil
// where TPOT is not priced.
func (a *aggGroup) tpotAt(q *dayQuestion, n int, rate float64) (whatif.Result, error) {
	if !a.tpot {
		return nil, nil
	}
	if a.tpotClassic {
		fl, err := a.fleet(q, n)
		if err != nil {
			return nil, err
		}
		mean, pct := fl.TPOTAt(rate)
		if a.tpotMean {
			return mean, nil
		}
		return pct, nil
	}
	v, why, saturated := a.m.line.MeanTPOT(a.st, rate*float64(a.pods)/float64(n))
	if why != "" {
		reason := whatif.NoLine
		if saturated {
			reason = whatif.Saturated
		}
		return whatif.Unanswerable{Reason: reason, Detail: why, Flags: []whatif.Flag{whatif.AggregatedTPOTLine}}, nil
	}
	return whatif.Answer{Value: v, Flags: []whatif.Flag{whatif.AggregatedTPOTLine}}, nil
}

// limit is the highest rate n pods serve at headroom h: TTFT and TPOT at
// their targets, and the rate under h times the knee (the planner's held at
// its safe edge: heldDecodeLimit); priced once per count and headroom.
// BoundBy names the term that set it. The planner's knee held at no rate
// above 0 is the limit's refusal.
func (q *dayQuestion) aggLimit(a *aggGroup, n int, h float64) (whatif.Result, error) {
	key := aggLimitKey{n, h}
	if r, ok := a.limits[key]; ok {
		return r, nil
	}
	r, err := q.aggLimitOf(a, n, h)
	if err != nil {
		return nil, err
	}
	a.limits[key] = r
	return r, nil
}

// aggLimitOf is aggLimit, not cached.
func (q *dayQuestion) aggLimitOf(a *aggGroup, n int, h float64) (whatif.Result, error) {
	type term struct {
		v     float64
		bound whatif.Bound
		flags []whatif.Flag
	}
	var terms []term
	kneeR, err := a.knee(q, n)
	if err != nil {
		return nil, err
	}
	knee, kneeOK := valueOf(kneeR)
	var kneeFlags []whatif.Flag
	if a, ok := kneeR.(whatif.Answer); ok {
		kneeFlags = a.Flags
	}
	switch {
	case a.kneeFrom == aggKneePlanner:
		// The planner's knee is held as the planner's fleet limit and the
		// plan's cap hold it (heldDecodeLimit): at its safe edge, never its
		// point; a knee held at no rate refuses the pods, and so does one
		// refused at n (heldDecodeLimit returns decode's own refusal
		// first). Dropped, the pods would be sized on TPOT and TTFT alone,
		// as if no knee bounded them.
		fl, err := a.fleet(q, n)
		if err != nil {
			return nil, err
		}
		held := heldDecodeLimit(fl, kneeR, false, h)
		v, ok := held.(whatif.Answer)
		if !ok {
			return held, nil
		}
		terms = append(terms, term{v.Value, whatif.BoundOperatingPoint, v.Flags})
	case kneeOK:
		terms = append(terms, term{h * knee, whatif.BoundOperatingPoint, kneeFlags})
	}
	if a.tpot {
		if a.tpotClassic {
			fl, err := a.fleet(q, n)
			if err != nil {
				return nil, err
			}
			d, _, _ := fl.PlainLimits(a.ttftTarget, a.tpotTarget, h)
			v, ok := valueOf(d)
			if !ok {
				return d, nil
			}
			var flags []whatif.Flag
			if x, ok := d.(whatif.Answer); ok {
				flags = x.Flags
			}
			terms = append(terms, term{v, whatif.BoundTPOT, flags})
		} else {
			v := a.perPod(&a.tpotUnit, aggTPOTTolerance, func(r float64) bool {
				t, _ := a.tpotAt(q, 1, r)
				x, ok := valueOf(t)
				return ok && x <= a.tpotTarget
			})
			terms = append(terms, term{v * float64(n), whatif.BoundTPOT, []whatif.Flag{whatif.AggregatedTPOTLine}})
		}
	}
	if a.ttft {
		v := a.perPod(&a.ttftUnit, aggTTFTTolerance, func(r float64) bool {
			x, ok := valueOf(a.ttftAt(1, r))
			return ok && x <= a.ttftTarget
		})
		terms = append(terms, term{v * float64(n), whatif.Bound("TTFT"), a.ttftFlags})
	}
	if len(terms) == 0 {
		return whatif.Unanswerable{Reason: ReasonAggregatedNothingPriced, Detail: "no term prices the pods"}, nil
	}
	best := terms[0]
	for _, t := range terms[1:] {
		if t.v < best.v {
			best = t
		}
	}
	out := whatif.Answer{Value: best.v, Basis: whatif.Basis{BoundBy: []whatif.Bound{best.bound}}}
	for _, t := range terms {
		for _, f := range t.flags {
			if !out.HasFlag(f) {
				out.Flags = append(out.Flags, f)
			}
		}
	}
	return out, nil
}

// perPod is the highest rate one pod serves under a term that splits the
// rate evenly over the pods (the aggregated TTFT model and the aggregated
// TPOT line, each priced at the rate over the count): searched once, at one
// pod, and kept in unit, so that n pods' rate under the term is n times it.
func (a *aggGroup) perPod(unit **float64, tol float64, ok func(float64) bool) float64 {
	if *unit == nil {
		v := highestRate(a.st.Rate/float64(max(a.pods, 1)), tol, ok)
		*unit = &v
	}
	return **unit
}

// The shares of a per-pod rate its search stops within: the aggregated
// TTFT model's, each step of which prices its draws, and the aggregated
// TPOT line's, which is closed-form and is searched to reachTolerance, so
// that a rate a latency read meets is one the limit reaches.
const (
	aggTTFTTolerance = 1e-4
	aggTPOTTolerance = reachTolerance / 10
)

// highestRate is the highest rate at which ok holds, ok taken to fail above
// it, within tol of it: bracketed from start (above 0) by doubling or
// halving, then bisected. +Inf where ok holds up to 2^60 times start, 0
// where it fails down to 2^-60 times it.
func highestRate(start, tol float64, ok func(float64) bool) float64 {
	if !(start > 0) || math.IsInf(start, 0) {
		start = 1
	}
	lo, hi := 0.0, start
	switch {
	case ok(start):
		lo = start
		for i := 0; ; i++ {
			if i == 60 {
				return math.Inf(1)
			}
			if hi = 2 * lo; !ok(hi) {
				break
			}
			lo = hi
		}
	default:
		for i := 0; ; i++ {
			if i == 60 {
				return 0
			}
			if lo = hi / 2; ok(lo) {
				break
			}
			hi = lo
		}
	}
	for range 80 {
		if hi-lo <= tol*lo {
			break
		}
		mid := (lo + hi) / 2
		if ok(mid) {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// aggServes says n pods serve rate on the group, at its headroom.
func (q *dayQuestion) aggServes(a *aggGroup, n int, rate float64) (bool, whatif.Result, error) {
	if n < 1 {
		return false, nil, nil
	}
	r, err := q.aggLimit(a, n, q.sc.Headroom)
	if err != nil {
		return false, nil, err
	}
	return resultReaches(r, rate, false), r, nil
}

// atLeast says an aggregated group's need is a lower bound: a TTFT target
// it did not price.
func (q *dayQuestion) aggAtLeast(a *aggGroup) bool {
	return !q.noTTFT && !a.ttft
}

// sizeAggBucket sizes db for rate on an aggregated group: the fewest pods
// whose limit reaches the rate, then the fleet it had.
func (q *dayQuestion) sizeAggBucket(ctx context.Context, g *dayGroup, db *DayBucket, rate float64) error {
	a := g.agg
	db.Flags = appendNew(db.Flags, g.flags...)
	if g.refused {
		// Nothing bounds the pods: the largest count searched, nothing known.
		q.answerRefusedBucket(db, g.refusedFor, false)
		return nil
	}
	n, ok, err := smallest(1, q.bound.Decode, func(n int) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		ok, _, err := q.aggServes(a, n, rate)
		return ok, err
	})
	if err != nil {
		return err
	}
	if !ok && alwaysAnswers(q.e.pricer) {
		// No pod count within the bound: the largest searched, flagged.
		n, ok = q.bound.Decode, true
		db.Flags = appendNew(db.Flags, FlagSLOUnmetAtMax)
	}
	if !ok {
		r, err := q.aggLimit(a, q.bound.Decode, q.sc.Headroom)
		if err != nil {
			return err
		}
		x, _ := valueOf(r)
		db.Status, db.UnmetRole, db.Verdict = BucketUnmet, roleDecode, DayVerdictUnder
		db.Unmet = &Refusal{Reason: ReasonReplicaBound, Detail: fmt.Sprintf("At %d pods, the bound, the aggregated limit is %.4g r/s, short of %.4g r/s",
			q.bound.Decode, x, rate)}
		return nil
	}
	r, err := q.aggLimit(a, n, q.sc.Headroom)
	if err != nil {
		return err
	}
	lim := figureOf(r, unitRate, false)
	db.Status, db.Needed, db.Limit = BucketSized, &DayNeeded{Decode: n, AtLeast: q.aggAtLeast(a)}, &lim
	db.Flags = appendNew(db.Flags, lim.Flags...)
	return q.aggHadVerdict(g, db, rate)
}

// aggHadVerdict judges the pods a bucket had at its rate, as hadVerdict
// judges a P/D fleet: under where they do not serve it, over where one pod
// fewer does too (withheld where the router measured the TTFT over its
// target and TTFT is priced), else match. With TTFT not priced the verdict
// judges TPOT and the knee alone (ScopeDecodeOnly).
func (q *dayQuestion) aggHadVerdict(g *dayGroup, db *DayBucket, rate float64) error {
	a := g.agg
	if !a.ttft {
		db.Scope = ScopeDecodeOnly
	}
	n := db.Actual.Decode
	ok, r, err := q.aggServes(a, n, rate)
	if err != nil {
		return err
	}
	if r != nil {
		f := figureOf(r, unitRate, false)
		db.HadLimit = &f
	}
	if !ok {
		db.Verdict = DayVerdictUnder
		return nil
	}
	fewer, _, err := q.aggServes(a, n-1, rate)
	if err != nil {
		return err
	}
	if !fewer {
		db.Verdict = DayVerdictMatch
		return nil
	}
	if m := db.MeasuredTTFT; a.ttft && m != nil && *m > q.sc.TTFT.Target {
		db.Verdict = ""
		db.Flags = appendNew(db.Flags, FlagMeasuredTTFTOverTarget)
		return nil
	}
	db.Verdict = DayVerdictOver
	return nil
}

// priceAgg is PriceAt on an aggregated group: n's pods (n.Decode) at rate
// x, by the plan's own criterion (its limit at headroom reaches x) and by
// its latency, TTFT and TPOT at their targets below the knee.
func (s *daySizing) priceAgg(ctx context.Context, a *aggGroup, pt BucketPoint, x float64) (BucketPoint, error) {
	q := s.q
	n := pt.Fleet.Decode
	pt.DecodeOnly, pt.Aggregated = true, true
	if n < 1 {
		return pt, nil
	}
	if err := ctx.Err(); err != nil {
		return pt, err
	}
	lim, err := q.aggLimit(a, n, q.sc.Headroom)
	if err != nil {
		return pt, err
	}
	one, err := q.aggLimit(a, n, 1)
	if err != nil {
		return pt, err
	}
	pt.MeetsLimit = !pt.GroupRefused && resultReaches(lim, x, false)
	pt.Limit, pt.LimitNoHeadroom, pt.LimitRefused = figureOf(lim, unitRate, false), figureOf(one, unitRate, false), refusedFor(lim)
	knee, err := a.knee(q, n)
	if err != nil {
		return pt, err
	}
	below := true
	if knee != nil {
		// DecodeKnee shows the knee's point; below judges x under the knee
		// as the limit holds it: the planner's at its safe edge
		// (underHeldKnee), as aggLimitOf sizes on it, the line's at its own.
		pt.DecodeKnee, pt.KneeRefused = figureOf(knee, unitRate, false), refusedFor(knee)
		v, ok := valueOf(knee)
		below = ok && x < v
		if ok && a.kneeFrom == aggKneePlanner {
			fl, err := a.fleet(q, n)
			if err != nil {
				return pt, err
			}
			below = underHeldKnee(fl, x)
		}
	}
	pt.MeetsTPOT, pt.MeetsTPOTBand = below, below
	if t := q.sc.TPOT; t != nil {
		r, err := a.tpotAt(q, n, x)
		if err != nil {
			return pt, err
		}
		if r == nil {
			r = whatif.Unanswerable{Reason: ReasonAggregatedTPOTNotPriced, Detail: "neither the planner's decode line nor the aggregated TPOT line prices it"}
		}
		f := figureOf(r, unitSeconds, true)
		pt.TPOT, pt.TPOTRefused = &f, refusedFor(r)
		point, band := latencyMeets(r, t.Target)
		pt.MeetsTPOT, pt.MeetsTPOTBand = point && below, band && below
	}
	// A TTFT the group does not price is named, and gates nothing: the
	// count is sized on the other terms, a lower bound (aggAtLeast).
	pt.MeetsTTFT, pt.MeetsTTFTBand = true, true
	switch {
	case q.noTTFT:
	case a.ttft:
		r := a.ttftAt(n, x)
		f := figureOf(r, unitSeconds, true)
		pt.TTFT, pt.TTFTRefused = &f, refusedFor(r)
		pt.MeetsTTFT, pt.MeetsTTFTBand = latencyMeets(r, q.sc.TTFT.Target)
	default:
		reason := ReasonAggregatedTTFTNotPriced
		if a.m.role == AggregatedRoleDecodeOnly {
			reason = ReasonDecodeOnlyFleet
		}
		r := whatif.Unanswerable{Reason: whatif.Reason(reason), Detail: a.m.ttftWhy()}
		f := figureOf(r, unitSeconds, true)
		pt.TTFT, pt.TTFTRefused = &f, refusedFor(r)
	}
	return pt, nil
}

// aggNotes is what an aggregated plan says of its pricing, and fills
// info's words from the groups it sized (each bucket its own).
func (q *dayQuestion) aggNotes(info *DayAggregated, groups []*aggGroup) []string {
	m := q.agg
	ttft, tpotClassic, tpotLine, kneePlanner, kneeLine, window, floorB := 0, 0, 0, 0, 0, 0, 0
	for _, a := range groups {
		if a.ttft {
			ttft++
		}
		if a.floorB {
			floorB++
		}
		switch {
		case a.tpotClassic:
			tpotClassic++
		case a.tpot:
			tpotLine++
		}
		switch a.kneeFrom {
		case aggKneePlanner:
			kneePlanner++
		case aggKneeLine:
			kneeLine++
		}
		if a.windowStep {
			window++
		}
	}
	n := len(groups)
	switch {
	case q.noTTFT:
		info.TTFT = "not asked: no TTFT target"
	case ttft > 0:
		info.TTFT = fmt.Sprintf("%s (%s), at each bucket's step, the rate split over the count: %d of %d buckets", TTFTModelAggLabel,
			whatif.QueueRankMixtureAgg, ttft, n)
	default:
		info.TTFT = "not priced: " + m.ttftWhy()
	}
	switch {
	case q.sc.TPOT == nil:
		info.TPOT = "not asked: no TPOT target"
	case tpotClassic+tpotLine == 0:
		info.TPOT = "not priced: neither the planner's decode line nor the aggregated TPOT line prices it"
	default:
		info.TPOT = fmt.Sprintf("the planner's decode line on %d of %d buckets, the aggregated TPOT line (%s axis) on %d", tpotClassic, n,
			m.line.Axis, tpotLine)
		if tpotLine > 0 && m.lineOwnSteps {
			info.TPOT += " (fitted on the window's own stationary steps: the aggregated TTFT model fitted none)"
		}
		if floorB > 0 {
			info.TPOT += fmt.Sprintf("; on %d of the planner's, its B is read from the floor below its band (assumed: AssumedITLBFromFloor), "+
				"neither the line as read nor the aggregated TPOT line pricing it", floorB)
		}
	}
	info.Knee = "not read: no headroom cap"
	if kneePlanner+kneeLine > 0 {
		info.Knee = fmt.Sprintf("the planner's decode knee on %d of %d buckets, the aggregated TPOT line's on %d, each times headroom %.2f",
			kneePlanner, n, kneeLine, q.sc.Headroom)
	}
	notes := []string{fmt.Sprintf("PROVISIONAL: the fleet has no prefill role (%s): each bucket's need is the pods' count (needed.decode; "+
		"no prefill is counted), new pricing for a fleet type the planner did not size before. %s TTFT: %s. TPOT: %s. Knee: %s.",
		m.role, aggPodLoad, info.TTFT, info.TPOT, info.Knee)}
	if window > 0 {
		notes = append(notes, fmt.Sprintf("%d bucket(s) read no pods of their own and are priced at the window's step (WindowShape).", window))
	}
	if m.role == AggregatedRoleDecodeOnly || (!q.noTTFT && ttft < n) {
		notes = append(notes, "Where TTFT is not priced the pods are sized on TPOT and the knee alone: a lower bound (at least), "+
			"and the verdict judges that half alone (decode only).")
	}
	return notes
}
