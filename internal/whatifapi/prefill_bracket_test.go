package whatifapi

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// bracketDay is a day plan of n cycles at rate on r's fleets, run on had,
// asked with the bracket on or off.
func bracketDay(t *testing.T, r *stubResolver, n int, rate float64, had FleetCounts, on bool) *DayPlanResponse {
	t.Helper()
	res, err := r.Resolve(t.Context(), InputsRequest{})
	require.NoError(t, err)
	t0 := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	for i := range n {
		res.Series = append(res.Series, SeriesSample{At: t0.Add(time.Duration(i) * 15 * time.Second), Rate: rate, RateKnown: true,
			Prefill: had.Prefill, Decode: had.Decode})
	}
	p, err := DayPlan(t.Context(), res, DayPlanRequest{PrefillBracket: &on}, "schema-v3")
	require.NoError(t, err)
	return p
}

// Where V_P is only the served peak, prefill is not sized, and the bucket
// carries a bracket: its upper end is the count the same fleets size with
// V_P assumed at that peak (the stub's own fleets, here), and with no trend
// to read a point from, the point is the upper end. Off, no bucket carries
// one, and with a V_P learned none does either.
func TestDayPlanBracketWhereVPIsALowerBound(t *testing.T) {
	const rate = 6.0
	had := FleetCounts{Prefill: 2, Decode: 2}
	learned := bracketDay(t, &stubResolver{}, 20, rate, had, true)
	require.Equal(t, BucketSized, learned.Buckets[0].Status)
	require.NotNil(t, learned.Buckets[0].Needed.Prefill)
	want := *learned.Buckets[0].Needed.Prefill
	assert.Nil(t, learned.Buckets[0].PrefillBracket, "a V_P learned from a queue carries no bracket: the model's count stands")

	p := bracketDay(t, &stubResolver{lowerBoundVP: 5000}, 20, rate, had, true)
	b := p.Buckets[0]
	assert.Contains(t, b.Flags, FlagPrefillNotPriced, "the plan as asked still does not size prefill")
	require.NotNil(t, b.Needed)
	assert.Nil(t, b.Needed.Prefill, "nothing the plan sizes moves")
	pb := b.PrefillBracket
	require.NotNil(t, pb, "a bucket whose V_P is a lower bound carries a bracket")
	assert.Equal(t, BracketLabel, pb.Label)
	assert.Equal(t, 5000.0, pb.VP)
	assert.Equal(t, want, pb.Upper, "the upper end is the count sized with V_P assumed at its lower bound")
	assert.False(t, pb.UpperAtLeast)
	assert.Equal(t, BracketPointServedPeak, pb.PointSource, "no trend to read: the point is the upper end")
	assert.Equal(t, pb.Upper, pb.Point)
	assert.Equal(t, [2]int{want, want}, [2]int{pb.Lo, pb.Hi})
	assert.True(t, strings.Contains(strings.Join(p.Notes, " "), "Prefill bracket"), "the plan names how its brackets were read")

	off := bracketDay(t, &stubResolver{lowerBoundVP: 5000}, 20, rate, had, false)
	assert.Nil(t, off.Buckets[0].PrefillBracket, "off, no bracket")
	assert.NotEqual(t, off.DayPlanID, p.DayPlanID, "a plan with brackets is another plan")
	assert.False(t, strings.Contains(strings.Join(off.Notes, " "), "Prefill bracket"))
}

// A rate no count within the bound serves at the lower-bound V_P gives the
// bound as the upper end, at least.
func TestDayPlanBracketUnmetAtTheBoundIsAtLeast(t *testing.T) {
	r := &stubResolver{lowerBoundVP: 5000}
	res, err := r.Resolve(t.Context(), InputsRequest{})
	require.NoError(t, err)
	t0 := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	for i := range 20 {
		res.Series = append(res.Series, SeriesSample{At: t0.Add(time.Duration(i) * 15 * time.Second), Rate: 6, RateKnown: true, Prefill: 1, Decode: 1})
	}
	on := true
	p, err := DayPlan(t.Context(), res, DayPlanRequest{PrefillBracket: &on, MaxReplicas: &FleetKnob{Prefill: intPtr(1), Decode: intPtr(8)}}, "schema-v3")
	require.NoError(t, err)
	pb := p.Buckets[0].PrefillBracket
	require.NotNil(t, pb)
	assert.True(t, pb.UpperAtLeast, "one prefill replica does not serve 6 r/s at the stub's knee")
	assert.Equal(t, 1, pb.Upper)
	assert.Equal(t, 1, pb.Hi)
}

func intPtr(n int) *int { return &n }

// stubTrends is a P/D source's TTFT mean trend near 0.1 + 0.02 x, fitted on
// 12 steps at loads per prefill pod 1 to 8, each 3% off the line.
func stubTrends(t *testing.T) *trendSet {
	t.Helper()
	ps := make([]whatif.TrendPoint, 0, 12)
	for i := range 12 {
		x := 1 + 7*float64(i)/11
		ps = append(ps, whatif.TrendPoint{X: x, Y: (0.1 + 0.02*x) * (1 + 0.03*float64(1-2*(i%2)))})
	}
	tr, why, ok := whatif.FitTrend(ps)
	require.True(t, ok, why)
	return &trendSet{trends: map[trendKey]whatif.Trend{{whatif.EstimateTTFT, 0}: tr}, why: map[trendKey]string{}, pd: true}
}

// The point off a trend is the count at which the trend meets the target:
// 0.2 s at 5 r/s a pod, so 12 r/s is 3 pods, with a band of counts around
// it; a target the trend meets at its highest load measured (8 a pod) is at
// most ceil(12/8) = 2, a bound.
func TestTrendPointIsTheCountAtTheTarget(t *testing.T) {
	in := bracketInputs{rate: 12, target: 0.2, trends: stubTrends(t), src: FleetCounts{Prefill: 4, Decode: 4}, maxCount: 32}
	p, ok, why := trendPoint(in)
	require.True(t, ok, why)
	assert.Equal(t, 3, p.n)
	assert.Empty(t, p.bound)
	require.NotNil(t, p.band)
	assert.LessOrEqual(t, p.band.Lo, 3)
	assert.GreaterOrEqual(t, p.band.Hi, 3)
	assert.Less(t, p.band.Lo, p.band.Hi, "a point's band spans counts both sides")
	assert.InDelta(t, whatif.EstimateCoverage, p.band.Coverage, 1e-9)

	in.target = 0.5
	p, ok, why = trendPoint(in)
	require.True(t, ok, why)
	assert.Equal(t, 2, p.n)
	assert.Equal(t, string(whatif.AtMost), p.bound, "the load is at least the highest measured, so the count is at most the point")

	in.trends = &trendSet{trends: map[trendKey]whatif.Trend{}, why: map[trendKey]string{{whatif.EstimateTTFT, 0}: "2 measured step(s)"}, pd: true}
	_, ok, why = trendPoint(in)
	assert.False(t, ok)
	assert.Contains(t, why, "2 measured step(s)")
}

// The bracket's ends are the lower and the higher of the point and the
// upper end, whichever is which: a model's point above the upper end raises
// Hi to it and says so.
func TestBracketEndsOrderThePointAndTheUpperEnd(t *testing.T) {
	r := &stubResolver{lowerBoundVP: 5000}
	res, err := r.Resolve(t.Context(), InputsRequest{})
	require.NoError(t, err)
	e := &inputsEntry{doc: res.Inputs, pricer: res.Pricer}
	sc, err := scenarioOf(&e.doc, PlanRequest{Fleet: &FleetKnob{Prefill: intPtr(1), Decode: intPtr(1)}})
	require.NoError(t, err)
	k, err := sc.knobs()
	require.NoError(t, err)
	z := &sizer{e: e, sc: sc, k: k, bound: FleetCounts{Prefill: 32, Decode: 32}, seen: map[FleetCounts]sizeEval{}, plain: map[FleetCounts]sizeEval{}}
	br, err := newBracketer(z)
	require.NoError(t, err)
	require.True(t, br.ok)
	base := bracketInputs{rate: 6, target: sc.TTFT.Target, src: FleetCounts{Prefill: 2, Decode: 2}, maxCount: 32}
	up, err := br.bracket(t.Context(), base)
	require.NoError(t, err)
	require.NotNil(t, up)

	high := base
	high.priced, high.byModel = intPtr(up.Upper+4), true
	b, err := br.bracket(t.Context(), high)
	require.NoError(t, err)
	assert.Equal(t, BracketPointModel, b.PointSource)
	assert.Equal(t, [2]int{up.Upper, up.Upper + 4}, [2]int{b.Lo, b.Hi})
	assert.Contains(t, b.Reason, "above the upper end")

	low := base
	low.priced, low.byModel = intPtr(1), true
	b, err = br.bracket(t.Context(), low)
	require.NoError(t, err)
	assert.Equal(t, [2]int{1, up.Upper}, [2]int{b.Lo, b.Hi})

	// A count the planner's own model sized (no experimental TTFT) is not a
	// point: with no trend, the point is the upper end.
	classic := base
	classic.priced = intPtr(1)
	b, err = br.bracket(t.Context(), classic)
	require.NoError(t, err)
	assert.Equal(t, BracketPointServedPeak, b.PointSource)
	assert.False(t, math.IsNaN(b.VP))
}

// A V_P learned, or one the caller assumed, gives no bracketer.
func TestNoBracketWhereVPIsLearnedOrAssumed(t *testing.T) {
	for _, c := range []struct {
		name string
		r    *stubResolver
		vp   *float64
	}{{"learned", &stubResolver{}, nil}, {"assumed", &stubResolver{lowerBoundVP: 5000}, ptr(9000.0)}} {
		t.Run(c.name, func(t *testing.T) {
			res, err := c.r.Resolve(t.Context(), InputsRequest{})
			require.NoError(t, err)
			e := &inputsEntry{doc: res.Inputs, pricer: res.Pricer}
			k := Knobs{Assume: Assume{VP: c.vp}}
			br, err := newBracketer(&sizer{e: e, k: k})
			require.NoError(t, err)
			assert.False(t, br.ok)
			b, err := br.bracket(t.Context(), bracketInputs{rate: 6})
			require.NoError(t, err)
			assert.Nil(t, b)
		})
	}
}

// A size where V_P is a lower bound carries the bracket beside its unmet
// answer, the upper end the stub's own size at that rate (3 prefill at 15
// r/s and a 50 ms TPOT, stubSizes); asked off, none.
func TestSizeCarriesTheBracket(t *testing.T) {
	h := New(Config{Resolver: &stubResolver{lowerBoundVP: 5000}, WhatifSchema: "schema-v3"}).Handler()
	id := inputsOf(t, h)
	req := sizeAt(id, 15, 0.05)
	on := true
	req.PrefillBracket = &on
	out, _ := sizeOf(t, h, req)
	require.NotNil(t, out.PrefillBracket)
	assert.Equal(t, 3, out.PrefillBracket.Upper)
	assert.Equal(t, [2]int{3, 3}, [2]int{out.PrefillBracket.Lo, out.PrefillBracket.Hi})

	off := false
	req.PrefillBracket = &off
	out, _ = sizeOf(t, h, req)
	assert.Nil(t, out.PrefillBracket)

	// The server's default answers a size that does not say.
	h = New(Config{Resolver: &stubResolver{lowerBoundVP: 5000}, WhatifSchema: "schema-v3", PrefillBracket: true}).Handler()
	id = inputsOf(t, h)
	out, _ = sizeOf(t, h, sizeAt(id, 15, 0.05))
	assert.NotNil(t, out.PrefillBracket)
}
