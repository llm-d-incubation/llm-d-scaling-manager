package whatifapi

import (
	"encoding/json"
	"math"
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

// With the shipped bands, a TTFT the model priced takes a band whose cell
// has only whatif.MinCalibrationClusters clusters: it is labelled untested,
// and its reason says so. A TPOT the model priced reads a tested cell.
func TestTrendSet_AModelTTFTBandIsUntested(t *testing.T) {
	ts := &trendSet{trends: map[trendKey]whatif.Trend{}, why: map[trendKey]string{}, pd: true}
	f := Figure{Value: ptr(0.4), Unit: unitSeconds}
	e := ts.estimate(f, whatif.EstimateTTFT, 0.9, 1, true, 2, 0)
	assert.Equal(t, string(whatif.EstimateModel), e.Source)
	require.NotNil(t, e.Band)
	assert.Equal(t, EstimateCalibratedUntested, e.Band.Calibration)
	assert.Contains(t, e.Reason, "not yet tested on held-out recordings")

	tp := ts.estimate(f, whatif.EstimateTPOT, 0.9, 1, true, 2, 0)
	require.NotNil(t, tp.Band)
	assert.NotEqual(t, EstimateCalibratedUntested, tp.Band.Calibration)
	assert.NotContains(t, tp.Reason, "not yet tested")
}

// An aggregated fleet's figure finds no cell of its role among the shipped
// bands, all calibrated on P/D recordings: it takes the pooled band, and its
// reason says the band holds no aggregated recording.
func TestTrendSet_AnAggregatedBandSaysItIsPDOnly(t *testing.T) {
	tr, _, ok := whatif.FitTrend([]whatif.TrendPoint{{X: 1, Y: 0.01}, {X: 2, Y: 0.02}, {X: 3, Y: 0.03}, {X: 4, Y: 0.044}})
	require.True(t, ok)
	agg := &trendSet{trends: map[trendKey]whatif.Trend{{whatif.EstimateTPOT, 0.9}: tr}, why: map[trendKey]string{}}
	refused := Figure{Refused: &Refusal{Reason: string(whatif.NoFixedLatency), Detail: "stub"}}
	e := agg.estimate(refused, whatif.EstimateTPOT, 0.9, 2.5, true, 0, 0)
	assert.Equal(t, string(whatif.EstimateTrend), e.Source)
	require.NotNil(t, e.Band)
	assert.Equal(t, EstimateCalibratedPooled, e.Band.Calibration)
	assert.Contains(t, e.Reason, "band pooled from P/D recordings only: no aggregated recording calibrates one")

	pd := &trendSet{trends: agg.trends, why: map[trendKey]string{}, pd: true}
	assert.NotContains(t, pd.estimate(refused, whatif.EstimateTPOT, 0.9, 2.5, true, 2, 0).Reason, "P/D recordings only")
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
