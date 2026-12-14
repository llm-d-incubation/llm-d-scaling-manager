package whatifapi

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// withoutEstimates is out as JSON with every figure's estimate taken off.
func withoutEstimates(t *testing.T, out *BacktestResponse) string {
	t.Helper()
	b, err := json.Marshal(out)
	require.NoError(t, err)
	var c BacktestResponse
	require.NoError(t, json.Unmarshal(b, &c))
	for i := range c.Steps {
		for j := range c.Steps[i].TTFT {
			c.Steps[i].TTFT[j].Predicted.Estimate = nil
		}
		for j := range c.Steps[i].TPOT {
			c.Steps[i].TPOT[j].Predicted.Estimate = nil
		}
	}
	b, err = json.Marshal(c)
	require.NoError(t, err)
	return string(b)
}

// Estimates are only with the switch (BacktestRequest.Estimates,
// slo.SwitchLatencyEstimates): off, no figure carries one; on, every TTFT
// and TPOT figure does, and nothing else of the answer moves, byte for
// byte. A TTFT the model refused (no V_P) is read off the fit's own
// measured steps, with the model's refusal and a band; a TPOT it priced
// keeps its own value as the estimate's.
func TestBacktestEstimates_OnlyWithTheSwitch(t *testing.T) {
	r := &stubResolver{refusePrefill: true}
	fitS, fitL := btEarlier(btSeries(240, 0, 1))
	fit := btEntry(t, r, "fit", fitS, fitL, btConfig("H100"))
	// The fit read at its last cycle: every cycle of it is fitted on.
	fit.doc.Source.Cycle, fit.doc.Source.TotalCycles = len(fitS), len(fitS)
	s, l := btSeries(240, 0, 1)
	test := btEntry(t, r, "test", s, l, btConfig("H100"))
	off := btRun(t, fit, test, BacktestRequest{})
	on := true
	with := btRun(t, fit, test, BacktestRequest{Estimates: &on})

	offJSON, err := json.Marshal(off)
	require.NoError(t, err)
	assert.NotContains(t, string(offJSON), `"estimate"`, "off, no figure carries an estimate")
	assert.Equal(t, string(offJSON), withoutEstimates(t, with), "on, only the estimates are added")

	trend, model := 0, 0
	for _, st := range with.Steps {
		for _, p := range st.TTFT {
			e := p.Predicted.Estimate
			require.NotNil(t, e, "step %s %s: no estimate", st.Start, p.Statistic)
			require.NotNil(t, p.Predicted.Refused, "the stub refuses every TTFT")
			assert.Nil(t, p.Predicted.Value, "a refused figure stays refused")
			assert.Equal(t, string(whatif.NoPrefillCapacity), e.ModelRefused)
			assert.Contains(t, e.Reason, "the model refused it (NoPrefillCapacity)")
			require.NotNil(t, e.Value, "step %s %s: %s", st.Start, p.Statistic, e.Reason)
			assert.Positive(t, *e.Value)
			assert.Contains(t, []string{string(whatif.EstimateTrend), string(whatif.EstimateBound)}, e.Source)
			require.NotNil(t, e.Band, "a trend over the fit's steps has its own band at least")
			assert.InDelta(t, whatif.EstimateCoverage, e.Band.Coverage, 1e-12)
			trend++
		}
		for _, p := range st.TPOT {
			e := p.Predicted.Estimate
			require.NotNil(t, e)
			if p.Predicted.Value != nil {
				assert.Equal(t, string(whatif.EstimateModel), e.Source)
				assert.Equal(t, *p.Predicted.Value, *e.Value, "the model's figure is its own estimate")
				model++
			}
		}
	}
	assert.Greater(t, trend, 20, "too few TTFT figures estimated")
	assert.Positive(t, model, "no TPOT the model priced")
}

// The trend's points are the fit's own judged steps, at load per pod: a
// P/D TTFT's over its prefill pods, a TPOT's over its decode pods, a step
// excluded by the backtest's rules (here, the warm-up) not read.
func TestTrendsOf_ReadsTheFitsJudgedSteps(t *testing.T) {
	r := &stubResolver{}
	s, l := btSeries(240, 0, 1)
	e := btEntry(t, r, "fit", s, l, btConfig("H100"))
	idx := make([]int, len(s))
	for i := range idx {
		idx[i] = i
	}
	ts := trendsOf(e, idx, DefaultBacktestStep, DefaultBacktestSettle, MeasuredRouter, true)
	tt, ok := ts.trends[trendKey{whatif.EstimateTTFT, 0}]
	require.True(t, ok, ts.why[trendKey{whatif.EstimateTTFT, 0}])
	// The synthetic mean TTFT is 0.12 s at every rate: a flat line.
	assert.InDelta(t, 0.12, tt.Intercept, 1e-9)
	assert.InDelta(t, 0, tt.Slope, 1e-9)
	// 2 prefill pods at 2 to 14 r/s: within 1 to 7 per pod.
	assert.GreaterOrEqual(t, tt.Lo, 1.0)
	assert.LessOrEqual(t, tt.Hi, 7.0)
	tp, ok := ts.trends[trendKey{whatif.EstimateTPOT, 0}]
	require.True(t, ok)
	assert.Equal(t, tt.Points, tp.Points, "both read the same steps")
	steps := int(240*btCycle/DefaultBacktestStep) + 1
	assert.Less(t, tt.Points, steps, "the warm-up step is not read")
	assert.Greater(t, tt.Points, 2)

	none := trendsOf(&inputsEntry{doc: e.doc, series: s}, idx, DefaultBacktestStep, DefaultBacktestSettle, MeasuredRouter, true)
	assert.Empty(t, none.trends, "no latency, no trend")
	assert.Contains(t, none.why[trendKey{whatif.EstimateTTFT, 0.9}], "no measured latency")
}

// Past the measured load the estimate is a bound, from below, with a band
// open above; with no trend it is refused with every reason.
func TestTrendSet_EstimateChain(t *testing.T) {
	tr, _, ok := whatif.FitTrend([]whatif.TrendPoint{{X: 1, Y: 1}, {X: 2, Y: 2}, {X: 3, Y: 3}, {X: 4, Y: 4.4}})
	require.True(t, ok)
	ts := &trendSet{trends: map[trendKey]whatif.Trend{{whatif.EstimateTTFT, 0.9}: tr},
		why: map[trendKey]string{{whatif.EstimateTTFT, 0.5}: "1 measured step(s) to fit a trend on, it needs 2"}, pd: true}
	refused := Figure{Refused: &Refusal{Reason: string(whatif.NoFixedLatency), Detail: "stub"}}

	in := ts.estimate(refused, whatif.EstimateTTFT, 0.9, 2.5, true, 2, 0)
	assert.Equal(t, string(whatif.EstimateTrend), in.Source)
	assert.Empty(t, in.Bound)
	require.NotNil(t, in.Value)

	past := ts.estimate(refused, whatif.EstimateTTFT, 0.9, 9, true, 2, 0)
	assert.Equal(t, string(whatif.EstimateBound), past.Source)
	assert.Equal(t, string(whatif.AtLeast), past.Bound)
	assert.Contains(t, past.Reason, "past the highest measured")
	require.NotNil(t, past.Band)
	assert.Nil(t, past.Band.Hi, "a bound from below is open above")

	below := ts.estimate(refused, whatif.EstimateTTFT, 0.9, 0.5, true, 2, 0)
	assert.Equal(t, string(whatif.AtMost), below.Bound)
	require.NotNil(t, below.Band)
	assert.Zero(t, below.Band.Lo)

	none := ts.estimate(refused, whatif.EstimateTTFT, 0.5, 2.5, true, 2, 0)
	assert.Equal(t, EstimateNone, none.Source)
	assert.Nil(t, none.Value)
	assert.Contains(t, none.Reason, "the model refused it (NoFixedLatency); no trend: 1 measured step(s)")

	noPod := ts.estimate(refused, whatif.EstimateTTFT, 0.9, 0, false, 0, 0)
	assert.Equal(t, EstimateNone, noPod.Source)
	assert.Contains(t, noPod.Reason, "no pod of the role")
}

// The plan's TTFT and TPOT at its rate carry an estimate only with the
// switch (Config.Estimates); the figures themselves do not move.
func TestPlanEstimates_OnlyWithTheSwitch(t *testing.T) {
	req := func(id string) PlanRequest {
		return PlanRequest{InputsID: id, Traffic: &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: f64(4)}}}}
	}
	run := func(on bool) PlanResponse {
		h := New(Config{Resolver: &btResolver{stubResolver: stubResolver{refusePrefill: true}}, WhatifSchema: "schema-v3", Estimates: on}).Handler()
		out, _ := plan(t, h, req(inputsOf(t, h)))
		return out
	}
	off, on := run(false), run(true)
	assert.Nil(t, off.TTFT.Line.AtRate.Figure.Estimate, "off, no estimate")
	e := on.TTFT.Line.AtRate.Figure.Estimate
	require.NotNil(t, e, "on, the TTFT at the rate carries one")
	assert.Nil(t, on.TTFT.Line.AtRate.Figure.Value, "the refused TTFT stays refused")
	require.NotNil(t, e.Value, e.Reason)
	assert.Contains(t, []string{string(whatif.EstimateTrend), string(whatif.EstimateBound)}, e.Source)
	assert.Equal(t, string(whatif.NoPrefillCapacity), e.ModelRefused)
	on.TTFT.Line.AtRate.Figure.Estimate = nil
	if on.TPOT != nil {
		require.NotNil(t, on.TPOT.AtRate.Figure.Estimate)
		assert.Nil(t, off.TPOT.AtRate.Figure.Estimate)
		on.TPOT.AtRate.Figure.Estimate = nil
	}
	// The refused prefill limit, and the fleet's, carry one too.
	require.NotNil(t, on.Limits.Prefill.Refused)
	require.NotNil(t, on.Limits.Prefill.Estimate, "the refused prefill limit")
	require.NotNil(t, on.Limits.Fleet.Estimate, "the refused fleet limit")
	assert.Nil(t, off.Limits.Prefill.Estimate)
	assert.Nil(t, off.Limits.Fleet.Estimate)
	require.NotNil(t, on.Limits.Chosen.Headroom.Estimate, "the refused headroom")
	assert.Nil(t, off.Limits.Chosen.Headroom.Estimate)
	on.Limits.Prefill.Estimate, on.Limits.Fleet.Estimate, on.Limits.Chosen.Headroom.Estimate = nil, nil, nil
	if d := on.Limits.Decode; d != nil {
		assert.Nil(t, d.Estimate, "the priced decode limit carries none")
	}
	a, err := json.Marshal(off)
	require.NoError(t, err)
	b, err := json.Marshal(on)
	require.NoError(t, err)
	assert.JSONEq(t, string(a), string(b), "only the estimates differ")
}

// A TTFT the planner's own model priced at whatif.NearKneeShare of its knee
// or more is no model estimate: with no band calibrated for it, it is a
// bound from below at its no-queue floor, saying why; below the share, or
// priced by the rank mixture, it is the model's.
func TestTrendSet_ANearKneeFigureIsBoundedAtItsFloor(t *testing.T) {
	ts := &trendSet{trends: map[trendKey]whatif.Trend{}, why: map[trendKey]string{}, pd: true}
	f := Figure{Value: ptr(3.0), Unit: unitSeconds, Floor: ptr(0.5)}
	e := ts.estimate(f, whatif.EstimateTTFT, 0.9, 1, true, 2, whatif.NearKneeShare)
	assert.Equal(t, string(whatif.EstimateNearKnee), e.Source)
	assert.Equal(t, string(whatif.AtLeast), e.Bound)
	assert.Equal(t, 0.5, *e.Value, "at least the no-queue floor")
	assert.Contains(t, e.Reason, "near an uncertain knee")

	below := ts.estimate(f, whatif.EstimateTTFT, 0.9, 1, true, 2, 0.84)
	assert.Equal(t, string(whatif.EstimateModel), below.Source)
	assert.Equal(t, 3.0, *below.Value)

	v2 := f
	v2.Flags = []string{string(whatif.RankMixtureTTFT)}
	assert.Equal(t, string(whatif.EstimateModel), ts.estimate(v2, whatif.EstimateTTFT, 0.9, 1, true, 2, 0.95).Source,
		"the rank mixture's figure is not the planner's queue term")
	assert.Equal(t, string(whatif.EstimateModel), ts.estimate(f, whatif.EstimateTPOT, 0.9, 1, true, 2, 0.95).Source,
		"a TPOT is not a TTFT near the prefill knee")

	noFloor := ts.estimate(Figure{Value: ptr(3.0)}, whatif.EstimateTTFT, 0.9, 1, true, 2, 0.9)
	assert.Equal(t, string(whatif.EstimateNearKnee), noFloor.Source)
	assert.Equal(t, 3.0, *noFloor.Value)
	assert.Nil(t, noFloor.Band)
}

// A point's band reaches both sides and carries Spread, the "±"; a bound's
// reaches one side only and carries none, so no consumer prints a "±" for
// it. Factor is e^q either way, and Wide marks a factor past
// whatif.EstimateWideFactor.
func TestBandOf_SpreadIsAPointsOnly(t *testing.T) {
	q := math.Log(1.5)
	point := bandOf(2, q, "", EstimateCalibratedClass, 6)
	require.NotNil(t, point.Spread)
	assert.InDelta(t, 0.5, *point.Spread, 1e-12)
	assert.InDelta(t, 1.5, point.Factor, 1e-12)
	assert.InDelta(t, 2/1.5, point.Lo, 1e-12)
	require.NotNil(t, point.Hi)
	assert.InDelta(t, 3, *point.Hi, 1e-12)
	assert.False(t, point.Wide)

	least := bandOf(2, q, whatif.AtLeast, EstimateCalibratedClass, 6)
	assert.Nil(t, least.Spread, "a bound from below reaches below only: no ±")
	assert.Nil(t, least.Hi)
	assert.InDelta(t, 2/1.5, least.Lo, 1e-12)

	most := bandOf(2, math.Log(16.9), whatif.AtMost, EstimateCalibratedClass, 6)
	assert.Nil(t, most.Spread, "a bound from above reaches above only: no ±")
	assert.Zero(t, most.Lo)
	assert.InDelta(t, 16.9, most.Factor, 1e-9)
	assert.True(t, most.Wide, "a factor of 16.9 is too wide to plan on")
	assert.False(t, bandOf(2, math.Log(whatif.EstimateWideFactor), "", EstimateCalibratedClass, 6).Wide, "at the factor itself: not wide")
}

// With the shipped bands, every band a model figure reads was tested held
// out: with no MoE class known it reads the pooled row, labelled pooled; with
// one, its class's row at its statistic, labelled class. Neither reason says
// it is untested.
func TestTrendSet_AModelBandWasTestedHeldOut(t *testing.T) {
	ts := &trendSet{trends: map[trendKey]whatif.Trend{}, why: map[trendKey]string{}, pd: true}
	f := Figure{Value: ptr(0.4), Unit: unitSeconds}
	for _, family := range []string{whatif.EstimateTTFT, whatif.EstimateTPOT} {
		e := ts.estimate(f, family, 0, 1, true, 2, 0)
		assert.Equal(t, string(whatif.EstimateModel), e.Source)
		require.NotNil(t, e.Band, family)
		assert.Equal(t, EstimateCalibratedPooled, e.Band.Calibration, family)
		assert.NotContains(t, e.Reason, "not yet tested", family)
	}
	ts.moe = "unknown"
	e := ts.estimate(f, whatif.EstimateTTFT, 0, 1, true, 2, 0)
	require.NotNil(t, e.Band)
	assert.Equal(t, EstimateCalibratedClass, e.Band.Calibration, "its class's row at its statistic")
	assert.False(t, e.Band.Wide, "six clusters, a factor under 3")
}

// The shipped bands name both serving roles among their recordings, so an
// aggregated fleet's band says nothing of a missing role, as a P/D fleet's
// does not.
func TestTrendSet_AnAggregatedBandNamesNoMissingRole(t *testing.T) {
	tr, _, ok := whatif.FitTrend([]whatif.TrendPoint{{X: 1, Y: 0.01}, {X: 2, Y: 0.02}, {X: 3, Y: 0.03}, {X: 4, Y: 0.044}})
	require.True(t, ok)
	agg := &trendSet{trends: map[trendKey]whatif.Trend{{whatif.EstimateTPOT, 0.9}: tr}, why: map[trendKey]string{}}
	refused := Figure{Refused: &Refusal{Reason: string(whatif.NoFixedLatency), Detail: "stub"}}
	e := agg.estimate(refused, whatif.EstimateTPOT, 0.9, 2.5, true, 0, 0)
	assert.Equal(t, string(whatif.EstimateTrend), e.Source)
	require.NotNil(t, e.Band)
	assert.Equal(t, EstimateCalibratedPooled, e.Band.Calibration, "no MoE class known: the pooled row")
	assert.NotContains(t, e.Reason, "recordings only")

	pd := &trendSet{trends: agg.trends, why: map[trendKey]string{}, pd: true}
	assert.NotContains(t, pd.estimate(refused, whatif.EstimateTPOT, 0.9, 2.5, true, 2, 0).Reason, "recordings only")
}

// A TPOT's class names no V: V_P is prefill's, and a V cell for a TPOT is
// its role's cell again.
func TestTrendSet_ClassOfReadsVForATTFTOnly(t *testing.T) {
	ts := &trendSet{pd: true}
	f := Figure{Value: ptr(0.02)}
	assert.Equal(t, "learned", ts.classOf(f, whatif.EstimateTTFT, 2)[whatif.AxisVP])
	_, ok := ts.classOf(f, whatif.EstimateTPOT, 2)[whatif.AxisVP]
	assert.False(t, ok)
	assert.Equal(t, "multi", ts.classOf(f, whatif.EstimateTPOT, 2)[whatif.AxisPrefillPods])
}

// A backtest whose test runs past the fit's load reaches the bound end to
// end: a TTFT the model refused at a load per pod above every fitted one is
// a bound from below, its band open above and with no "±".
func TestBacktestEstimates_PastTheFitsLoadIsABoundFromBelow(t *testing.T) {
	r := &stubResolver{refusePrefill: true}
	fitS, fitL := btEarlier(btSeries(240, 0, 1))
	fit := btEntry(t, r, "fit", fitS, fitL, btConfig("H100"))
	fit.doc.Source.Cycle, fit.doc.Source.TotalCycles = len(fitS), len(fitS)
	s, l := btSeries(240, 0, 1)
	for i := range s {
		s[i].Rate *= 3
	}
	test := btEntry(t, r, "test", s, l, btConfig("H100"))
	on := true
	out := btRun(t, fit, test, BacktestRequest{Estimates: &on})
	bounds := 0
	for _, st := range out.Steps {
		for _, p := range st.TTFT {
			e := p.Predicted.Estimate
			if e == nil || e.Bound != string(whatif.AtLeast) {
				continue
			}
			bounds++
			assert.Equal(t, string(whatif.EstimateBound), e.Source)
			require.NotNil(t, e.Band, "step %s: %s", st.Start, e.Reason)
			assert.Nil(t, e.Band.Hi, "a bound from below is open above")
			assert.Nil(t, e.Band.Spread, "a bound's band is one-sided: no ±")
			assert.Contains(t, e.Reason, "past the highest measured")
		}
	}
	assert.Positive(t, bounds, "a test past the fit's load gives bounds from below")
}

// A plan reads its entry's measured trends once: every later plan on the
// same inputs, at another rate too, reads the same trends. A copy of the
// entry reads its own.
func TestPlanEstimates_ReadTheTrendsOncePerEntry(t *testing.T) {
	s := New(Config{Resolver: &btResolver{stubResolver: stubResolver{refusePrefill: true}}, WhatifSchema: "schema-v3", Estimates: true})
	h := s.Handler()
	id := inputsOf(t, h)
	at := func(rate float64) PlanRequest {
		return PlanRequest{InputsID: id, Traffic: &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: f64(rate)}}}}
	}
	plan(t, h, at(4))
	e, ok := s.inputs.get(id)
	require.True(t, ok)
	require.NotNil(t, e.trends, "a kept entry has a cache of its trends")
	first := e.trends.ts
	require.NotNil(t, first, "the plan read the trends through its entry")
	plan(t, h, at(5))
	assert.Same(t, first, e.trends.ts, "a second plan reads the same trends")
	assert.Same(t, first, e.measuredTrends())
	cp := *e
	assert.NotSame(t, first, cp.measuredTrends(), "a copy of the entry reads its own trends")
}

// A limit the model refused reads the source's own latency trend at the
// SLO's target, over the pods of the role its load is per pod of: a point
// inside the measured load, with the latency band carried to the rate; a
// bound past it; every reason where no trend reads. A priced limit
// carries none.
func TestTrendSet_ALimitTheModelRefusedReadsTheTrendAtTheTarget(t *testing.T) {
	// TPOT 5 ms + 1 ms per r/s per decode pod, measured from 1 to 4.
	tr, _, ok := whatif.FitTrend([]whatif.TrendPoint{{X: 1, Y: 0.006}, {X: 2, Y: 0.007}, {X: 3, Y: 0.008}, {X: 4, Y: 0.009}})
	require.True(t, ok)
	ts := &trendSet{trends: map[trendKey]whatif.Trend{{whatif.EstimateTPOT, 0}: tr}, why: map[trendKey]string{}, pd: true}
	refused := Figure{Refused: &Refusal{Reason: string(whatif.PinnedDefaultB), Detail: "stub"}}

	in := ts.limitEstimate(refused, whatif.EstimateTPOT, 0, 0.0075, 2, 4)
	require.NotNil(t, in)
	require.NotNil(t, in.Value, in.Reason)
	assert.InDelta(t, 2.5*4, *in.Value, 1e-9, "2.5 r/s per decode pod reads 7.5 ms, over 4 decode pods")
	assert.Equal(t, unitRate, in.Unit)
	assert.Equal(t, string(whatif.EstimateTrend), in.Source)
	assert.Empty(t, in.Bound)
	assert.Equal(t, string(whatif.PinnedDefaultB), in.ModelRefused)
	assert.Contains(t, in.Reason, "the model refused it (PinnedDefaultB)")
	assert.Contains(t, in.Reason, "reads the target 8 ms")
	require.NotNil(t, in.Band, in.Reason)
	assert.Less(t, in.Band.Lo, *in.Value)
	require.NotNil(t, in.Band.Hi)
	assert.Greater(t, *in.Band.Hi, *in.Value)
	assert.Contains(t, in.Reason, "carried through the trend to the rate")

	past := ts.limitEstimate(refused, whatif.EstimateTPOT, 0, 0.05, 2, 4)
	require.NotNil(t, past.Value)
	assert.InDelta(t, 4*4, *past.Value, 1e-9, "met at the highest load measured: at least that rate")
	assert.Equal(t, string(whatif.AtLeast), past.Bound)
	require.NotNil(t, past.Band)
	assert.Nil(t, past.Band.Hi, "a bound from below is open above")

	none := ts.limitEstimate(refused, whatif.EstimateTPOT, 0.9, 0.05, 2, 4)
	assert.Equal(t, EstimateNone, none.Source)
	assert.Nil(t, none.Value)
	assert.Contains(t, none.Reason, "no trend")

	assert.Nil(t, ts.limitEstimate(Figure{Value: ptr(3.0), Unit: unitRate}, whatif.EstimateTPOT, 0, 0.0075, 2, 4), "a priced limit")
}

// The fleet's limit the model refused is the lower of the roles': a
// priced role's own value, its band its span over V_P and f, reaching down
// to the other role's band where that reads lower; the refused role's
// estimate where it is lower; and with no role read, none.
func TestFleetLimitEstimate_IsTheLowerRole(t *testing.T) {
	refused := Figure{Refused: &Refusal{Reason: string(whatif.PinnedDefaultB), Detail: "stub"}}
	prefill := Figure{Value: ptr(18.8), Unit: unitRate, Sensitivity: &Span{Lo: ptr(13.0), Hi: ptr(22.0)}}
	high := &Estimate{Value: ptr(40.0), Unit: unitRate, Source: string(whatif.EstimateBound), Bound: string(whatif.AtLeast),
		Band: &EstimateBand{Lo: 30, Factor: 4.0 / 3, Coverage: whatif.EstimateCoverage, Calibration: EstimateCalibratedClass}}

	e := fleetLimitEstimate(refused, []roleLimit{{role: rolePrefill, f: prefill}, {role: roleDecode, f: refused, est: high}})
	require.NotNil(t, e)
	require.NotNil(t, e.Value)
	assert.Equal(t, 18.8, *e.Value, "the prefill limit binds")
	assert.Equal(t, string(whatif.EstimateModel), e.Source)
	assert.Empty(t, e.Bound)
	require.NotNil(t, e.Band)
	assert.Equal(t, EstimateCalibratedSpan, e.Band.Calibration)
	assert.InDelta(t, 18.8/13, e.Band.Factor, 1e-9, "the span's wider side")
	assert.Contains(t, e.Reason, "the model refused it (PinnedDefaultB)")
	assert.Contains(t, e.Reason, "the prefill limit binds")
	assert.Contains(t, e.Reason, "no operating-point cap")

	low := &Estimate{Value: ptr(10.0), Unit: unitRate, Source: string(whatif.EstimateTrend),
		Band: &EstimateBand{Lo: 8, Hi: ptr(12.5), Factor: 1.25, Spread: ptr(0.25), Coverage: whatif.EstimateCoverage, Calibration: EstimateCalibratedClass}}
	d := fleetLimitEstimate(refused, []roleLimit{{role: rolePrefill, f: prefill}, {role: roleDecode, f: refused, est: low}})
	require.NotNil(t, d.Value)
	assert.Equal(t, 10.0, *d.Value, "the decode estimate binds")
	assert.Equal(t, string(whatif.EstimateTrend), d.Source)
	assert.Equal(t, 8.0, d.Band.Lo)

	reach := &Estimate{Value: ptr(25.0), Unit: unitRate, Source: string(whatif.EstimateTrend),
		Band: &EstimateBand{Lo: 12.5, Hi: ptr(50.0), Factor: 2, Spread: ptr(1.0), Coverage: whatif.EstimateCoverage, Calibration: EstimateCalibratedPooled}}
	w := fleetLimitEstimate(refused, []roleLimit{{role: rolePrefill, f: prefill}, {role: roleDecode, f: refused, est: reach}})
	require.NotNil(t, w.Band)
	assert.Equal(t, 18.8, *w.Value)
	assert.Equal(t, 12.5, w.Band.Lo, "the decode band reaches under the prefill span")
	assert.InDelta(t, 18.8/12.5, w.Band.Factor, 1e-9)
	assert.Contains(t, w.Reason, "reaches down to the decode limit's")

	assert.Nil(t, fleetLimitEstimate(Figure{Value: ptr(5.0)}, []roleLimit{{role: rolePrefill, f: prefill}}), "a priced fleet")
	assert.Nil(t, fleetLimitEstimate(refused, []roleLimit{{role: rolePrefill, f: refused}, {role: roleDecode, f: refused}}), "no role read")
	one := fleetLimitEstimate(refused, []roleLimit{{role: rolePrefill, f: refused}, {role: roleDecode, f: refused, est: low}})
	require.NotNil(t, one)
	assert.Contains(t, one.Reason, "no figure for the prefill limit")

	// The other role known only as at most 25: the fleet is at most the
	// prefill's 18.8, never a point, and its band has no low end.
	atMost := &Estimate{Value: ptr(25.0), Unit: unitRate, Source: string(whatif.EstimateBound), Bound: string(whatif.AtMost),
		Band: &EstimateBand{Lo: 0, Hi: ptr(30.0), Factor: 1.2, Coverage: whatif.EstimateCoverage, Calibration: EstimateCalibratedClass}}
	m := fleetLimitEstimate(refused, []roleLimit{{role: rolePrefill, f: prefill}, {role: roleDecode, f: refused, est: atMost}})
	require.NotNil(t, m.Value)
	assert.Equal(t, 18.8, *m.Value)
	assert.Equal(t, string(whatif.AtMost), m.Bound, "at most: decode may be lower")
	require.NotNil(t, m.Band)
	assert.Zero(t, m.Band.Lo)
	assert.Nil(t, m.Band.Spread)
	require.NotNil(t, m.Band.Hi)
	assert.Contains(t, m.Reason, "known only as at most")

	// A prefill limit priced from a lower bound of V_P is at least its value
	// and never said to bind.
	lb := prefill
	lb.Flags = []string{string(whatif.VPLowerBound)}
	l := fleetLimitEstimate(refused, []roleLimit{{role: rolePrefill, f: lb}, {role: roleDecode, f: refused, est: high}})
	require.NotNil(t, l.Value)
	assert.Equal(t, 18.8, *l.Value)
	assert.Equal(t, string(whatif.AtLeast), l.Bound)
	assert.NotContains(t, l.Reason, "the prefill limit binds")
	assert.Contains(t, l.Reason, "not said to bind")
	require.NotNil(t, l.Band)
	assert.Nil(t, l.Band.Hi, "a bound from below is open above")

	// The lower-bound prefill under a decode point it may pass: neither a
	// point nor a bound, its band reaching down to 0 and up past
	// the value, never a bare point.
	pt := &Estimate{Value: ptr(25.0), Unit: unitRate, Source: string(whatif.EstimateTrend),
		Band: &EstimateBand{Lo: 20, Hi: ptr(31.25), Factor: 1.25, Spread: ptr(0.25), Coverage: whatif.EstimateCoverage, Calibration: EstimateCalibratedClass}}
	am := &Estimate{Value: ptr(30.0), Unit: unitRate, Source: string(whatif.EstimateBound), Bound: string(whatif.AtMost)}
	x := fleetLimitEstimate(refused, []roleLimit{{role: rolePrefill, f: lb}, {role: roleDecode, f: refused, est: am}, {role: "extra", f: refused, est: pt}})
	require.NotNil(t, x.Value)
	assert.Equal(t, 18.8, *x.Value)
	assert.Empty(t, x.Bound)
	assert.Contains(t, x.Reason, "neither a point nor a bound")
	require.NotNil(t, x.Band)
	assert.Zero(t, x.Band.Lo, "the at-most role may read 0")
	require.NotNil(t, x.Band.Hi, "a point's band has both ends")
	assert.Equal(t, 25.0, *x.Band.Hi, "and never past the lowest upper end")
	assert.True(t, x.Band.Wide)
	require.NotNil(t, x.Band.Spread, "a point's band carries a spread")

	// The prefill limit priced from a lower bound with no span, under a
	// decode point that reads lower in its band: an at-least fleet whose
	// band reaches down to decode's, still one-sided.
	bare := Figure{Value: ptr(3.0), Unit: unitRate, Flags: []string{string(whatif.VPLowerBound)}}
	dp := &Estimate{Value: ptr(4.0), Unit: unitRate, Source: string(whatif.EstimateTrend),
		Band: &EstimateBand{Lo: 2, Hi: ptr(6.0), Factor: 1.5, Spread: ptr(0.5), Coverage: whatif.EstimateCoverage, Calibration: EstimateCalibratedClass}}
	g := fleetLimitEstimate(refused, []roleLimit{{role: rolePrefill, f: bare}, {role: roleDecode, f: refused, est: dp}})
	require.NotNil(t, g.Value)
	assert.Equal(t, 3.0, *g.Value)
	assert.Equal(t, string(whatif.AtLeast), g.Bound)
	require.NotNil(t, g.Band)
	assert.Equal(t, 2.0, g.Band.Lo)
	assert.Nil(t, g.Band.Hi, "a bound from below has no high end")
	assert.Nil(t, g.Band.Spread, "nor a spread")

	// A role whose value is not a finite rate is read as none.
	nan := &Estimate{Value: ptr(math.NaN()), Unit: unitRate, Source: string(whatif.EstimateTrend)}
	n := fleetLimitEstimate(refused, []roleLimit{{role: rolePrefill, f: refused, est: nan}, {role: roleDecode, f: refused, est: low}})
	require.NotNil(t, n.Value)
	assert.Equal(t, 10.0, *n.Value)
	assert.Contains(t, n.Reason, "no figure for the prefill limit")
	assert.Nil(t, fleetLimitEstimate(refused, []roleLimit{{role: rolePrefill, f: refused, est: nan}}))
}

// A point band moved down to 0 keeps its high end, as a point's band must.
func TestWidenedDown_ToZeroKeepsAPointTwoSided(t *testing.T) {
	other := &EstimateBand{Lo: 0, Factor: 2, Coverage: whatif.EstimateCoverage, Calibration: EstimateCalibratedClass}
	b := widenedDown(nil, 10, 0, other, "")
	require.NotNil(t, b.Hi)
	require.NotNil(t, b.Spread)
	assert.True(t, b.Wide)
	assert.Zero(t, b.Lo)
	atLeast := &EstimateBand{Lo: 8, Factor: 1.25, Coverage: whatif.EstimateCoverage, Calibration: EstimateCalibratedClass}
	c := widenedDown(atLeast, 10, 5, other, whatif.AtLeast)
	assert.Nil(t, c.Hi, "a bound from below stays open above")
	assert.Equal(t, 5.0, c.Lo)
	assert.InDelta(t, 2, c.Factor, 1e-12)
	assert.Nil(t, c.Spread)
	// A bound from below with no band of its own, widened off a point's
	// band, stays a bound: no high end, no spread.
	pt := &EstimateBand{Lo: 2, Hi: ptr(6.0), Factor: 1.5, Spread: ptr(0.5), Coverage: whatif.EstimateCoverage, Calibration: EstimateCalibratedClass}
	d := widenedDown(nil, 3, 2, pt, whatif.AtLeast)
	assert.Nil(t, d.Hi)
	assert.Nil(t, d.Spread)
	assert.Equal(t, 2.0, d.Lo)
	// A point widened from a bound's band gains its spread.
	e := widenedDown(atLeast, 10, 5, other, "")
	require.NotNil(t, e.Spread)
	require.NotNil(t, e.Hi)
}

// The headroom the model refused is the fleet's estimate less the rate, on
// its side, its band's ends moved by the rate and no spread.
func TestHeadroomEstimate_IsTheFleetLessTheRate(t *testing.T) {
	assert.Nil(t, headroomEstimate(nil, 4))
	assert.Nil(t, headroomEstimate(&Estimate{Source: EstimateNone}, 4))
	fl := &Estimate{Value: ptr(10.0), Unit: unitRate, Source: string(whatif.EstimateTrend), ModelRefused: "PinnedDefaultB", Reason: "r",
		Band: &EstimateBand{Lo: 8, Hi: ptr(12.5), Factor: 1.25, Spread: ptr(0.25), Coverage: whatif.EstimateCoverage, Calibration: EstimateCalibratedClass}}
	h := headroomEstimate(fl, 4)
	require.NotNil(t, h.Value)
	assert.Equal(t, 6.0, *h.Value)
	assert.Equal(t, unitRate, h.Unit)
	assert.Equal(t, "PinnedDefaultB", h.ModelRefused)
	require.NotNil(t, h.Band)
	assert.Equal(t, 4.0, h.Band.Lo)
	require.NotNil(t, h.Band.Hi)
	assert.Equal(t, 8.5, *h.Band.Hi)
	assert.Nil(t, h.Band.Spread, "no share of a headroom is a band")
	assert.Contains(t, h.Reason, "less the chosen rate")
	am := &Estimate{Value: ptr(10.0), Unit: unitRate, Source: string(whatif.EstimateBound), Bound: string(whatif.AtMost),
		Band: &EstimateBand{Lo: 0, Hi: ptr(12.0), Factor: 1.2, Coverage: whatif.EstimateCoverage, Calibration: EstimateCalibratedClass}}
	ha := headroomEstimate(am, 4)
	assert.Equal(t, string(whatif.AtMost), ha.Bound)
	assert.Equal(t, -4.0, ha.Band.Lo, "a limit of at least 0: a headroom of at least -rate")

	neg := headroomEstimate(fl, 15)
	assert.Equal(t, -5.0, *neg.Value, "a rate past the limit: a negative headroom")
	require.NotNil(t, neg.Band.Hi)
	assert.Equal(t, -2.5, *neg.Band.Hi)
	al := &Estimate{Value: ptr(10.0), Unit: unitRate, Source: string(whatif.EstimateBound), Bound: string(whatif.AtLeast),
		Band: &EstimateBand{Lo: 8, Factor: 1.25, Coverage: whatif.EstimateCoverage, Calibration: EstimateCalibratedClass}}
	hl := headroomEstimate(al, 4)
	assert.Equal(t, string(whatif.AtLeast), hl.Bound)
	assert.Nil(t, hl.Band.Hi, "an at-least fleet: no high end")
	assert.Equal(t, 4.0, hl.Band.Lo)
	nb := headroomEstimate(&Estimate{Value: ptr(10.0), Unit: unitRate, Source: string(whatif.EstimateModel)}, 4)
	assert.Nil(t, nb.Band, "a band-less fleet: a band-less headroom")
}

// End to end: on a decode line pinned on the default intercept
// (PinnedDefaultB) the decode limit and the fleet's are refused, and with
// estimates on each still carries a figure, read off the source's own TPOT
// trend at the target, a band and the reason; the refusals stay.
func TestPlanEstimates_ARefusedLimitStillHasAFigure(t *testing.T) {
	h := New(Config{Resolver: &btResolver{stubResolver: stubResolver{pinnedLine: true}}, WhatifSchema: "schema-v3", Estimates: true}).Handler()
	out, _ := plan(t, h, PlanRequest{InputsID: inputsOf(t, h), Traffic: &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: f64(4)}}},
		SLO: &SLORequest{TPOT: &Objective{Statistic: "mean", Target: f64(0.02)}}})
	lim := out.Limits
	require.NotNil(t, lim.Decode)
	require.NotNil(t, lim.Decode.Refused)
	assert.Equal(t, string(whatif.PinnedDefaultB), lim.Decode.Refused.Reason, "the decode limit stays refused")
	require.NotNil(t, lim.Fleet.Refused)
	assert.Nil(t, lim.Fleet.Value)
	d := lim.Decode.Estimate
	require.NotNil(t, d, "the refused decode limit carries an estimate")
	require.NotNil(t, d.Value, d.Reason)
	assert.Equal(t, string(whatif.PinnedDefaultB), d.ModelRefused)
	require.NotNil(t, d.Band, d.Reason)
	f := lim.Fleet.Estimate
	require.NotNil(t, f, "so does the fleet's")
	require.NotNil(t, f.Value, f.Reason)
	require.NotNil(t, lim.Prefill.Value)
	// The stub's prefill limit is priced with no span, so the fleet's band is
	// the decode bound's low side where that reaches below the prefill
	// limit (the band reaches down to it), and none where it does not.
	assert.Contains(t, f.Reason, "no band calibrated on limits")
	if d.Band.Lo < *lim.Prefill.Value {
		require.NotNil(t, f.Band, f.Reason)
		assert.InDelta(t, d.Band.Lo, f.Band.Lo, 1e-12)
		assert.Contains(t, f.Reason, "the band reaches down to the decode limit's")
	} else {
		assert.Nil(t, f.Band, f.Reason)
	}
	assert.Equal(t, min(*lim.Prefill.Value, *d.Value), *f.Value, "the lower of the roles'")
	assert.Nil(t, lim.Prefill.Estimate, "the priced prefill limit carries none")
	require.NotNil(t, lim.Chosen.Headroom.Refused, "the headroom stays refused")
	hr := lim.Chosen.Headroom.Estimate
	require.NotNil(t, hr, "and carries the fleet's estimate less the rate")
	require.NotNil(t, hr.Value)
	assert.InDelta(t, *f.Value-lim.Chosen.Rate, *hr.Value, 1e-9)
	assert.Equal(t, f.Bound, hr.Bound)
	require.Equal(t, string(whatif.AtLeast), d.Bound, "the stub's TPOT trend meets the target at its highest load")
	assert.InDelta(t, 6.74, *d.Value, 0.005, d.Reason)
	assert.Nil(t, d.Band.Hi, "a bound from below is open above")
	assert.LessOrEqual(t, d.Band.Lo, *d.Value, "lo is the one side")
	assert.Empty(t, f.Bound, "the priced prefill limit binds as a point")
	assert.Equal(t, f.Band == nil, hr.Band == nil, "the headroom is banded where the fleet's estimate is")
	t.Logf("decode %s %.3g r/s (%s); fleet %.3g r/s (%s)", d.Source, *d.Value, d.Reason, *f.Value, f.Reason)
}

// limitEstimates reads each role's limit off its own family's trend, at the
// knobs' statistic and the scenario's target, over that role's pods; the
// fleet's is the lower role's and the headroom the fleet's less the rate.
// With no TPOT objective the decode limit carries none.
func TestLimitEstimates_ReadsPercentileTargetAndPods(t *testing.T) {
	// TTFT p90: 0.1 + 0.1 s per r/s per prefill pod; the TTFT mean reads
	// a different line, so a limit read at the wrong statistic shows.
	p90, _, ok := whatif.FitTrend([]whatif.TrendPoint{{X: 1, Y: 0.2}, {X: 2, Y: 0.3}, {X: 3, Y: 0.4}, {X: 4, Y: 0.5}})
	require.True(t, ok)
	mean, _, ok := whatif.FitTrend([]whatif.TrendPoint{{X: 1, Y: 0.1}, {X: 2, Y: 0.15}, {X: 3, Y: 0.2}, {X: 4, Y: 0.25}})
	require.True(t, ok)
	tpot, _, ok := whatif.FitTrend([]whatif.TrendPoint{{X: 1, Y: 0.006}, {X: 2, Y: 0.007}, {X: 3, Y: 0.008}, {X: 4, Y: 0.009}})
	require.True(t, ok)
	ts := &trendSet{trends: map[trendKey]whatif.Trend{{whatif.EstimateTTFT, 0.9}: p90, {whatif.EstimateTTFT, 0}: mean, {whatif.EstimateTPOT, 0}: tpot},
		why: map[trendKey]string{}, pd: true}
	refused := Figure{Refused: &Refusal{Reason: string(whatif.PinnedDefaultB), Detail: "stub"}}
	k := Knobs{Prefill: 3, Decode: 5, TTFTPercentile: 0.9, TPOTPercentile: 0}
	out := func() *PlanResponse {
		d := refused
		return &PlanResponse{Limits: Limits{Prefill: refused, Decode: &d, Fleet: FleetLimit{Figure: refused},
			Chosen: Chosen{Rate: 2, Headroom: refused}}}
	}

	p := &planner{sc: Scenario{TTFT: ResolvedObjective{Statistic: "p90", Target: 0.25}, TPOT: &ResolvedObjective{Statistic: "mean", Target: 0.0075}}}
	o := out()
	p.limitEstimates(ts, o, k)
	lim := o.Limits
	require.NotNil(t, lim.Prefill.Estimate)
	require.NotNil(t, lim.Prefill.Estimate.Value, lim.Prefill.Estimate.Reason)
	assert.InDelta(t, 1.5*3, *lim.Prefill.Estimate.Value, 1e-9, "p90 reads 0.25 s at 1.5 per prefill pod, over 3")
	require.NotNil(t, lim.Decode.Estimate)
	require.NotNil(t, lim.Decode.Estimate.Value, lim.Decode.Estimate.Reason)
	assert.InDelta(t, 2.5*5, *lim.Decode.Estimate.Value, 1e-9, "the mean TPOT reads 7.5 ms at 2.5 per decode pod, over 5")
	require.NotNil(t, lim.Fleet.Estimate)
	assert.InDelta(t, 4.5, *lim.Fleet.Estimate.Value, 1e-9, "the prefill limit binds")
	require.NotNil(t, lim.Chosen.Headroom.Estimate)
	assert.InDelta(t, 2.5, *lim.Chosen.Headroom.Estimate.Value, 1e-9, "4.5 less the rate 2")

	noTPOT := &planner{sc: Scenario{TTFT: ResolvedObjective{Statistic: "p90", Target: 0.25}}}
	o = out()
	noTPOT.limitEstimates(ts, o, k)
	assert.Nil(t, o.Limits.Decode.Estimate, "no TPOT objective: no decode limit estimate")
	require.NotNil(t, o.Limits.Fleet.Estimate)
	assert.Contains(t, o.Limits.Fleet.Estimate.Reason, "no figure for the decode limit")

	// A priced headroom carries none.
	o = out()
	o.Limits.Chosen.Headroom = Figure{Value: ptr(1.0), Unit: unitRate}
	p.limitEstimates(ts, o, k)
	assert.Nil(t, o.Limits.Chosen.Headroom.Estimate, "a priced headroom")
}

// On an aggregated fleet (no prefill role) a TTFT limit is read over the
// pods that serve both roles, the decode ones.
func TestLimitEstimate_AggregatedReadsTTFTOverTheDecodePods(t *testing.T) {
	tr, _, ok := whatif.FitTrend([]whatif.TrendPoint{{X: 1, Y: 0.2}, {X: 2, Y: 0.3}, {X: 3, Y: 0.4}, {X: 4, Y: 0.5}})
	require.True(t, ok)
	ts := &trendSet{trends: map[trendKey]whatif.Trend{{whatif.EstimateTTFT, 0}: tr}, why: map[trendKey]string{}, pd: false}
	refused := Figure{Refused: &Refusal{Reason: string(whatif.PinnedDefaultB), Detail: "stub"}}
	e := ts.limitEstimate(refused, whatif.EstimateTTFT, 0, 0.25, 0, 4)
	require.NotNil(t, e.Value, e.Reason)
	assert.InDelta(t, 1.5*4, *e.Value, 1e-9)
}

// The fleet's side and value do not depend on the roles' order, and a tie
// takes the tighter side: an at-most role tied with anything makes the
// fleet at most that value.
func TestFleetLimitEstimate_TiesAndOrder(t *testing.T) {
	refused := Figure{Refused: &Refusal{Reason: string(whatif.PinnedDefaultB), Detail: "stub"}}
	est := func(v float64, side whatif.BoundSide) *Estimate {
		return &Estimate{Value: ptr(v), Unit: unitRate, Source: string(whatif.EstimateTrend), Bound: string(side)}
	}
	for _, c := range []struct {
		name      string
		a, b      *Estimate
		value     float64
		wantBound whatif.BoundSide
	}{
		{"point and point", est(10, ""), est(10, ""), 10, ""},
		{"at least and at most", est(10, whatif.AtLeast), est(10, whatif.AtMost), 10, whatif.AtMost},
		{"point and at most", est(10, ""), est(10, whatif.AtMost), 10, whatif.AtMost},
		{"at least and at least", est(10, whatif.AtLeast), est(12, whatif.AtLeast), 10, whatif.AtLeast},
		{"at least under at most", est(5, whatif.AtLeast), est(20, whatif.AtMost), 5, ""},
	} {
		for _, order := range [][2]*Estimate{{c.a, c.b}, {c.b, c.a}} {
			e := fleetLimitEstimate(refused, []roleLimit{{role: rolePrefill, f: refused, est: order[0]}, {role: roleDecode, f: refused, est: order[1]}})
			require.NotNil(t, e, c.name)
			require.NotNil(t, e.Value, c.name)
			assert.Equal(t, c.value, *e.Value, c.name)
			assert.Equal(t, string(c.wantBound), e.Bound, c.name)
		}
	}
}

// A priced prefill limit known only as a lower bound, by either flag, is at
// least its value, and is never said to bind.
func TestFleetLimitEstimate_ALowerBoundPrefillByEitherFlag(t *testing.T) {
	refused := Figure{Refused: &Refusal{Reason: string(whatif.PinnedDefaultB), Detail: "stub"}}
	high := &Estimate{Value: ptr(40.0), Unit: unitRate, Source: string(whatif.EstimateBound), Bound: string(whatif.AtLeast)}
	for _, flag := range []whatif.Flag{whatif.VPLowerBound, whatif.KneeAtServedWork} {
		pf := Figure{Value: ptr(18.8), Unit: unitRate, Flags: []string{string(flag)}}
		e := fleetLimitEstimate(refused, []roleLimit{{role: rolePrefill, f: pf}, {role: roleDecode, f: refused, est: high}})
		require.NotNil(t, e.Value, flag)
		assert.Equal(t, string(whatif.AtLeast), e.Bound, flag)
		assert.Contains(t, e.Reason, "not said to bind", flag)
	}
}

// A role whose value is not a finite rate is read as none, and the fleet's
// estimate marshals.
func TestFleetLimitEstimate_SkipsNonFiniteRoles(t *testing.T) {
	refused := Figure{Refused: &Refusal{Reason: string(whatif.PinnedDefaultB), Detail: "stub"}}
	good := &Estimate{Value: ptr(10.0), Unit: unitRate, Source: string(whatif.EstimateTrend)}
	for _, bad := range []*Estimate{
		{Value: ptr(math.NaN()), Unit: unitRate, Source: string(whatif.EstimateTrend)},
		{Value: ptr(math.Inf(1)), Unit: unitRate, Source: string(whatif.EstimateTrend)},
		{Unit: unitRate, Source: EstimateNone},
	} {
		e := fleetLimitEstimate(refused, []roleLimit{{role: rolePrefill, f: refused, est: bad}, {role: roleDecode, f: refused, est: good}})
		require.NotNil(t, e.Value)
		assert.Equal(t, 10.0, *e.Value)
		assert.Contains(t, e.Reason, "no figure for the prefill limit")
		_, err := json.Marshal(e)
		assert.NoError(t, err)
	}
}

// onSide puts a band on the fleet's side: an at-most bound's has no low end
// and gains a high one, an at-least bound's loses its high end, neither has
// a spread; a point's is as it was.
func TestOnSide_PutsABandOnItsSide(t *testing.T) {
	assert.Nil(t, onSide(nil, 10, whatif.AtMost))
	pt := &EstimateBand{Lo: 8, Hi: ptr(12.5), Factor: 1.25, Spread: ptr(0.25), Coverage: whatif.EstimateCoverage, Calibration: EstimateCalibratedClass}
	m := onSide(&EstimateBand{Lo: 8, Factor: 1.25}, 10, whatif.AtMost)
	assert.Zero(t, m.Lo)
	require.NotNil(t, m.Hi)
	assert.InDelta(t, 12.5, *m.Hi, 1e-12)
	assert.Nil(t, m.Spread)
	l := onSide(pt, 10, whatif.AtLeast)
	assert.Nil(t, l.Hi)
	assert.Nil(t, l.Spread)
	assert.Equal(t, 8.0, l.Lo)
	assert.Equal(t, *pt, *onSide(pt, 10, ""))
	// widenedDown keeps a point's higher high end.
	w := widenedDown(&EstimateBand{Lo: 8, Hi: ptr(100.0), Factor: 1.25, Spread: ptr(0.25)}, 10, 5, pt, "")
	require.NotNil(t, w.Hi)
	assert.Equal(t, 100.0, *w.Hi)
}

// A TTFT refused past capacity, read as the trend's at-least bound past
// the highest load measured, is raised to the TTFT the model prices at the
// knee, as an at-least bound whose band's lower edge is the bound itself.
// A trend point, inside the measured range, is what the fleet was measured
// to see and is never raised; nor is a bound over the knee's TTFT, a
// figure the model priced, or a refusal not past capacity.
func TestAtLeastPriced_OnlyTheBoundPastTheMeasuredRange(t *testing.T) {
	price := func(x float64) whatif.Result {
		if x >= 20 {
			return whatif.Unanswerable{Reason: whatif.PastLowerBoundKnee}
		}
		return whatif.TTFT{Seconds: x}
	}
	past := Figure{Unit: unitSeconds, Refused: &Refusal{Reason: string(whatif.PastLowerBoundKnee)}}
	bound := &Estimate{Value: ptr(5.0), Unit: unitSeconds, Source: string(whatif.EstimateBound), Bound: string(whatif.AtLeast),
		Reason: "load 9 per pod is past the highest measured, 3: " + whatif.TrendAtLeastWords, Band: &EstimateBand{Lo: 2.5, Factor: 2, Wide: true, Coverage: 0.8, Calibration: "class", Clusters: 2}}
	got := atLeastPriced(bound, past, price, 30, 10)
	require.NotNil(t, got.Value)
	assert.InDelta(t, 10.0, *got.Value, 1e-12, "the TTFT at the knee, 10 r/s")
	assert.Equal(t, string(whatif.AtLeast), got.Bound)
	assert.Equal(t, string(whatif.EstimateBound), got.Source)
	require.NotNil(t, got.Band)
	assert.InDelta(t, 10.0, got.Band.Lo, 1e-12, "the band reads no lower than the bound")
	assert.Nil(t, got.Band.Hi)
	assert.Nil(t, got.Band.Spread)
	assert.False(t, got.Band.Wide)
	assert.Equal(t, 0.8, got.Band.Coverage)
	assert.Contains(t, got.Reason, "past the highest measured, 3, over the trend there; at least the TTFT the model prices at 10 r/s")
	assert.Equal(t, 1, strings.Count(got.Reason, "at least"), "one lower bound named, the one the figure reads: %s", got.Reason)
	assert.InDelta(t, 5.0, *bound.Value, 0, "the estimate passed in is not changed")

	none := &Estimate{Unit: unitSeconds, Source: EstimateNone, Reason: "no trend"}
	got = atLeastPriced(none, past, price, 30, 10)
	require.NotNil(t, got.Value)
	assert.InDelta(t, 10.0, *got.Value, 1e-12)
	assert.Nil(t, got.Band)

	point := &Estimate{Value: ptr(5.0), Unit: unitSeconds, Source: string(whatif.EstimateTrend),
		Band: &EstimateBand{Lo: 2.5, Hi: ptr(10.0), Factor: 2, Spread: ptr(1.0)}}
	assert.Same(t, point, atLeastPriced(point, past, price, 30, 10), "a trend point inside the measured range")
	over := &Estimate{Value: ptr(11.0), Unit: unitSeconds, Source: string(whatif.EstimateBound), Bound: string(whatif.AtLeast)}
	assert.Same(t, over, atLeastPriced(over, past, price, 30, 10), "a bound over the knee's TTFT")
	priced := Figure{Value: ptr(3.0), Unit: unitSeconds}
	model := &Estimate{Value: ptr(3.0), Unit: unitSeconds, Source: string(whatif.EstimateModel)}
	assert.Same(t, model, atLeastPriced(model, priced, price, 30, 10), "a figure the model priced")
	other := Figure{Unit: unitSeconds, Refused: &Refusal{Reason: string(whatif.NoLine)}}
	assert.Same(t, bound, atLeastPriced(bound, other, price, 30, 10), "a refusal not past capacity")
}
