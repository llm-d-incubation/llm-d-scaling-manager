package slo

import (
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The capacity planner's latency models by class (whatif.ModelByClass), in
// the v2 learners: with SwitchClassTable on, each refit reads the model's
// class from its window, with the planner's own reader
// (whatif.ClassSignals.ReadRoles), and fits the models the planner's table
// earns that class, by the planner's own choice (whatif.SelectModels) and
// chain: the TTFT model, its fallback without the variant's modes where it
// abstains (whatif.ModelSelection.FellBack; an entry that names one), and
// the classic figure past both; the TPOT model, or the classic one. A
// chosen model that abstains holds its fit in use for ModelHoldFor, as
// without the switch, and no fallback replaces a fit so held. A class the table holds no
// model for fits no v2 model: its figures are the default model's alone.
// The figures published name the model that priced and the table's reason
// (modelPredictions), so the controller and the planner pick the same model
// for the same class and give the same figure on the same cycles
// (TestClassTableParity_*, cmd/capacity-planner).
//
// Off (a replay's choice), the learners fit v2 or the slo switches' recipe
// whatever the class, and the figures carry no model.

// SwitchClassTable is the replay switch for the v2 learners choosing their
// models by the planner's class table. On from the constructor, since its
// replay on the client day's P/D recording and three shadow-run models
// published no figure worse against measured than without it (issue #169);
// the planner's replay runs it on too (learnreplay.PlannerSwitches). Over the slo
// switches' recipe (SwitchV2NLLine, SwitchV2KVHold,
// SwitchV2RemainderSpread), as the table is over the planner's defaults: a
// model the table earns is fitted with the table's modes, and a class it
// holds none for fits none.
const SwitchClassTable = "slo-class-table"

// modelChoice is the models the class table chose at one refit
// (whatif.SelectModels), and, once fitted, how each priced: ttftChose and
// tpotChose say the table chose a model before the fit, which a fit that
// abstains leaves true. ttftFirst is the TTFT choice before the fit.
type modelChoice struct {
	ttft, tpot           whatif.ModelSelection
	ttftChose, tpotChose bool
	ttftFirst            whatif.ModelSelection
}

// choiceOf is the choice of the models the table chose, before fitting.
func choiceOf(ttft, tpot whatif.ModelSelection) *modelChoice {
	return &modelChoice{ttft: ttft, tpot: tpot, ttftChose: ttft.Model != "", tpotChose: tpot.Model != "", ttftFirst: ttft}
}

// fellBack says the TTFT model the table chose abstained and its fallback
// priced in its place (whatif.ModelSelection.FellBack).
func (c *modelChoice) fellBack() bool {
	return c.ttftFirst.Fallback != "" && c.ttft.Model == c.ttftFirst.Fallback
}

// holdsChosen says the fit in use is the model first's own, the table's
// choice before a fit, fitted no more than ModelHoldFor before now: where
// that model abstains, it is held as without the switch, and a fallback
// that priced does not replace it.
func (l *ttftLearner) holdsChosen(first whatif.ModelSelection, now time.Time) bool {
	return first.Model != "" && !l.fittedAt.IsZero() && now.Sub(l.fittedAt) <= ModelHoldFor &&
		l.sel.Model == first.Model && l.sel.NoModes == first.NoModes
}

// rolePods is one cycle's serving pods of the window's prefill and decode
// variants, -1 for a variant the cycle did not name: what the class's R and
// N read (whatif.ClassSignals.ReadRoles), as the planner reads them over
// its replay (learnreplay.State.ServingReplicas).
type rolePods struct {
	at              time.Time
	prefill, decode int
}

// variantServing is variant's serving replicas in in, its current replicas
// less its pending ones, as the planner's replay counts them; -1 where in
// does not name it.
func variantServing(in domain.AnalyzerInput, variant string) int {
	if variant == "" {
		return -1
	}
	for _, vs := range in.VariantStates {
		if vs.VariantName == variant {
			return max(vs.CurrentReplicas-vs.PendingReplicas, 0)
		}
	}
	return -1
}

// variantRole is variant's role in in, "" where in does not name it.
func variantRole(in domain.AnalyzerInput, variant string) string {
	for _, vs := range in.VariantStates {
		if vs.VariantName == variant {
			return vs.Role
		}
	}
	return ""
}

// notePodsLocked files the cycle's serving pods of each role into w, kept
// as its cycles are: one closer than ModelCycleSpacing to the last kept is
// not, and none older than ModelWindow or past modelMaxCycles stays. Callers
// hold a.mu.
func (w *modelWindow) notePodsLocked(in domain.AnalyzerInput, now time.Time) {
	if role := variantRole(in, w.decode); role != "" {
		w.decodeRole = role
	}
	if n := len(w.pods); n == 0 || now.Sub(w.pods[n-1].at) >= ModelCycleSpacing {
		w.pods = append(w.pods, rolePods{at: now, prefill: variantServing(in, w.prefill), decode: variantServing(in, w.decode)})
	}
	cut := 0
	for cut < len(w.pods) && !w.pods[cut].at.After(now.Add(-ModelWindow)) {
		cut++
	}
	cut = max(cut, len(w.pods)-modelMaxCycles)
	if cut > 0 {
		w.pods = slices.Delete(w.pods, 0, cut)
	}
}

// classOf is the class of the fleet w's pods read: R, N and L, through the
// planner's reader. pods is a copy of w.pods.
func classOf(prefill, decodeRole string, pods []rolePods) whatif.ModelClass {
	var s whatif.ClassSignals
	pp, dp := make([]int, len(pods)), make([]int, len(pods))
	var from, to time.Time
	for i, p := range pods {
		pp[i], dp[i] = p.prefill, p.decode
	}
	if n := len(pods); n > 0 {
		from, to = pods[0].at, pods[n-1].at
	}
	s.ReadRoles(prefill != "", decodeRole, pp, dp, from, to)
	return whatif.ClassOf(s)
}

// modelTable is the table the v2 learners choose by: whatif.ModelByClass,
// or a test's.
func (a *Analyzer) modelTable() []whatif.ClassModels {
	if a.classModels != nil {
		return a.classModels
	}
	// The analyzer has no aggregated TPOT line: an entry that prices its
	// TPOT through one is not this table's (whatif.WithoutAggLine).
	return whatif.WithoutAggLine(whatif.ModelByClass)
}

// tableSwitches is the TTFT learner's fit switches for the model sel chose:
// modelMixtureSwitches with the fold spread the analyzer runs, the variant
// for QueueRankMixtureNLLine, with both its modes unless sel prices it
// without them, as the planner fits the table's model
// (whatifapi.byClass).
func (a *Analyzer) tableSwitches(model string, noModes bool) whatif.RankMixtureSwitches {
	sw := modelMixtureSwitches
	sw.HeldOutFoldSpread, sw.ShareLoadCurve = a.v2HeldOutFoldSpread, a.v2ShareLoadCurve
	if model == string(whatif.QueueRankMixtureNLLine) {
		sw.NLLine, sw.KVHold, sw.RemainderSpread = true, !noModes, !noModes
	}
	return sw
}

// tableReadsProcessing says a model the table can earn reads the router's
// request-processing histogram: the variant with its modes.
func tableReadsProcessing(table []whatif.ClassModels) bool {
	return slices.ContainsFunc(table, func(e whatif.ClassModels) bool {
		return e.TTFT == string(whatif.QueueRankMixtureNLLine) && !e.TTFTNoModes
	})
}

// keepsProcessing says the window keeps the router's request-processing
// histogram: the remainder spread runs (SwitchV2RemainderSpread), or the
// class table can earn a model that reads it.
func (a *Analyzer) keepsProcessing() bool {
	return a.v2RemainderSpread || a.classTable && tableReadsProcessing(a.modelTable())
}

// ttftFitOf is the TTFT fit of the window with the switches given: on its
// cycles, or with asSteps (SwitchV2WindowEvidence) on its steps.
func (a *Analyzer) ttftFitOf(cycles []whatif.FitCycle, steps []whatif.FitStep, asSteps bool, slots int) func(whatif.RankMixtureSwitches) whatif.MixtureWindowFit {
	return func(sw whatif.RankMixtureSwitches) whatif.MixtureWindowFit {
		if asSteps {
			return whatif.FitMixtureWindowSteps(steps, slots, modelHeldOutTolerance, sw)
		}
		return a.fitMixtureWindow(cycles, ModelStep, slots, modelHeldOutTolerance, sw)
	}
}

// fitByClass fits the TTFT model sel chose with fit, and where it abstains,
// sel's fallback without the variant's modes in its place, as the planner
// fits the table's chain (whatifapi.fitMainMixtureOf); it returns the fit
// and sel once priced: the model that fitted, or the classic one with why.
// A sel that chose no model fits none.
func (a *Analyzer) fitByClass(fit func(whatif.RankMixtureSwitches) whatif.MixtureWindowFit, sel whatif.ModelSelection) (whatif.MixtureWindowFit, whatif.ModelSelection) {
	if sel.Model == "" {
		return whatif.MixtureWindowFit{Fitted: whatif.AbstainedRankMixture(sel.Reason)}, sel
	}
	tt := fit(a.tableSwitches(sel.Model, sel.NoModes))
	why := tt.Abstained()
	if why == "" {
		return tt, sel
	}
	if sel.Fallback == "" || sel.Fallback == sel.Model {
		return tt, sel.Abstained(why)
	}
	fb := fit(a.tableSwitches(sel.Fallback, true))
	return fb, sel.FellBack(why, fb.Abstained())
}
