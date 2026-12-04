package whatif

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// FitTrend is class-matrix BL-lin's lin_predict: the least-squares line,
// the mean with one load level, and no trend with fewer than 2 points.
// Points with no latency are left out.
func TestFitTrend_IsTheLeastSquaresLine(t *testing.T) {
	tr, why, ok := FitTrend([]TrendPoint{{1, 1.1}, {2, 1.9}, {3, 3.2}, {4, 3.8}, {5, 0}})
	require.True(t, ok, why)
	// OLS by hand: mean x 2.5, mean y 2.5, sxy 4.7, sxx 5.
	assert.InDelta(t, 0.94, tr.Slope, 1e-12)
	assert.InDelta(t, 2.5-0.94*2.5, tr.Intercept, 1e-12)
	assert.Equal(t, 4, tr.Points, "the point with no latency is left out")
	assert.Equal(t, 1.0, tr.Lo)
	assert.Equal(t, 4.0, tr.Hi)

	flat, _, ok := FitTrend([]TrendPoint{{2, 1}, {2, 3}})
	require.True(t, ok)
	assert.Equal(t, 2.0, flat.Intercept, "one load level: the mean")
	assert.Zero(t, flat.Slope)

	_, why, ok = FitTrend([]TrendPoint{{2, 1}, {math.Inf(1), 3}})
	assert.False(t, ok)
	assert.Contains(t, why, "1 measured step(s)")
}

// Inside the measured load the trend is a point; past it, the line at the
// nearer edge, a bound from below above the range and from above below it;
// a line at or below 0 is no estimate.
func TestTrend_AtIsAPointInsideAndABoundPast(t *testing.T) {
	tr, _, ok := FitTrend([]TrendPoint{{1, 1}, {2, 2}, {3, 3}})
	require.True(t, ok)
	v, src, side, _, ok := tr.At(2.5)
	require.True(t, ok)
	assert.InDelta(t, 2.5, v, 1e-12)
	assert.Equal(t, EstimateTrend, src)
	assert.Empty(t, side)

	v, src, side, why, ok := tr.At(10)
	require.True(t, ok)
	assert.InDelta(t, 3, v, 1e-12, "the line at the highest load measured, not extrapolated")
	assert.Equal(t, EstimateBound, src)
	assert.Equal(t, AtLeast, side)
	assert.Contains(t, why, "past the highest measured")

	v, _, side, _, ok = tr.At(0.2)
	require.True(t, ok)
	assert.InDelta(t, 1, v, 1e-12)
	assert.Equal(t, AtMost, side)

	falls, _, ok := FitTrend([]TrendPoint{{1, 10}, {2, 0.1}, {3, 0.1}, {4, 0.1}, {5, 0.1}})
	require.True(t, ok)
	_, _, _, why, ok = falls.At(5)
	assert.False(t, ok, "the line reads under 0 at 5")
	assert.Contains(t, why, "the trend reads")
}

// The split-conformal quantile is the ceil((n+1) c)-th smallest score, and
// none where that is past n.
func TestConformalQuantile(t *testing.T) {
	s := []float64{0.5, 0.1, 0.4, 0.2, 0.3, 0.9, 0.7, 0.8, 0.6}
	q, ok := ConformalQuantile(s, 0.8)
	require.True(t, ok)
	assert.Equal(t, 0.8, q, "ceil(10 x 0.8) = 8th smallest")
	_, ok = ConformalQuantile(s[:3], 0.8)
	assert.False(t, ok, "ceil(4 x 0.8) = 4 > 3")
	_, ok = ConformalQuantile(nil, 0.8)
	assert.False(t, ok)
}

// A point's score is |ln(measured/v)|; a bound scores only the side it
// does not hold, and its band is open on the side it holds.
func TestEstimateScoreAndBounds(t *testing.T) {
	assert.InDelta(t, math.Log(2), EstimateScore(1, 2, ""), 1e-12)
	assert.InDelta(t, math.Log(2), EstimateScore(2, 1, ""), 1e-12)
	assert.Zero(t, EstimateScore(1, 2, AtLeast), "above a bound from below is held")
	assert.InDelta(t, math.Log(2), EstimateScore(2, 1, AtLeast), 1e-12)
	assert.Zero(t, EstimateScore(2, 1, AtMost))
	assert.InDelta(t, math.Log(2), EstimateScore(1, 2, AtMost), 1e-12)

	lo, hi := EstimateBounds(2, math.Log(2), "")
	assert.InDelta(t, 1, lo, 1e-12)
	assert.InDelta(t, 4, hi, 1e-12)
	_, hi = EstimateBounds(2, math.Log(2), AtLeast)
	assert.True(t, math.IsInf(hi, 1))
	lo, _ = EstimateBounds(2, math.Log(2), AtMost)
	assert.Zero(t, lo)
}

// A band is read from the widest calibrated cell naming one of the
// figure's axis values, else the pooled cell; a cell with too few clusters,
// or on an axis the figure does not know, is never read.
func TestEnvelope_EstimateBandTakesTheWidestCellOfTheClass(t *testing.T) {
	row := func(stat, axis, value string, q float64, clusters int) EstimateBandRow {
		return EstimateBandRow{Source: EstimateTrend, Family: EstimateTTFT, Statistic: stat, Axis: axis, Value: value, Q: q,
			Coverage: 0.8, Clusters: clusters, Figures: 40}
	}
	e := Envelope{EstimateBands: []EstimateBandRow{
		row("p90", AxisVP, "lb-never", 0.5, MinCalibrationClusters),
		row("p90", AxisPrefillPods, "multi", 0.3, MinCalibrationClusters),
		row("p90", AxisVP, "learned", 0.9, MinCalibrationClusters-1),
		row("", AxisRole, "pd", 0.25, MinCalibrationClusters),
		row("p90", "", "", 0.2, MinCalibrationClusters),
		row("", "", "", 0.1, MinCalibrationClusters),
	}}
	r, ok := e.EstimateBand(EstimateTrend, "", EstimateTTFT, "p90", map[string]string{AxisVP: "lb-never", AxisPrefillPods: "multi"})
	require.True(t, ok)
	assert.Equal(t, 0.5, r.Q, "the widest of its class's cells")
	r, _ = e.EstimateBand(EstimateTrend, "", EstimateTTFT, "p90", map[string]string{AxisVP: "learned"})
	assert.Equal(t, 0.2, r.Q, "too few clusters in its cell: the pooled statistic")
	r, _ = e.EstimateBand(EstimateTrend, "", EstimateTTFT, "mean", map[string]string{AxisRole: "pd"})
	assert.Equal(t, 0.25, r.Q, "its class over every statistic")
	r, _ = e.EstimateBand(EstimateTrend, "", EstimateTTFT, "mean", nil)
	assert.Equal(t, 0.1, r.Q, "no class: every statistic, pooled")
	_, ok = e.EstimateBand(EstimateBound, AtLeast, EstimateTTFT, "p90", nil)
	assert.False(t, ok, "no row for the source")
	_, ok = e.EstimateBand(EstimateTrend, "", EstimateTPOT, "p90", nil)
	assert.False(t, ok, "no row for the family")
}

// An estimate band row is refused where it names no known source, a side
// off a bound or none on one, another family, or no quantile.
func TestParseEnvelope_RefusesABadEstimateBand(t *testing.T) {
	for name, raw := range map[string]string{
		"source":            `{"rows":[],"estimateBands":[{"source":"guess","family":"ttft","logQuantile":0.1,"coverage":0.8,"figures":3}]}`,
		"side":              `{"rows":[],"estimateBands":[{"source":"trend","bound":"atLeast","family":"ttft","logQuantile":0.1,"coverage":0.8,"figures":3}]}`,
		"bound":             `{"rows":[],"estimateBands":[{"source":"bound","family":"ttft","logQuantile":0.1,"coverage":0.8,"figures":3}]}`,
		"family":            `{"rows":[],"estimateBands":[{"source":"trend","family":"itl","logQuantile":0.1,"coverage":0.8,"figures":3}]}`,
		"q":                 `{"rows":[],"estimateBands":[{"source":"trend","family":"ttft","logQuantile":-1,"coverage":0.8,"figures":3}]}`,
		"axis":              `{"rows":[],"estimateBands":[{"source":"trend","family":"ttft","axis":"V","logQuantile":0.1,"coverage":0.8,"figures":3}]}`,
		"near-knee at most": `{"rows":[],"estimateBands":[{"source":"model-near-knee","bound":"atMost","family":"ttft","logQuantile":0.1,"coverage":0.8,"figures":3}]}`,
	} {
		_, err := ParseEnvelope([]byte(raw))
		assert.Error(t, err, name)
	}
	_, err := ParseEnvelope([]byte(`{"rows":[],"estimateBands":[{"source":"bound","bound":"atLeast","family":"tpot","logQuantile":0.1,"coverage":0.8,"clusters":5,"figures":3}]}`))
	assert.NoError(t, err)
}

// StatisticName names the mean and a percentile as the bands do.
func TestStatisticName(t *testing.T) {
	assert.Equal(t, "mean", StatisticName(0))
	assert.Equal(t, "p50", StatisticName(0.5))
	assert.Equal(t, "p90", StatisticName(0.9))
	assert.Equal(t, "p95", StatisticName(0.95))
}

// The shipped envelope carries the bands the held-out calibration computed
// (release-tools bands/prereg.md): a P/D TTFT trend at p90 reads a row, and
// every row rests on MinCalibrationClusters clusters or is marked wide, at
// the nominal coverage, with the coverage its cell reached held out where a
// fold scored it.
func TestEnvelope_TheShippedEstimateBands(t *testing.T) {
	e := DefaultEnvelope()
	require.NotEmpty(t, e.EstimateBands)
	r, ok := e.EstimateBand(EstimateTrend, "", EstimateTTFT, "p90", map[string]string{AxisRole: "pd"})
	require.True(t, ok)
	assert.Positive(t, r.Q)
	for _, r := range e.EstimateBands {
		assert.True(t, r.Clusters >= MinCalibrationClusters || r.Wide, "%+v", r)
		assert.InDelta(t, EstimateCoverage, r.Coverage, 1e-12)
		if r.Source == EstimateModel {
			assert.Positive(t, r.HeldOutCoverage, "%+v", r)
		}
	}
}

// The shipped bands were calibrated on P/D and aggregated recordings, and
// say so; a role cell names one of them.
func TestEnvelope_TheShippedEstimateBandsNameTheirRoles(t *testing.T) {
	e := DefaultEnvelope()
	assert.Equal(t, []string{"agg", "pd"}, e.EstimateBandRoles)
	for _, r := range e.EstimateBands {
		if r.Axis == AxisRole {
			assert.Contains(t, e.EstimateBandRoles, r.Value, "a role cell of a role the bands do not name")
		}
	}
}

// A band is too wide to plan on past a factor of EstimateWideFactor, and a
// row on only MinCalibrationClusters clusters was never tested held out.
func TestEstimateBandWide_AndHeldOutTested(t *testing.T) {
	assert.False(t, EstimateBandWide(math.Log(EstimateWideFactor)), "at the factor itself: not too wide")
	assert.True(t, EstimateBandWide(math.Log(EstimateWideFactor)+1e-9))
	assert.False(t, EstimateBandWide(0))
	assert.False(t, EstimateBandRow{Clusters: MinCalibrationClusters}.HeldOutTested())
	assert.True(t, EstimateBandRow{Clusters: MinCalibrationClusters + 1}.HeldOutTested())
}

// The trend inverted at a latency target is the load it reads the target
// at: a point inside the measured load, at least the highest load where
// the trend still meets the target there, at most the lowest where it
// misses it there, and no load where the lowest is 0 and missed.
func TestTrend_LoadAtInvertsTheTrend(t *testing.T) {
	tr, _, ok := FitTrend([]TrendPoint{{1, 1}, {2, 2}, {3, 3}})
	require.True(t, ok)
	x, src, side, _, ok := tr.LoadAt(2.5)
	require.True(t, ok)
	assert.InDelta(t, 2.5, x, 1e-12)
	assert.Equal(t, EstimateTrend, src)
	assert.Empty(t, side)

	x, src, side, why, ok := tr.LoadAt(10)
	require.True(t, ok)
	assert.InDelta(t, 3, x, 1e-12, "the highest load measured, not extrapolated")
	assert.Equal(t, EstimateBound, src)
	assert.Equal(t, AtLeast, side)
	assert.Contains(t, why, "meets 10 s at the highest load measured")

	x, _, side, _, ok = tr.LoadAt(0.5)
	require.True(t, ok)
	assert.InDelta(t, 1, x, 1e-12)
	assert.Equal(t, AtMost, side)

	flat, _, ok := FitTrend([]TrendPoint{{2, 0.01}, {2, 0.03}})
	require.True(t, ok)
	x, _, side, _, ok = flat.LoadAt(0.05)
	require.True(t, ok, "a flat trend under the target meets it at the load measured")
	assert.Equal(t, AtLeast, side)
	assert.InDelta(t, 2, x, 1e-12)

	fromZero, _, ok := FitTrend([]TrendPoint{{0, 5}, {1, 6}})
	require.True(t, ok)
	_, _, _, why, ok = fromZero.LoadAt(1)
	assert.False(t, ok, "missed at a load of 0: no load meets it")
	assert.Contains(t, why, "misses 1 s at every load measured")
	_, _, _, _, ok = tr.LoadAt(0)
	assert.False(t, ok, "no target")
}

// A latency band carried through the line to the load: the loads at which
// the line reads the target over and times the band's factor, the wider
// side taken; a line that does not rise, or a low side that reaches no
// load, holds the band at EstimateLoadFactorCap.
func TestTrend_LoadQuantileCarriesTheBandThroughTheLine(t *testing.T) {
	q := math.Log(1.2)
	through0, _, ok := FitTrend([]TrendPoint{{1, 1}, {2, 2}, {3, 3}})
	require.True(t, ok)
	assert.InDelta(t, q, through0.LoadQuantile(2.5, 2.5, q, ""), 1e-9, "through the origin the load's band is the latency's")

	// y = 1 + x: the target 3 is read at 2; 3/1.2 at 1.5 and 3*1.2 at 2.6.
	offset, _, ok := FitTrend([]TrendPoint{{1, 2}, {2, 3}, {3, 4}})
	require.True(t, ok)
	assert.InDelta(t, math.Log(2/1.5), offset.LoadQuantile(2, 3, q, ""), 1e-9, "the wider side, the low one")

	capQ := math.Log(EstimateLoadFactorCap)
	flat, _, ok := FitTrend([]TrendPoint{{2, 0.01}, {2, 0.03}})
	require.True(t, ok)
	assert.InDelta(t, capQ, flat.LoadQuantile(2, 0.05, q, ""), 1e-12, "a flat line moves no load")
	assert.InDelta(t, capQ, offset.LoadQuantile(0.2, 1.2, q, ""), 1e-12, "1.2/1.2 is read at no load above 0")
	assert.True(t, EstimateBandWide(capQ))
}

// A bound's band reaches only its own side, and a looser target never
// widens it: at least the highest load measured where the edge meets the
// target, the low side alone, none once the edge clears the target by more
// than the band; at most the lowest, the high side alone.
func TestTrend_LoadQuantileOfABoundNeverWidensAsTheTargetLoosens(t *testing.T) {
	q := math.Log(1.2)
	// y = 0.005 + 0.001x, measured at x = 1..4: line(4) = 0.009.
	tr, _, ok := FitTrend([]TrendPoint{{1, 0.006}, {2, 0.007}, {3, 0.008}, {4, 0.009}})
	require.True(t, ok)
	prev := math.Inf(1)
	for _, y := range []float64{0.0091, 0.0095, 0.01, 0.0108, 0.011, 0.02, 0.05} {
		x, _, side, _, ok := tr.LoadAt(y)
		require.True(t, ok)
		require.Equal(t, AtLeast, side, "target %v", y)
		got := tr.LoadQuantile(x, y, q, side)
		assert.LessOrEqual(t, got, prev+1e-12, "target %v: the band widened as the target loosened", y)
		prev = got
	}
	assert.InDelta(t, 0, prev, 1e-12, "a target the edge clears by more than the band: no spread")
	// At 0.01 the low side reads 0.01/1.2 at 3.333: the band is 4/3.333.
	assert.InDelta(t, math.Log(4/(0.01/1.2/0.001-5)), tr.LoadQuantile(4, 0.01, q, AtLeast), 1e-9)

	// At most the lowest load: 0.0055 is missed at x = 1 (0.006); the high
	// side reads 0.0066 at 1.6.
	x, _, side, _, ok := tr.LoadAt(0.0055)
	require.True(t, ok)
	require.Equal(t, AtMost, side)
	assert.InDelta(t, math.Log(1.6), tr.LoadQuantile(x, 0.0055, q, side), 1e-9, "the high side alone")
	// 0.004 is missed at x = 1 even at the band's low edge (0.006/1.2 = 0.005).
	assert.InDelta(t, 0, tr.LoadQuantile(1, 0.004, q, AtMost), 1e-12)

	flat, _, ok := FitTrend([]TrendPoint{{2, 0.01}, {2, 0.03}})
	require.True(t, ok)
	assert.InDelta(t, 0, flat.LoadQuantile(2, 0.05, q, AtLeast), 1e-12, "a flat line under the target by more than the band: no spread")
	assert.InDelta(t, math.Log(EstimateLoadFactorCap), flat.LoadQuantile(2, 0.022, q, AtLeast), 1e-12, "a flat line moves no load")
	nan := Trend{Intercept: math.NaN(), Slope: math.NaN(), Lo: 1, Hi: 2}
	assert.InDelta(t, math.Log(EstimateLoadFactorCap), nan.LoadQuantile(2, 0.01, q, ""), 1e-12)
	_, _, _, _, ok = nan.LoadAt(0.01)
	assert.False(t, ok, "a NaN line reads no load")

	capQ := math.Log(EstimateLoadFactorCap)
	assert.InDelta(t, capQ, tr.LoadQuantile(4, 0.01, math.NaN(), AtLeast), 1e-12, "a NaN band")
	assert.InDelta(t, capQ, tr.LoadQuantile(4, 0.01, -1, AtLeast), 1e-12, "a negative band")
	// The low side clamps at the cap: at 0.01 s and a band of 0.01/0.005001
	// the low end is 0.001 per pod, x/lo 4000, held at the cap.
	assert.InDelta(t, capQ, tr.LoadQuantile(4, 0.01, math.Log(0.01/0.005001), AtLeast), 1e-12)
	// A falling trend that meets the target at the highest load measured:
	// at least that load.
	fall, _, ok := FitTrend([]TrendPoint{{1, 0.01}, {2, 0.009}, {3, 0.008}})
	require.True(t, ok)
	x, _, side, _, ok = fall.LoadAt(0.008)
	require.True(t, ok)
	assert.Equal(t, AtLeast, side)
	assert.InDelta(t, 3, x, 1e-9)
}
