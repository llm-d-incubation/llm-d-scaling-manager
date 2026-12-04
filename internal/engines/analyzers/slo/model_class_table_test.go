package slo

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// classFits stubs a's fits: the TTFT fit abstains for v2 (the rank mixture
// as shipped) and prices for the variant; the TPOT fit prices. It returns
// what each was asked.
func classFits(a *Analyzer) (ttft *[]whatif.RankMixtureSwitches, tpot *[]string) {
	var asked []whatif.RankMixtureSwitches
	var models []string
	a.fitMixtureWindow = func(_ []whatif.FitCycle, _ time.Duration, _ int, _ float64, sw whatif.RankMixtureSwitches) whatif.MixtureWindowFit {
		asked = append(asked, sw)
		if !sw.NLLine {
			return whatif.MixtureWindowFit{Fitted: whatif.AbstainedRankMixture("stub: v2 abstains")}
		}
		return pricedMixture()
	}
	a.fitTPOTWindow = func(_ []whatif.FitCycle, _ time.Duration, _, _ int, model string, _ int) whatif.TPOTWindowFit {
		models = append(models, model)
		return pricedTPOT()
	}
	return &asked, &models
}

// classWindow is a window whose pods read the class R (pd with a prefill
// variant, agg without one) over span, with a fit in use for both learners
// from a minute before t0.
func classWindow(prefill string, t0 time.Time, span time.Duration) *modelWindow {
	w := &modelWindow{prefill: prefill, decode: "d", decodeRole: domain.RoleDecode,
		cycles: []whatif.FitCycle{{At: t0.Add(-span)}, {At: t0}},
		pods:   []rolePods{{at: t0.Add(-span), prefill: 2, decode: 2}, {at: t0, prefill: 2, decode: 2}}}
	if prefill == "" {
		w.decodeRole = domain.RoleBoth
		w.pods = []rolePods{{at: t0.Add(-span), prefill: -1, decode: 2}, {at: t0, prefill: -1, decode: 2}}
	}
	w.ttft = ttftLearner{fit: pricedMixture(), fittedAt: t0.Add(-time.Minute), prefill: 2}
	w.tpot = tpotLearner{fit: pricedTPOT(), fittedAt: t0.Add(-time.Minute)}
	return w
}

// classTableOn is an analyzer with the class table on and its fits
// stubbed (classFits), and the v2 fixes off (v2FixesOff): its stubbed
// fits score no fold, and the tables' recipes are asked as before.
func classTableOn(t *testing.T) (*Analyzer, *[]whatif.RankMixtureSwitches, *[]string) {
	t.Helper()
	a := v2FixesOff(t, New(nil, nil))
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchClassTable: true}))
	ttft, tpot := classFits(a)
	return a, ttft, tpot
}

// The class table is on from the constructor, and a replay switch that turns
// it off. On, the router's processing histogram is asked for exactly when a
// model the planner's table can earn reads it; off, it is not.
func TestClassTable_OnFromTheConstructor(t *testing.T) {
	a := New(nil, nil)
	assert.True(t, a.classTable)
	assert.Contains(t, ReplaySwitchNames(), SwitchClassTable)
	assert.Equal(t, tableReadsProcessing(whatif.ModelByClass), a.keepsProcessing())
	assert.Equal(t, tableReadsProcessing(whatif.ModelByClass), a.ReadsRouterProcessing())

	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchClassTable: false}))
	assert.False(t, a.classTable)
	assert.False(t, a.keepsProcessing(), "off: the window keeps no processing histogram")
	assert.False(t, a.ReadsRouterProcessing())
}

// tableOff is a with the class table off, as a replay sets it: the tests of
// the learners' own fit and gates, which the table would otherwise choose a
// model for by the window's class.
func tableOff(t *testing.T, a *Analyzer) *Analyzer {
	t.Helper()
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchClassTable: false}))
	return a
}

// On a P/D fleet over a long window (R=pd,L=long), the learners fit what
// the planner's table earns it: v2 as shipped, and TPOT v2; where v2
// abstains, no other model is fitted (the entry names no fallback), the
// fit in use is held as without the switch, and the pick says v2
// abstained, in the planner's words. A short window (R=pd,L=short) fits
// the variant without its modes alone, and the classic TPOT: no
// distribution is fitted, and the fit in use is dropped, not held.
//
// Negative controls: on the parent the long window fitted v2 and then the
// variant without its modes, which replaced the fit in use; off, the same
// window fits the slo switches' recipe (modelMixtureSwitches) once, and
// picks nothing.
func TestClassTable_TheLearnersFitTheTablesChain(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	v2 := modelMixtureSwitches
	noModes := modelMixtureSwitches
	noModes.NLLine = true

	a, asked, tpots := classTableOn(t)
	w := classWindow("p", t0, 12*time.Hour+5*time.Minute)
	held := w.ttft.fit
	a.refitModel("ns", "m", w, t0)
	assert.Equal(t, []whatif.RankMixtureSwitches{v2}, *asked, "v2 alone: no model is validated behind it")
	assert.Equal(t, []string{whatif.TPOTRenewalLognormal}, *tpots)
	sel := w.ttft.lastSel
	assert.Empty(t, sel.Model, "v2 abstained: the classic figure")
	assert.Equal(t, "classic: v2 abstained (stub: v2 abstains)", sel.Reason)
	assert.True(t, w.ttft.held, "the fit in use is held, as without the switch")
	assert.Equal(t, held, w.ttft.fit)
	assert.Equal(t, t0.Add(-time.Minute), w.ttft.fittedAt)
	assert.Equal(t, whatif.TPOTRenewalLognormal, w.tpot.sel.Model)
	assert.True(t, w.tpot.sel.Provisional)

	a, asked, tpots = classTableOn(t)
	w = classWindow("p", t0, 2*time.Hour)
	a.refitModel("ns", "m", w, t0)
	assert.Equal(t, []whatif.RankMixtureSwitches{noModes}, *asked, "the variant without its modes alone")
	assert.Empty(t, *tpots, "the classic TPOT: no distribution fitted")
	assert.Contains(t, w.ttft.sel.Reason, "v2nl-line without modes for class cell R=pd,L=short")
	assert.Equal(t, "classic: no TPOT model validated for this class", w.tpot.sel.Reason)
	assert.True(t, w.tpot.fittedAt.IsZero(), "the classic TPOT holds no fit")

	off := v2FixesOff(t, tableOff(t, New(nil, nil)))
	asked, tpots = classFits(off)
	w = classWindow("p", t0, 2*time.Hour)
	off.refitModel("ns", "m", w, t0)
	assert.Equal(t, []whatif.RankMixtureSwitches{modelMixtureSwitches}, *asked, "off: the slo switches' recipe")
	assert.Equal(t, []string{whatif.TPOTRenewalLognormal}, *tpots)
	assert.Zero(t, w.ttft.sel)
	assert.Zero(t, w.tpot.sel)
}

// chainModels is a test's table whose P/D entry names a fallback, each
// model with its verdict cited.
var chainModels = []whatif.ClassModels{{Cell: whatif.MustClassCell("R=pd"), TTFT: string(whatif.QueueRankMixture),
	TTFTFallback: string(whatif.QueueRankMixtureNLLine), Evidence: "test", TTFTFallbackEvidence: "test"}}

// Where the chosen model abstains and its fallback prices, the chosen
// model's fit in use is held for ModelHoldFor, as without the switch: the
// fallback replaces it only once that fit is older, and replaces a fit of
// another model at once. The fallback's fit, once in use, names itself in
// the planner's words.
//
// Negative control: on the parent the fallback replaced the held fit at the
// first refit, as on the client day's 18 steps where v2nl-line without its
// modes read TTFT p90 low in place of the held v2 fit.
func TestClassTable_AFallbackNeverReplacesAHeldFitOfTheChosenModel(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	v2 := modelMixtureSwitches
	noModes := modelMixtureSwitches
	noModes.NLLine = true

	a, asked, _ := classTableOn(t)
	a.classModels = chainModels
	w := classWindow("p", t0, 13*time.Hour)
	chosen, _ := whatif.SelectModels(classOf("p", w.decodeRole, w.pods), "", "", chainModels)
	require.Equal(t, string(whatif.QueueRankMixture), chosen.Model)
	w.ttft.sel = chosen
	held := w.ttft.fit
	a.refitModel("ns", "m", w, t0)
	assert.Equal(t, []whatif.RankMixtureSwitches{v2, noModes}, *asked, "the chain is fitted")
	assert.True(t, w.ttft.held, "the chosen model's fit in use is held")
	assert.Equal(t, held, w.ttft.fit)
	assert.Equal(t, chosen, w.ttft.sel)
	assert.Equal(t, t0.Add(-time.Minute), w.ttft.fittedAt)
	assert.Equal(t, string(whatif.QueueRankMixtureNLLine), w.ttft.lastSel.Model, "the last refit's outcome is the fallback's")

	later := t0.Add(ModelHoldFor)
	a.refitModel("ns", "m", w, later)
	assert.False(t, w.ttft.held, "past the hold the fallback replaces it")
	assert.Equal(t, later, w.ttft.fittedAt)
	assert.Equal(t, string(whatif.QueueRankMixtureNLLine), w.ttft.sel.Model)
	assert.True(t, w.ttft.sel.NoModes)
	assert.True(t, strings.HasPrefix(w.ttft.sel.Reason, "v2nl-line without modes, after v2 abstained (stub: v2 abstains)"), w.ttft.sel.Reason)

	a, _, _ = classTableOn(t)
	a.classModels = chainModels
	w = classWindow("p", t0, 13*time.Hour)
	a.refitModel("ns", "m", w, t0)
	assert.False(t, w.ttft.held, "a fit of another model is replaced at once")
	assert.Equal(t, t0, w.ttft.fittedAt)
	assert.Equal(t, string(whatif.QueueRankMixtureNLLine), w.ttft.sel.Model)
}

// A class the table holds no model for fits none, and the fits in use are
// dropped at once, not held for ModelHoldFor: an aggregated fleet, and a
// P/D fleet on a short window under a table holding the long one alone (a
// test's table, which the analyzer reads in place of the planner's). A
// chosen model that abstains still holds the fit in use, as before.
func TestClassTable_AClassicClassHoldsNoFit(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	a, asked, tpots := classTableOn(t)
	w := classWindow("", t0, 2*time.Hour)
	a.refitModel("ns", "m", w, t0)
	assert.Empty(t, *asked)
	assert.Empty(t, *tpots)
	assert.True(t, w.ttft.fittedAt.IsZero() && w.tpot.fittedAt.IsZero(), "nothing held")
	assert.Equal(t, "classic: no TPOT model validated for this class", w.tpot.sel.Reason)

	a, asked, _ = classTableOn(t)
	a.classModels = []whatif.ClassModels{{Cell: whatif.MustClassCell("R=pd,L=long"), TTFT: string(whatif.QueueRankMixture),
		Evidence: "test"}}
	w = classWindow("p", t0, 2*time.Hour)
	a.refitModel("ns", "m", w, t0)
	assert.Empty(t, *asked, "the test's table holds no short class")
	assert.True(t, w.ttft.fittedAt.IsZero())
	assert.Equal(t, "classic: no TTFT model validated for this class", w.ttft.sel.Reason)

	w = classWindow("p", t0, 13*time.Hour)
	a.refitModel("ns", "m", w, t0)
	assert.Len(t, *asked, 1, "v2, no fallback in the test's entry")
	assert.Equal(t, "classic: v2 abstained (stub: v2 abstains)", w.ttft.lastSel.Reason)
	assert.True(t, w.ttft.held, "a chosen model that abstained holds the fit in use")
}

// The figures published name the model that priced, its source and the
// pick's reason, with the switch on; off, they name none.
func TestClassTable_TheFiguresNameTheModel(t *testing.T) {
	sel := whatif.ModelSelection{Model: string(whatif.QueueRankMixtureNLLine), NoModes: true, Provisional: true,
		Reason: "v2nl-line without modes for class cell R=pd,L=short (provisional: test)"}
	for _, on := range []bool{false, true} {
		a := New(nil, nil)
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchClassTable: on}))
		a.models[reportModel("ns", "m")] = &modelWindow{prefill: "p", decode: "d", observed: a.cycle,
			now: modelFigures{ttft: map[string]float64{constants.SLOStatisticMean: 0.5}}, ttft: ttftLearner{sel: sel}}
		out := a.modelPredictions(domain.AnalyzerInput{Namespace: "ns", ModelID: "m"}, nil)
		require.Len(t, out, 1)
		p := out[0]
		assert.Equal(t, learn.TTFTMixture, p.Learner)
		if !on {
			assert.Empty(t, p.Model+p.Source+p.Reason, "off: no model named")
			assert.False(t, p.Provisional)
			continue
		}
		assert.Equal(t, sel.Model, p.Model)
		assert.Equal(t, string(whatif.EstimateModel), p.Source)
		assert.True(t, p.Provisional)
		assert.Equal(t, sel.Reason, p.Reason)
	}
}

// The class reads R, N and L from the window's pods with the planner's
// reader: the axes every entry of the planner's table keys on, so the
// controller reads every class the table tells apart. An entry on another
// axis fails here first.
func TestClassTable_EveryEntryIsOnAnAxisTheControllerReads(t *testing.T) {
	require.NotEmpty(t, whatif.ModelByClass)
	for _, e := range whatif.ModelByClass {
		for _, term := range e.Cell {
			assert.True(t, slices.Contains(whatif.RoleClassAxes, term.Axis), "entry %s keys on %s, which the controller does not read",
				e.Cell, term.Axis)
		}
	}
	t0 := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	w := classWindow("p", t0, 12*time.Hour)
	c := classOf(w.prefill, w.decodeRole, w.pods)
	assert.Equal(t, "pd", c[whatif.ClassAxisRoles])
	assert.Equal(t, "multi", c[whatif.ClassAxisPods])
	assert.Equal(t, "long", c[whatif.ClassAxisFitWindow])
	w = classWindow("", t0, time.Hour)
	c = classOf(w.prefill, w.decodeRole, w.pods)
	assert.Equal(t, "agg", c[whatif.ClassAxisRoles])
	assert.Equal(t, "short", c[whatif.ClassAxisFitWindow])
}

// A window records the pods only with the switch on, at the spacing its
// cycles are kept at, and no older than ModelWindow.
func TestClassTable_PodsAreKeptAsTheCycles(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	in := domain.AnalyzerInput{VariantStates: []domain.VariantReplicaState{
		{VariantName: "p", Role: domain.RolePrefill, CurrentReplicas: 3, PendingReplicas: 1},
		{VariantName: "d", Role: domain.RoleDecode, CurrentReplicas: 2}}}
	w := &modelWindow{prefill: "p", decode: "d"}
	w.notePodsLocked(in, t0)
	w.notePodsLocked(in, t0.Add(5*time.Second))
	w.notePodsLocked(in, t0.Add(ModelCycleSpacing))
	require.Len(t, w.pods, 2, "a cycle closer than the spacing is not kept")
	assert.Equal(t, rolePods{at: t0, prefill: 2, decode: 2}, w.pods[0])
	assert.Equal(t, domain.RoleDecode, w.decodeRole)
	w.notePodsLocked(in, t0.Add(ModelWindow+time.Minute))
	assert.Len(t, w.pods, 1, "older than the window: dropped")
	assert.Equal(t, -1, variantServing(in, "x"))
}
