package whatif

import (
	"fmt"
	"math"
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// EstimateSource names what a latency estimate was read from, strongest
// first: the planner's own model, the source's measured trend inside the
// load it was measured at, or that trend at the edge of its range, read as
// a bound past it (slo.SwitchLatencyEstimates).
type EstimateSource string

// The sources, in the order an estimate tries them.
const (
	// EstimateModel is the planner's own figure: the model priced it.
	EstimateModel EstimateSource = "model"
	// EstimateTrend is the source's measured latency against its load per
	// pod, a least-squares line (FitTrend), read inside the measured range.
	EstimateTrend EstimateSource = "trend"
	// EstimateBound is the trend read at the nearer edge of the measured
	// range, past it: a bound (BoundSide), resting only on latency not
	// falling as load per pod rises.
	EstimateBound EstimateSource = "bound"
	// EstimateNearKnee is the planner's own TTFT priced at NearKneeShare
	// of its knee or more, where its queue term on a knee placed from a
	// short or transient fit is not reliable: the value with its own wider
	// band, else a bound from below at the figure's no-queue floor.
	EstimateNearKnee EstimateSource = "model-near-knee"
)

// NearKneeShare is the share of its knee from which a TTFT the planner's
// own model priced is an EstimateNearKnee: at or past it, the model's
// figure on lab recordings read 3 to 7 times its no-queue floor against 2
// to 3 times measured (the TTFT decomposition's development reading, the
// lab staircases).
const NearKneeShare = 0.85

// BoundSide is the side a bound holds.
type BoundSide string

// The sides of a bound.
const (
	// AtLeast is a bound from below: the asked load per pod is above the
	// highest one measured.
	AtLeast BoundSide = "atLeast"
	// AtMost is a bound from above: the asked load per pod is below the
	// lowest one measured.
	AtMost BoundSide = "atMost"
)

// The latency families an estimate is for.
const (
	EstimateTTFT = "ttft"
	EstimateTPOT = "tpot"
)

// EstimateCoverage is the nominal coverage of an estimate's band: the share
// of held-out measured figures it is calibrated to hold.
const EstimateCoverage = 0.8

// MinCalibrationClusters is the fewest recording clusters a band is
// calibrated on (issue llm-d-incubation/llm-d-scaling-manager#558): a cell
// with fewer pools wider, or is not calibrated.
const MinCalibrationClusters = 5

// EstimateWideFactor is the band factor (e^q, EstimateBounds) past which a
// band is too wide to plan on: a display rule, stated before the next lab
// data (the A2R pre-registration's Amendment 3), not chosen from a
// residual. It moves no band and no value; the page names such a band as
// too wide in place of a "±".
const EstimateWideFactor = 3.0

// EstimateBandWide says a band of log quantile q is too wide to plan on: its
// factor e^q exceeds EstimateWideFactor.
func EstimateBandWide(q float64) bool { return math.Exp(q) > EstimateWideFactor }

// TrendPoint is one measured step of a source: X its load per pod (rate
// over the pods of the role that sets the latency), Y the latency measured.
type TrendPoint struct {
	X, Y float64
}

// Trend is a least-squares line of measured latency on load per pod, and
// the range of loads it was fitted over: class-matrix BL-lin's lin_predict.
type Trend struct {
	Intercept, Slope float64
	// Lo and Hi are the lowest and the highest load per pod fitted.
	Lo, Hi float64
	// Points is the steps fitted.
	Points int
	// own is each step's leave-one-out score against the line fitted
	// without it (EstimateScore, a point): the line's own residuals, the
	// band of a trend no calibration covers.
	own []float64
}

// FitTrend fits the line through ps: a least-squares line, or the mean
// with one load level. Points whose load is not finite and at least 0, or
// whose latency is not finite and above 0, are left out. ok is false, with
// why in words, with fewer than 2 points.
func FitTrend(ps []TrendPoint) (t Trend, why string, ok bool) {
	pts := make([]TrendPoint, 0, len(ps))
	for _, p := range ps {
		if p.X >= 0 && !math.IsInf(p.X, 0) && p.Y > 0 && !math.IsInf(p.Y, 0) {
			pts = append(pts, p)
		}
	}
	if len(pts) < 2 {
		return Trend{}, fmt.Sprintf("%d measured step(s) to fit a trend on, it needs 2", len(pts)), false
	}
	t = lineOf(pts)
	t.Points = len(pts)
	t.Lo, t.Hi = pts[0].X, pts[0].X
	for _, p := range pts {
		t.Lo, t.Hi = min(t.Lo, p.X), max(t.Hi, p.X)
	}
	if len(pts) > 2 {
		rest := make([]TrendPoint, 0, len(pts)-1)
		for i, p := range pts {
			rest = append(rest[:0], pts[:i]...)
			rest = append(rest, pts[i+1:]...)
			if v := lineOf(rest).line(p.X); v > 0 {
				t.own = append(t.own, EstimateScore(v, p.Y, ""))
			}
		}
	}
	return t, "", true
}

// lineOf is the least-squares line through pts (prefill.OLS), the mean
// where the load does not vary.
func lineOf(pts []TrendPoint) Trend {
	xs, ys := make([]float64, len(pts)), make([]float64, len(pts))
	for i, p := range pts {
		xs[i], ys[i] = p.X, p.Y
	}
	a, b := prefill.OLS(xs, ys)
	if math.IsNaN(a) || math.IsNaN(b) {
		var m float64
		for _, y := range ys {
			m += y
		}
		return Trend{Intercept: m / float64(len(ys))}
	}
	return Trend{Intercept: a, Slope: b}
}

// line is the line's value at x.
func (t Trend) line(x float64) float64 { return t.Intercept + t.Slope*x }

// At is the trend's estimate at load per pod x: the line inside the
// measured range (EstimateTrend), and past it the line at the nearer edge,
// a bound (EstimateBound, AtLeast above, AtMost below). ok is false, with
// why, where the line reads at or below 0 there.
func (t Trend) At(x float64) (v float64, src EstimateSource, side BoundSide, why string, ok bool) {
	at := x
	src = EstimateTrend
	switch {
	case x > t.Hi:
		at, src, side = t.Hi, EstimateBound, AtLeast
		why = fmt.Sprintf("load %.3g per pod is past the highest measured, %.3g: at least the trend there", x, t.Hi)
	case x < t.Lo:
		at, src, side = t.Lo, EstimateBound, AtMost
		why = fmt.Sprintf("load %.3g per pod is below the lowest measured, %.3g: at most the trend there", x, t.Lo)
	}
	v = t.line(at)
	if !(v > 0) || math.IsInf(v, 0) {
		return 0, "", "", fmt.Sprintf("the trend reads %.3g at load %.3g per pod", v, at), false
	}
	return v, src, side, why, true
}

// OwnQuantile is the conformal quantile of the line's own leave-one-out
// scores (ConformalQuantile at EstimateCoverage): the band of a trend no
// calibration covers. ok is false with too few steps for it.
func (t Trend) OwnQuantile() (float64, bool) {
	return ConformalQuantile(t.own, EstimateCoverage)
}

// EstimateScore is how far measured lies outside an estimate v, in log
// units: for a point (no side) |ln(measured/v)|; for a bound only the
// side it does not hold, max(0, ln(v/measured)) at least and max(0,
// ln(measured/v)) at most.
func EstimateScore(v, measured float64, side BoundSide) float64 {
	r := math.Log(measured / v)
	switch side {
	case AtLeast:
		return max(0, -r)
	case AtMost:
		return max(0, r)
	}
	return math.Abs(r)
}

// ConformalQuantile is split conformal's quantile of scores at coverage:
// the ceil((n+1) coverage)-th smallest. ok is false where that is past the
// n scores held.
func ConformalQuantile(scores []float64, coverage float64) (float64, bool) {
	n := len(scores)
	k := int(math.Ceil(float64(n+1) * coverage))
	if n == 0 || k > n || k < 1 {
		return 0, false
	}
	s := slices.Clone(scores)
	slices.Sort(s)
	return s[k-1], true
}

// EstimateBounds is the band of an estimate v at log quantile q: [v e^-q,
// v e^q] for a point, [v e^-q, open) at least (hi +Inf) and (0, v e^q] at
// most (lo 0).
func EstimateBounds(v, q float64, side BoundSide) (lo, hi float64) {
	lo, hi = v*math.Exp(-q), v*math.Exp(q)
	switch side {
	case AtLeast:
		hi = math.Inf(1)
	case AtMost:
		lo = 0
	}
	return lo, hi
}

// The class axes an estimate's band is calibrated by, as the class matrix
// names them (one value of one axis a cell), that the planner reads off a
// figure: the serving role, how V_P was learned, and the prefill pods.
const (
	// AxisRole is "pd" or "agg".
	AxisRole = "R"
	// AxisVP is "learned" (priced without VPLowerBound), "lb-queued"
	// (priced with it) or "lb-never" (refused with it).
	AxisVP = "V"
	// AxisPrefillPods is "single" (one prefill pod) or "multi".
	AxisPrefillPods = "N"
)

// EstimateBandRow is one calibrated cell of the estimates' bands: the
// conformal quantile Q (log units) of held-out scores at Coverage, for one
// source (and bound side), latency family ("ttft" or "tpot"), statistic
// ("mean", "p90", "p95"; "" pools them) and class (one Value of one Axis;
// no axis pools every class), over Clusters recording clusters and Figures
// figures.
type EstimateBandRow struct {
	Source    EstimateSource `json:"source"`
	Bound     BoundSide      `json:"bound,omitempty"`
	Family    string         `json:"family"`
	Statistic string         `json:"statistic,omitempty"`
	Axis      string         `json:"axis,omitempty"`
	Value     string         `json:"value,omitempty"`
	Q         float64        `json:"logQuantile"`
	Coverage  float64        `json:"coverage"`
	Clusters  int            `json:"clusters"`
	Figures   int            `json:"figures"`
}

// HeldOutTested says the row's quantile was tested on held-out recordings:
// a leave-one-cluster-out fold of a cell with MinCalibrationClusters holds
// one fewer, too few to calibrate it, so no fold ever scored a band of its
// own quantile. A row with more clusters was.
func (r EstimateBandRow) HeldOutTested() bool { return r.Clusters > MinCalibrationClusters }

// EstimateBand is the calibrated cell an estimate's band is read from,
// for a figure whose class holds a value for some axes: of the cells with
// MinCalibrationClusters, the widest that names one of the figure's axis
// values, at its statistic, then over every statistic; else the pooled
// cell at its statistic, then over every statistic. ok is false where none
// is calibrated.
func (e Envelope) EstimateBand(src EstimateSource, side BoundSide, family, statistic string, class map[string]string) (EstimateBandRow, bool) {
	pick := func(stat string, classed bool) (EstimateBandRow, bool) {
		var best EstimateBandRow
		found := false
		for _, r := range e.EstimateBands {
			if r.Source != src || r.Bound != side || r.Family != family || r.Statistic != stat || r.Clusters < MinCalibrationClusters {
				continue
			}
			// ParseEnvelope refuses an axis row with no value, so an axis
			// the figure does not hold never matches.
			if classed && (r.Axis == "" || class[r.Axis] != r.Value) || !classed && r.Axis != "" {
				continue
			}
			if !found || r.Q > best.Q {
				best, found = r, true
			}
		}
		return best, found
	}
	for _, k := range []struct {
		stat    string
		classed bool
	}{{statistic, true}, {"", true}, {statistic, false}, {"", false}} {
		if r, ok := pick(k.stat, k.classed); ok {
			return r, true
		}
	}
	return EstimateBandRow{}, false
}

// StatisticName is a percentile as the estimates' bands name it: "mean"
// for 0, else "p" and the percent.
func StatisticName(q float64) string {
	if q == 0 {
		return "mean"
	}
	return fmt.Sprintf("p%g", math.Round(q*1000)/10)
}
