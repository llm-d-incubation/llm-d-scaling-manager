package slo

import (
	"maps"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// emptyGateFits has the refit fit a TTFT model whose held-out folds scored no
// step and a TPOT model whose self-check folds scored none, both otherwise
// passing, and records the switches the TTFT fit was asked with. The fits
// are a's own (Analyzer.fitMixtureWindow), so no other analyzer's refit
// reads them.
func emptyGateFits(a *Analyzer) *[]whatif.RankMixtureSwitches {
	var asked []whatif.RankMixtureSwitches
	a.fitMixtureWindow = func(_ []whatif.FitCycle, _ time.Duration, _ int, _ float64, sw whatif.RankMixtureSwitches) whatif.MixtureWindowFit {
		asked = append(asked, sw)
		return pricedMixture()
	}
	a.fitTPOTWindow = func([]whatif.FitCycle, time.Duration, int, int, string, int) whatif.TPOTWindowFit {
		return pricedTPOT()
	}
	return &asked
}

// v2FixesOff is a with SwitchV2EmptyGateAbstains and
// SwitchV2HeldOutFoldSpread off, as the constructor had them before the
// v0.14.1 switch audit: the tests of another switch's wiring, which compare
// the fit's switches against modelMixtureSwitches and install a refit whose
// folds scored no step, keep that baseline.
func v2FixesOff(t *testing.T, a *Analyzer) *Analyzer {
	t.Helper()
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{
		SwitchV2EmptyGateAbstains: false, SwitchV2HeldOutFoldSpread: false}))
	return a
}

// refitWithAFitInUse observes one cycle on a, installs a passing fit in use
// for both learners at t0, and refits a minute later. It returns the window.
func refitWithAFitInUse(t *testing.T, a *Analyzer, clk *clocktesting.FakePassiveClock, t0 time.Time) *modelWindow {
	t.Helper()
	in, router := modelInputsCycle()
	in.ArrivalRate = 2
	in.Config = ttftPolicy(500 * time.Millisecond)
	fillAllInputs(&in, router)
	a.beginCycle()
	a.ObserveModelInputs(in, router)

	a.mu.Lock()
	w := a.models[reportModel("ns", "m")]
	require.NotNil(t, w)
	in2 := pricedMixture()
	in2.Fitted.M.A0 = 0.05
	w.ttft = ttftLearner{fit: in2, fittedAt: t0, prefill: 1}
	w.tpot = tpotLearner{fit: pricedTPOT(), fittedAt: t0}
	a.mu.Unlock()

	clk.SetTime(t0.Add(time.Minute))
	_, ok := a.RefitModel("ns", "m")
	require.True(t, ok)
	return w
}

// A refit whose held-out folds scored no step: with
// SwitchV2EmptyGateAbstains, on from the constructor, it does not pass, and
// the fit in use is held as after any refit that does not pass; off, as
// before, it passes and replaces the fit in use.
func TestModelLearners_AnEmptyGateAbstainsWithTheSwitch(t *testing.T) {
	t0 := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)

	assert.True(t, New(nil, nil).v2EmptyGateAbstains, "on from the constructor")
	assert.Contains(t, ReplaySwitchNames(), SwitchV2EmptyGateAbstains)

	for _, on := range []bool{false, true} {
		clk := clocktesting.NewFakePassiveClock(t0)
		a := tableOff(t, New(nil, nil).WithClock(clk).WithModelRefits(ModelRefitEvery, false))
		emptyGateFits(a)
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchV2EmptyGateAbstains: on}))
		w := refitWithAFitInUse(t, a, clk, t0)
		a.mu.Lock()
		assert.Equal(t, on, w.ttft.held, "switch %v: the TTFT fit in use held", on)
		assert.Equal(t, on, w.tpot.held, "switch %v: the TPOT fit in use held", on)
		wantAt := t0.Add(time.Minute)
		if on {
			wantAt = t0
		}
		assert.Equal(t, wantAt, w.ttft.fittedAt, "switch %v", on)
		assert.Equal(t, wantAt, w.tpot.fittedAt, "switch %v", on)
		a.mu.Unlock()
	}

	// The gates alone: a score with steps is judged by its share whatever
	// the switch.
	assert.True(t, HeldOutPasses(whatif.HeldOutScore{}))
	a := New(nil, nil)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchV2EmptyGateAbstains: true}))
	assert.False(t, a.heldOutPassesFor(whatif.HeldOutScore{}))
	assert.True(t, a.heldOutPassesFor(whatif.HeldOutScore{Within: 5, Steps: 10}))
	assert.False(t, a.heldOutPassesFor(whatif.HeldOutScore{Within: 4, Steps: 10}))
	assert.True(t, tpotFoldsPass(whatif.TPOTDistReport{}, false))
	assert.False(t, tpotFoldsPass(whatif.TPOTDistReport{}, true))
}

// The TTFT learner asks its fit for the folds' own spread only with
// SwitchV2HeldOutFoldSpread, on from the constructor; its other switches
// are the ones it always fitted with.
func TestModelLearners_TheFoldSpreadSwitchReachesTheFit(t *testing.T) {
	assert.True(t, New(nil, nil).v2HeldOutFoldSpread, "on from the constructor")
	assert.Contains(t, ReplaySwitchNames(), SwitchV2HeldOutFoldSpread)
	t0 := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	for _, on := range []bool{false, true} {
		clk := clocktesting.NewFakePassiveClock(t0)
		a := tableOff(t, New(nil, nil).WithClock(clk).WithModelRefits(ModelRefitEvery, false))
		asked := emptyGateFits(a)
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchV2HeldOutFoldSpread: on}))
		refitWithAFitInUse(t, a, clk, t0)
		require.NotEmpty(t, *asked)
		want := modelMixtureSwitches
		want.HeldOutFoldSpread = on
		for _, sw := range *asked {
			assert.Equal(t, want, sw, "switch %v", on)
		}
	}
}

// The TTFT learner asks its fit for v2's tail switches only with their
// switches, each off from the constructor; carrying any to the controller
// is tracked under #169.
func TestModelLearners_TheTailSwitchesReachTheFit(t *testing.T) {
	a0 := New(nil, nil)
	assert.False(t, a0.v2MeasuredShape, "off from the constructor")
	assert.False(t, a0.v2FitP90Closure, "off from the constructor")
	assert.False(t, a0.v2KVWaitMean, "off from the constructor")
	assert.False(t, a0.v2PerRequestSlope, "off from the constructor")
	assert.False(t, a0.v2SlowestPod, "off from the constructor")
	assert.False(t, a0.v2Structural, "off from the constructor")
	assert.False(t, modelMixtureSwitches.MeasuredShape)
	assert.False(t, modelMixtureSwitches.FitP90Closure)
	assert.False(t, modelMixtureSwitches.KVWaitMean)
	assert.False(t, modelMixtureSwitches.PerRequestSlope)
	assert.False(t, modelMixtureSwitches.SlowestPod)
	assert.False(t, modelMixtureSwitches.Structural)
	for _, name := range []string{SwitchV2MeasuredShape, SwitchV2FitP90Closure, SwitchV2KVWaitMean, SwitchV2PerRequestSlope,
		SwitchV2SlowestPod, SwitchV2Structural} {
		assert.Contains(t, ReplaySwitchNames(), name)
	}
	t0 := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct{ shape, closure, kv, slope, slow, structural bool }{{false, false, false, false, false, false},
		{true, false, false, false, false, false}, {false, true, false, false, false, false},
		{false, false, true, false, false, false}, {false, false, false, true, false, false},
		{false, false, false, false, true, false}, {false, false, false, false, false, true},
		{true, true, true, true, true, true}} {
		clk := clocktesting.NewFakePassiveClock(t0)
		a := tableOff(t, New(nil, nil).WithClock(clk).WithModelRefits(ModelRefitEvery, false))
		asked := emptyGateFits(v2FixesOff(t, a))
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchV2MeasuredShape: c.shape, SwitchV2FitP90Closure: c.closure,
			SwitchV2KVWaitMean: c.kv, SwitchV2PerRequestSlope: c.slope, SwitchV2SlowestPod: c.slow, SwitchV2Structural: c.structural}))
		refitWithAFitInUse(t, a, clk, t0)
		require.NotEmpty(t, *asked)
		want := modelMixtureSwitches
		want.MeasuredShape, want.FitP90Closure, want.KVWaitMean = c.shape, c.closure, c.kv
		want.PerRequestSlope, want.SlowestPod, want.Structural = c.slope, c.slow, c.structural
		for _, sw := range *asked {
			assert.Equal(t, want, sw, "switches %+v", c)
			o := sw.Options(4)
			assert.Equal(t, c.shape, o.MeasuredShape, "switches %+v", c)
			assert.Equal(t, c.closure, o.FitP90Closure, "switches %+v", c)
			assert.Equal(t, c.kv, o.KVWaitMean, "switches %+v", c)
			assert.Equal(t, c.slope, o.PerRequestSlope, "switches %+v", c)
			assert.Equal(t, c.slow, o.SlowestPod, "switches %+v", c)
			assert.Equal(t, c.structural, o.Structural, "switches %+v", c)
		}
	}
}

// SwitchV2StructuralLevel is off from the constructor and reaches the fit
// only where it is set; with it on, a refit holds the costs of the fit in
// use's level, as the structural TTFT's switch holds its own.
func TestModelLearners_TheStructuralLevelSwitchReachesTheFit(t *testing.T) {
	assert.False(t, New(nil, nil).v2StructuralLevel, "off from the constructor")
	assert.False(t, modelMixtureSwitches.StructuralLevel)
	assert.Contains(t, ReplaySwitchNames(), SwitchV2StructuralLevel)
	t0 := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	for _, on := range []bool{false, true} {
		clk := clocktesting.NewFakePassiveClock(t0)
		a := tableOff(t, New(nil, nil).WithClock(clk).WithModelRefits(ModelRefitEvery, false))
		asked := emptyGateFits(v2FixesOff(t, a))
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchV2StructuralLevel: on}))
		refitWithAFitInUse(t, a, clk, t0)
		require.NotEmpty(t, *asked)
		want := modelMixtureSwitches
		want.StructuralLevel = on
		for _, sw := range *asked {
			assert.Equal(t, want, sw, "on %v", on)
			assert.Equal(t, on, sw.Options(4).StructuralLevel, "on %v", on)
		}

		costs := whatif.StructuralCosts{Cost: [3]float64{1e-4, 2e-6, 3e-6}, Known: [3]bool{true, true, true}}
		fit := whatif.MixtureWindowFit{Fitted: &whatif.RankMixtureFitted{M: whatif.RankMixture{
			StructuralLevel: &whatif.StructuralTTFT{Costs: costs}}}}
		if on {
			require.NotNil(t, a.structuralHeld(fit))
			assert.Equal(t, costs, *a.structuralHeld(fit), "on, the level's costs are held")
		} else {
			assert.Nil(t, a.structuralHeld(fit), "off, nothing is held")
		}
	}
}

// The controller does not fit under v2's identifiability rule for the
// spread (whatif.RankMixtureSwitches.IdentSpread, the planner's
// backtest --rank-mixture-ident-spread): no slo switch turns it on, so
// every fit the learner asks for keeps the minimum fit window, and a window
// under it abstains. Carrying the rule to the controller is tracked under
// #169. With SwitchClassTable on, the table chooses the model, so each TTFT
// model the planner's table can name is chosen in turn by a test's table
// for the window's class, and none fits under the rule either.
func TestModelLearners_TheIdentSpreadRuleIsOff(t *testing.T) {
	assert.False(t, modelMixtureSwitches.IdentSpread)
	t0 := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	every := map[string]bool{}
	for _, name := range ReplaySwitchNames() {
		every[name] = true
	}
	require.True(t, every[SwitchClassTable])
	tableModels := classTableTTFTModels()
	require.NotEmpty(t, tableModels)
	// Both fits, the window's cycles' and (SwitchV2WindowEvidence) its
	// steps', take a.mixtureSwitches(), or with SwitchClassTable
	// a.tableSwitches() for the model the table chose, so that holds the
	// rule off for every switch set. The steps fit is not a's own seam, so
	// the refit below records the cycles fit's switches, with every other
	// switch on.
	for _, sws := range []map[string]bool{nil, every} {
		a := New(nil, nil)
		require.NoError(t, a.SetSwitchesForReplay(sws))
		sw := a.mixtureSwitches()
		assert.False(t, sw.IdentSpread, "switches %v", sws)
		assert.Equal(t, whatif.MinSpreadFitWindow, sw.Options(4).MinSpreadSpan, "switches %v", sws)
		for _, m := range tableModels {
			for _, noModes := range []bool{false, true} {
				sw := a.tableSwitches(m, noModes)
				assert.False(t, sw.IdentSpread, "switches %v, model %q", sws, m)
				assert.Equal(t, whatif.MinSpreadFitWindow, sw.Options(4).MinSpreadSpan, "switches %v, model %q", sws, m)
			}
		}
	}
	asCycles := maps.Clone(every)
	asCycles[SwitchV2WindowEvidence] = false
	type run struct {
		sws   map[string]bool
		model string
	}
	runs := make([]run, 1, 1+len(tableModels))
	for _, m := range tableModels {
		runs = append(runs, run{sws: asCycles, model: m})
	}
	for _, r := range runs {
		clk := clocktesting.NewFakePassiveClock(t0)
		a := tableOff(t, New(nil, nil).WithClock(clk).WithModelRefits(ModelRefitEvery, false))
		asked := emptyGateFits(a)
		require.NoError(t, a.SetSwitchesForReplay(r.sws))
		if r.model != "" {
			// The gate's window reads R=agg (no serving prefill pods).
			a.classModels = []whatif.ClassModels{{Cell: whatif.MustClassCell("R=agg"), TTFT: r.model, Evidence: "test"}}
		}
		refitWithAFitInUse(t, a, clk, t0)
		require.NotEmpty(t, *asked, "model %q", r.model)
		for _, sw := range *asked {
			assert.False(t, sw.IdentSpread, "switches %v, model %q", r.sws, r.model)
			o := sw.Options(4)
			assert.False(t, o.IdentSpread, "switches %v, model %q", r.sws, r.model)
			assert.Equal(t, whatif.MinSpreadFitWindow, o.MinSpreadSpan, "a short window abstains: switches %v, model %q", r.sws, r.model)
		}
	}
}

// With no fit in use, a refit whose held-out folds scored no step: off, as
// before, it passes and is installed, and the model prices; with
// SwitchV2EmptyGateAbstains it does not pass, nothing is installed (no fit
// is held, since none was in use), and both objectives report abstained.
// The window spans more than MinSpreadFitWindow, so the reason is not
// window-short.
func TestModelLearners_AnEmptyGateWithNoFitInUse(t *testing.T) {
	t0 := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	for _, on := range []bool{false, true} {
		clk := clocktesting.NewFakePassiveClock(t0)
		a := tableOff(t, New(nil, nil).WithClock(clk).WithModelRefits(ModelRefitEvery, false))
		emptyGateFits(a)
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchV2EmptyGateAbstains: on}))
		in, router := modelInputsCycle()
		in.ArrivalRate = 2
		in.Config = ttftPolicy(time.Second)
		fillAllInputs(&in, router)
		a.beginCycle()
		a.ObserveModelInputs(in, router)

		a.mu.Lock()
		w := a.models[reportModel("ns", "m")]
		require.NotNil(t, w)
		require.NotEmpty(t, w.cycles)
		// No fit in use, and a window long enough to fit on.
		w.ttft, w.tpot = ttftLearner{}, tpotLearner{}
		early := w.cycles[0]
		early.At = t0.Add(-whatif.MinSpreadFitWindow - 30*time.Minute)
		w.cycles = append([]whatif.FitCycle{early}, w.cycles...)
		a.mu.Unlock()

		at := t0.Add(time.Minute)
		clk.SetTime(at)
		_, ok := a.RefitModel("ns", "m")
		require.True(t, ok)
		a.mu.Lock()
		assert.False(t, w.ttft.held, "switch %v: no TTFT fit in use to hold", on)
		assert.False(t, w.tpot.held, "switch %v: no TPOT fit in use to hold", on)
		wantAt := at
		if on {
			wantAt = time.Time{}
		}
		assert.Equal(t, wantAt, w.ttft.fittedAt, "switch %v: the TTFT fit installed", on)
		assert.Equal(t, wantAt, w.tpot.fittedAt, "switch %v: the TPOT fit installed", on)
		a.mu.Unlock()

		a.beginCycle()
		got := a.ObserveModelInputs(in, router)
		want := constants.SLOModelPriced
		if on {
			want = constants.SLOModelAbstained
		}
		assert.Equal(t, want, got[whatif.ObjectiveTTFT].Reason, "switch %v", on)
		assert.Equal(t, want, got[whatif.ObjectiveTPOT].Reason, "switch %v", on)
	}
}

// Both switches on: the learner passes SwitchV2HeldOutFoldSpread through to
// its fit, and a refit whose folds scored passes the empty gate and is
// installed. The stub stands in for the fit on a window just over
// MinSpreadSpan whose folds read no p90 of their own (whatif
// TestRankMixtureHeldOutFoldSpread_AShortFoldIsPricedAtTheDefault): asked
// for the folds' own spread it scores 48 of 48, and asked otherwise it
// scores nothing. So the refit is installed only where the switch reaches
// the fit; were it dropped, the empty gate would hold the fit in use. The
// whatif test holds the fold code itself; this one holds the learner's
// wiring of the two switches together.
func TestModelLearners_BothSwitchesInstallAFitWhoseFoldsScored(t *testing.T) {
	t0 := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	clk := clocktesting.NewFakePassiveClock(t0)
	a := tableOff(t, New(nil, nil).WithClock(clk).WithModelRefits(ModelRefitEvery, false))
	asked := emptyGateFits(a)
	a.fitMixtureWindow = func(_ []whatif.FitCycle, _ time.Duration, _ int, _ float64, sw whatif.RankMixtureSwitches) whatif.MixtureWindowFit {
		*asked = append(*asked, sw)
		f := pricedMixture()
		if sw.HeldOutFoldSpread {
			f.HeldOut = whatif.HeldOutScore{Within: 48, Steps: 48}
		}
		return f
	}
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{
		SwitchV2EmptyGateAbstains: true, SwitchV2HeldOutFoldSpread: true}))
	w := refitWithAFitInUse(t, a, clk, t0)
	require.NotEmpty(t, *asked)
	a.mu.Lock()
	defer a.mu.Unlock()
	assert.False(t, w.ttft.held, "the refit passes the gate")
	assert.Equal(t, t0.Add(time.Minute), w.ttft.fittedAt, "and is installed")
	assert.Equal(t, 48, w.ttft.fit.HeldOut.Steps)
}
