package whatif

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// G (RankMixtureOptions.StructuralLevel): v2 is fitted as with it off, and
// the structural TTFT beside it on the same window. At a step, the mean is
// the structural TTFT's level there and each quantile over the mean is
// v2's; a rate other than the step's own, or no step, is refused as the
// structural TTFT refuses it. The report carries the costs and the fit
// window's mean at the level, and every figure is flagged.
func TestStructuralLevel_MeanIsTheStructuralTTFTsTailIsV2s(t *testing.T) {
	steps := structuralSteps(t, wideSpread)
	o := RankMixtureOptions{StratifiedMoments: true, NoSpread: true}
	v2, _, err := FitRankMixture(steps, o)
	require.NoError(t, err)
	fo := o
	fo.Structural = true
	f, _, err := FitRankMixture(steps, fo)
	require.NoError(t, err)
	o.StructuralLevel = true
	g, gd, err := FitRankMixture(steps, o)
	require.NoError(t, err)

	require.NotNil(t, g.StructuralLevel)
	assert.Nil(t, g.Structural, "v2's model, not the structural TTFT")
	own := g
	own.StructuralLevel = nil
	assert.Equal(t, v2, own, "v2's own fit is untouched")
	assert.Equal(t, f.Structural.Costs, g.StructuralLevel.Costs, "the structural TTFT's own costs")
	assert.InDelta(t, f.Structural.Fixed, g.StructuralLevel.Fixed, 1e-12)

	qs := []float64{0.5, 0.9, 0.95}
	for _, st := range steps[:8] {
		dv, u := v2.Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
		require.Nil(t, u)
		mv, qv := v2.DrawStats(dv, qs...)
		df, u := f.AtStep(st).Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
		require.Nil(t, u)
		mf, _ := f.DrawStats(df)
		at := g.AtStep(st)
		dg, u := at.Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
		require.Nil(t, u)
		mg, qg := at.DrawStats(dg, qs...)
		assert.InEpsilon(t, mf, mg, 1e-12, "the mean is the structural TTFT's at %s", st.At)
		assert.InDelta(t, st.RouterMean, mg, 1e-9, "the synthetic steps' level is their router mean")
		for i := range qs {
			assert.InEpsilon(t, qv[i]/mv, qg[i]/mg, 1e-12, "quantile %g over the mean is v2's at %s", qs[i], st.At)
		}
		require.NotEqual(t, mv, mg, "the level moved the mean, so the check above is not v2's figures read twice")
		_, u = at.Draws(1.5*st.Rate, st.Computed, st.Prompt, 2000)
		require.NotNil(t, u)
		assert.Contains(t, u.Error(), "own rate")
	}
	_, u := g.Draws(steps[0].Rate, steps[0].Computed, steps[0].Prompt, 2000)
	require.NotNil(t, u, "not priced at a step")

	r := RankMixtureReport{}
	r.tail(g, gd)
	require.NotNil(t, r.StructuralLevel)
	assert.Nil(t, r.Structural)
	assert.InDelta(t, 1, r.StructuralLevel.FitMean, 1e-9, "the fit window's mean at the level")
	assert.Equal(t, []Flag{RankMixtureStructuralLevel}, r.ShortFlags())
	assert.Contains(t, g.Assumed(), "structural TTFT's level")

	// The held-out folds score the mean at the level, not v2's.
	h := RankMixtureStructuralHeldOut(steps, o, 0.2)
	require.Positive(t, h.Steps)
	assert.InDelta(t, 1, h.MedianRatio, 1e-9, "the folds score the level")
	v2h := RankMixtureStructuralHeldOut(steps, RankMixtureOptions{StratifiedMoments: true, NoSpread: true}, 0.2)
	assert.Greater(t, math.Abs(v2h.MedianRatio-1), 1e-3, "v2's own folds do not read 1, so the check above reads the level")
}

// leveled moves a mean and its quantiles onto the level by one ratio, and
// leaves them as given without the level or a v2 mean to take the ratio to.
func TestStructuralLevel_LeveledKeepsEachQuantileOverTheMean(t *testing.T) {
	d := RankMixtureDraws{LevelOn: true, Level: 3}
	m, q := d.leveled(2, []float64{1, 4})
	assert.InDelta(t, 3, m, 1e-15)
	assert.InDeltaSlice(t, []float64{1.5, 6}, q, 1e-15)
	for _, bad := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		m, q = d.leveled(bad, []float64{1, 4})
		assert.Equal(t, []float64{1, 4}, q, "no ratio to %v", bad)
		if !math.IsNaN(bad) {
			assert.Equal(t, bad, m)
		}
	}
	d.LevelOn = false
	m, q = d.leveled(2, []float64{1, 4})
	assert.InDelta(t, 2, m, 0)
	assert.Equal(t, []float64{1, 4}, q, "off, v2's own")
}

// A level at or below 0, or not finite, is no TTFT: the step is refused,
// for the structural TTFT and for its level alike, and no quantile is moved
// by a ratio to it.
func TestStructuralLevel_RefusesALevelThatIsNoTTFT(t *testing.T) {
	known := StructuralCosts{Cost: [structuralTiers]float64{1e-4, 0, 0}, Known: [structuralTiers]bool{true, true, true}}
	in := structuralInputs{queue: 0.1, hop: 0.05, tokens: [structuralTiers]float64{1000, 0, 0}}
	l, why := StructuralTTFT{Costs: known, Fixed: 0.2}.levelOf(in)
	assert.Empty(t, why)
	assert.InDelta(t, 0.45, l, 1e-12)
	for _, fixed := range []float64{-0.35, -1, math.NaN(), math.Inf(1)} {
		l, why = StructuralTTFT{Costs: known, Fixed: fixed}.levelOf(in)
		assert.Zero(t, l, "fixed %v", fixed)
		assert.Contains(t, why, "not a TTFT", "fixed %v", fixed)
	}
}

// AtScaledStep keeps the level the step's own and admits v2's draws at the
// step's rate times the scale only; AtStep admits the step's own rate only.
func TestStructuralLevel_AtScaledStepDrawsV2AtTheScaledRate(t *testing.T) {
	steps := structuralSteps(t, wideSpread)
	o := RankMixtureOptions{StratifiedMoments: true, NoSpread: true}
	v2, _, err := FitRankMixture(steps, o)
	require.NoError(t, err)
	o.StructuralLevel = true
	g, _, err := FitRankMixture(steps, o)
	require.NoError(t, err)
	qs := []float64{0.5, 0.9}
	for _, st := range steps[:4] {
		at := g.AtStep(st)
		d1, u := at.Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
		require.Nil(t, u)
		m1, _ := at.DrawStats(d1, qs...)
		scaled := g.AtScaledStep(st, 0.5)
		_, u = scaled.Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
		require.NotNil(t, u, "the scaled step refuses the unscaled rate")
		d, u := scaled.Draws(0.5*st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
		require.Nil(t, u)
		m, q := scaled.DrawStats(d, qs...)
		dv, u := v2.Draws(0.5*st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
		require.Nil(t, u)
		mv, qv := v2.DrawStats(dv, qs...)
		assert.InEpsilon(t, m1, m, 1e-12, "the level is the step's own at %s", st.At)
		for i := range qs {
			assert.InEpsilon(t, qv[i]/mv, q[i]/m, 1e-12, "quantile %g over the mean is v2's at the scaled rate", qs[i])
		}
		assert.Equal(t, st.Rate, at.StructuralLevel.at.rate, "AtScaledStep did not move AtStep's own step")
	}
	own := g.AtScaledStep(steps[0], 0.5)
	own.StructuralLevel = nil
	assert.Equal(t, v2, own, "v2's own fit is untouched")
}

// The fit takes each step's residual on the sum before the fixed latency,
// of any sign: a sum at or below 0 is a residual the fixed latency's median
// must read, not a step to leave out, as pricing leaves out a level at or
// below 0.
func TestStructural_FitReadsASumOfAnySign(t *testing.T) {
	neg := StructuralCosts{Cost: [structuralTiers]float64{-1e-4, 0, 0}, Known: [structuralTiers]bool{true, true, true}}
	in := structuralInputs{queue: 0.01, hop: 0.01, tokens: [structuralTiers]float64{1000, 0, 0}}
	sum, why := StructuralTTFT{Costs: neg}.sumOf(in)
	assert.Empty(t, why, "the sum is read at any sign")
	assert.InDelta(t, -0.08, sum, 1e-12)
	_, why = StructuralTTFT{Costs: neg}.levelOf(in)
	assert.Contains(t, why, "not a TTFT", "pricing refuses it")
	l, why := StructuralTTFT{Costs: neg, Fixed: 0.5}.levelOf(in)
	assert.Empty(t, why)
	assert.InDelta(t, 0.42, l, 1e-12, "with the fixed latency the level is the sum plus it")

	steps := structuralSteps(t, wideSpread)
	s, f, err := FitStructural(steps, nil)
	require.NoError(t, err)
	n := 0
	for _, st := range steps {
		if in, why := s.inputsOf(st); why == "" && st.RouterMean > 0 {
			if _, why := s.sumOf(in); why == "" {
				n++
			}
		}
	}
	assert.Equal(t, n, f.FixedFrom, "every step whose inputs and costs are read gives a residual")
}

// The structural TTFT's level is the step's measured engine queue plus its
// costs, so it is known only at a step's own load. Fleet pricing
// (MixtureWindowFit.Price, the planner's main view and the slo analyzer's
// replicas-to-SLO) carries it from the pooled step (CarryLevel): at the
// pooled step's own load the figure is G's; at any other rate or pod count
// it is v2's mean plus G's offset at the pooled step, each quantile over
// the mean v2's. Without the carry every candidate fleet was refused.
func TestStructuralLevel_FleetPricingCarriesTheLevel(t *testing.T) {
	steps := structuralSteps(t, wideSpread)
	o := RankMixtureOptions{StratifiedMoments: true, NoSpread: true}
	v2, _, err := FitRankMixture(steps, o)
	require.NoError(t, err)
	o.StructuralLevel = true
	g, _, err := FitRankMixture(steps, o)
	require.NoError(t, err)
	pooled := steps[len(steps)/2]
	plain := MixtureWindowFit{Fitted: &RankMixtureFitted{M: v2}, Pooled: pooled}
	level := MixtureWindowFit{Fitted: &RankMixtureFitted{M: g}, Pooled: pooled}

	own, _, ok := level.Price(pooled.Rate, 1)
	require.True(t, ok, "at the pooled step's own load it prices")
	assert.InDelta(t, pooled.RouterMean, own, 1e-9, "there it is G's figure: the synthetic step's level is its router mean")
	v2own, _, ok := plain.Price(pooled.Rate, 1)
	require.True(t, ok)
	shift := own - v2own
	require.Greater(t, math.Abs(shift), 1e-3, "the level moves v2's mean, so the checks below are not v2's figures read twice")

	for _, c := range []struct{ rate, scale float64 }{{pooled.Rate * 1.5, 1}, {pooled.Rate, 0.5}, {pooled.Rate * 0.7, 2}} {
		mv, qv, ok := plain.Price(c.rate, c.scale, 0.9)
		require.True(t, ok, "v2 prices a fleet at %v", c)
		mg, qg, ok := level.Price(c.rate, c.scale, 0.9)
		require.True(t, ok, "the level is carried to a load it did not measure: %v", c)
		assert.InDelta(t, mv+shift, mg, 1e-9, "v2's mean plus the pooled step's offset at %v", c)
		assert.InEpsilon(t, qv[0]/mv, qg[0]/mg, 1e-12, "the p90 over the mean is v2's at %v", c)
	}

	// The cached carry is the one Price would read without it.
	fresh := MixtureWindowFit{Fitted: level.Fitted, Pooled: pooled}
	fresh.carried, fresh.carryErr = nil, nil
	a, _, _ := fresh.Price(pooled.Rate*1.3, 1)
	b, _, _ := level.Price(pooled.Rate*1.3, 1)
	assert.InDelta(t, a, b, 1e-12)
}

// CarryLevel refuses an anchor the level does not price (no measured queue),
// and a shift that takes a mean to 0 or below is no TTFT: every figure is
// NaN, which fleet pricing refuses.
func TestStructuralLevel_CarryRefusesWhatItCannotPrice(t *testing.T) {
	steps := structuralSteps(t, wideSpread)
	o := RankMixtureOptions{StratifiedMoments: true, NoSpread: true, StructuralLevel: true}
	g, _, err := FitRankMixture(steps, o)
	require.NoError(t, err)
	st := steps[3]
	st.Ranks = append([]MixtureRank(nil), st.Ranks...)
	for i := range st.Ranks {
		st.Ranks[i].QueueTime = math.NaN()
	}
	_, u := g.CarryLevel(st, 1)
	require.NotNil(t, u)
	assert.Contains(t, u.Error(), "queue time is not measured")

	c, u := g.CarryLevel(steps[3], 1)
	require.Nil(t, u)
	assert.Nil(t, c.StructuralLevel, "the carried model is v2's")
	assert.True(t, c.LevelShiftOn)
	assert.Contains(t, c.Assumed(), "carried to every load")

	mean, qs := shiftedLevel(1, []float64{2}, -1)
	assert.True(t, math.IsNaN(mean) && math.IsNaN(qs[0]), "a mean shifted to 0 is no TTFT")
	mean, qs = shiftedLevel(1, []float64{2}, 0.5)
	assert.InDelta(t, 1.5, mean, 1e-12)
	assert.InDelta(t, 3, qs[0], 1e-12, "the quantile moves by the mean's ratio")
	none := RankMixture{}
	same, u := none.CarryLevel(steps[3], 1)
	require.Nil(t, u)
	assert.False(t, same.LevelShiftOn, "a model without the level is returned as it is")
}
