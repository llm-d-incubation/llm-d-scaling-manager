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
	// EstimateITLBand is a TPOT the planner priced on one ITL line, its
	// bootstrap band (BootstrapLines, BandAnswer) widened at each edge by
	// e^q (CalibrateITLBand; saturation.SwitchITLBandConformal, issue
	// llm-d-incubation/llm-d-scaling-manager#558). Its rows name a class Cell
	// of the class table's axes, not an Axis.
	EstimateITLBand EstimateSource = "itl-band"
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
// with fewer pools wider, is not calibrated, or is read marked wide
// (EstimateBandRow.Wide).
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

// TrendAtLeastWords ends the reason of a trend read past its highest
// measured load (Trend.At): the line there, a bound from below.
const TrendAtLeastWords = "at least the trend there"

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
		why = fmt.Sprintf("load %.3g per pod is past the highest measured, %.3g: "+TrendAtLeastWords, x, t.Hi)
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

// EstimateLoadFactorCap is the band factor a load read off a trend at a
// latency target (Trend.LoadAt) is held at where a side of the latency
// band carried through the line reaches no load (Trend.LoadQuantile): past
// EstimateWideFactor, so the band reads as too wide to plan on, never as a
// figure to plan on.
const EstimateLoadFactorCap = 1000.0

// LoadAt is the load per pod at which the trend reads latency y: the trend
// inverted, the estimate of a limit (a rate at a latency target) where the
// model refused it. Inside the measured range it is the line's
// (EstimateTrend); where the trend still meets y at the highest load
// measured, at least that load (EstimateBound, AtLeast); where it misses y
// at the lowest, at most that load (AtMost). ok is false, with why, where y
// is not a latency above 0 or no load above 0 is left.
func (t Trend) LoadAt(y float64) (x float64, src EstimateSource, side BoundSide, why string, ok bool) {
	if !(y > 0) || math.IsInf(y, 0) {
		return 0, "", "", fmt.Sprintf("a latency target of %.3g s", y), false
	}
	switch {
	case t.line(t.Hi) <= y:
		x, src, side = t.Hi, EstimateBound, AtLeast
		why = fmt.Sprintf("the trend meets %.3g s at the highest load measured, %.3g per pod: at least that load", y, t.Hi)
	case t.line(t.Lo) > y:
		x, src, side = t.Lo, EstimateBound, AtMost
		why = fmt.Sprintf("the trend misses %.3g s at the lowest load measured, %.3g per pod: at most that load", y, t.Lo)
	default:
		// line(Lo) <= y < line(Hi): the line rises, so Slope > 0.
		x, src = (y-t.Intercept)/t.Slope, EstimateTrend
	}
	if !(x > 0) || math.IsInf(x, 0) {
		return 0, "", "", fmt.Sprintf("the trend misses %.3g s at every load measured, down to %.3g per pod", y, t.Lo), false
	}
	return x, src, side, why, true
}

// LoadQuantile is the log quantile of the band of a load x read at latency
// target y (LoadAt, whose side is side), from a latency band of log
// quantile q: the latency band carried through the line to the load. Its
// low side is the load at which the line reads y/e^q (the latency may be
// e^q higher than the line, so the target is met only up to there), its
// high side the load at which it reads y*e^q. A point takes the wider side,
// so its band is two-sided and holds both. A bound takes only the side it
// reaches: at least x (the target met at the highest load measured) its low
// side, at most x (missed at the lowest) its high side, so a target the
// edge clears by more than the band reads as a bound with no spread, never
// as a wider band the looser the target. A side the line already clears at
// x is none. Where a side reaches no load (the line does not rise, or reads
// y/e^q at no load above 0) the band is held at EstimateLoadFactorCap.
func (t Trend) LoadQuantile(x, y, q float64, side BoundSide) float64 {
	capQ := math.Log(EstimateLoadFactorCap)
	if !(x > 0) || !(y > 0) || !(q >= 0) || math.IsInf(q, 0) {
		return capQ
	}
	low := func() float64 {
		yl := y * math.Exp(-q)
		if t.line(x) <= yl {
			return 0
		}
		if !(t.Slope > 0) {
			return capQ
		}
		lo := (yl - t.Intercept) / t.Slope
		if !(lo > 0) {
			return capQ
		}
		return min(capQ, max(math.Log(x/lo), 0))
	}
	high := func() float64 {
		yh := y * math.Exp(q)
		if t.line(x) >= yh {
			return 0
		}
		if !(t.Slope > 0) {
			return capQ
		}
		return min(capQ, max(math.Log((yh-t.Intercept)/t.Slope/x), 0))
	}
	switch side {
	case AtLeast:
		return low()
	case AtMost:
		return high()
	}
	return max(low(), high())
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
// ("mean", "p90", "p95"; "" pools them) and class (one Value of one Axis,
// or a Cell of the class table's axes, ParseClassCell; neither pools every
// class), over Clusters recording clusters and Figures figures.
// HeldOutCoverage is the coverage the row reached on held-out recordings
// when it was calibrated, 0 where none was scored. Wide marks a row of
// fewer than MinCalibrationClusters clusters: EstimateBand reads it all the
// same, and its band says it is wide (as the decode fallback band of a class
// of few clusters, FallbackBand.Wide).
type EstimateBandRow struct {
	Source          EstimateSource `json:"source"`
	Bound           BoundSide      `json:"bound,omitempty"`
	Family          string         `json:"family"`
	Statistic       string         `json:"statistic,omitempty"`
	Axis            string         `json:"axis,omitempty"`
	Value           string         `json:"value,omitempty"`
	Cell            string         `json:"cell,omitempty"`
	Q               float64        `json:"logQuantile"`
	Coverage        float64        `json:"coverage"`
	Clusters        int            `json:"clusters"`
	Figures         int            `json:"figures"`
	HeldOutCoverage float64        `json:"heldOutCoverage,omitempty"`
	Wide            bool           `json:"wide,omitempty"`
}

// Pooled says the row pools every class: it names no axis and no cell.
func (r EstimateBandRow) Pooled() bool { return r.Axis == "" && r.Cell == "" }

// holds says a figure of class is in the row's class: its axis value, or
// every term of its cell. A pooled row holds no class (EstimateBand reads
// it last).
func (r EstimateBandRow) holds(class map[string]string) bool {
	if r.Cell != "" {
		cell, err := ParseClassCell(r.Cell)
		return err == nil && cell.Matches(ModelClass(class))
	}
	return r.Axis != "" && class[r.Axis] == r.Value
}

// HeldOutTested says the row's quantile was tested on held-out recordings:
// it names the coverage a held-out scoring reached (HeldOutCoverage), or it
// has more than MinCalibrationClusters clusters. A row of exactly
// MinCalibrationClusters with no held-out coverage was calibrated under the
// rule that a leave-one-cluster-out fold needs that many to calibrate, so
// no fold ever scored a band of its own quantile.
func (r EstimateBandRow) HeldOutTested() bool {
	return r.HeldOutCoverage > 0 || r.Clusters > MinCalibrationClusters
}

// readable says EstimateBand may read the row: it has MinCalibrationClusters
// clusters, or fewer and is marked Wide.
func (r EstimateBandRow) readable() bool {
	return r.Clusters >= MinCalibrationClusters || r.Wide
}

// The calibrations an estimate's band names (EstimateBandRow.Calibration).
const (
	// EstimateCalibratedClass is a band calibrated on held-out figures of
	// the figure's own statistic and topology.
	EstimateCalibratedClass = "class"
	// EstimateCalibratedPooled is one calibrated on a pool wider than the
	// figure's class: its class had too few recording clusters
	// (MinCalibrationClusters).
	EstimateCalibratedPooled = "pooled"
	// EstimateCalibratedOwnFit is a trend's band from the trend's own steps,
	// each left out in turn: no calibration covers it, and the steps are of
	// one recording, so it may hold less than it says.
	EstimateCalibratedOwnFit = "own-fit"
	// EstimateCalibratedUntested is a band calibrated on a cell of exactly
	// MinCalibrationClusters clusters: it meets the rule, but no
	// leave-one-cluster-out fold had enough clusters to calibrate it, so
	// its coverage was never tested on held-out recordings (HeldOutTested).
	EstimateCalibratedUntested = "untested"
)

// Calibration is what the row calibrates a figure of statistic stat on: a
// cell no held-out fold tested (EstimateCalibratedUntested), a cell of its
// class (an axis value or a class cell) at its statistic
// (EstimateCalibratedClass), or a pool (EstimateCalibratedPooled).
func (r EstimateBandRow) Calibration(stat string) string {
	if !r.HeldOutTested() {
		return EstimateCalibratedUntested
	}
	if !r.Pooled() && r.Statistic == stat {
		return EstimateCalibratedClass
	}
	return EstimateCalibratedPooled
}

// EstimateClass is the class axes a figure's band is read by
// (EstimateBand), with the class matrix's values: the serving role
// (AxisRole, "pd" or "agg"); on a P/D fleet, how V_P was learned (AxisVP,
// vp, left out where empty) and the prefill pods (AxisPrefillPods, "single"
// or "multi", left out with none).
func EstimateClass(pd bool, vp string, prefill int) map[string]string {
	c := map[string]string{AxisRole: "agg"}
	if !pd {
		return c
	}
	c[AxisRole] = "pd"
	if vp != "" {
		c[AxisVP] = vp
	}
	switch {
	case prefill == 1:
		c[AxisPrefillPods] = "single"
	case prefill > 1:
		c[AxisPrefillPods] = "multi"
	}
	return c
}

// EstimateBand is the calibrated cell an estimate's band is read from,
// for a figure whose class holds a value for some axes: of the cells with
// MinCalibrationClusters (or fewer, marked Wide: EstimateBandRow.Wide),
// the widest that names one of the figure's axis
// values (or whose class cell holds the figure, EstimateBandRow.Cell), at
// its statistic, then over every statistic; else the pooled cell at its
// statistic, then over every statistic. ok is false where none is
// calibrated.
func (e Envelope) EstimateBand(src EstimateSource, side BoundSide, family, statistic string, class map[string]string) (EstimateBandRow, bool) {
	pick := func(stat string, classed bool) (EstimateBandRow, bool) {
		var best EstimateBandRow
		found := false
		for _, r := range e.EstimateBands {
			if r.Source != src || r.Bound != side || r.Family != family || r.Statistic != stat || !r.readable() {
				continue
			}
			// ParseEnvelope refuses an axis row with no value, so an axis
			// the figure does not hold never matches.
			if classed && !r.holds(class) || !classed && !r.Pooled() {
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
