package whatifapi

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// EstimateNone is an estimate's source where no source could read one: it
// carries no value, only why each refused.
const EstimateNone = "none"

// The calibrations an estimate's band names (EstimateBand.Calibration).
const (
	// EstimateCalibratedClass is a band calibrated on held-out figures of
	// the figure's own statistic and topology.
	EstimateCalibratedClass = "class"
	// EstimateCalibratedPooled is one calibrated on a pool wider than the
	// figure's class: its class had too few recording clusters
	// (whatif.MinCalibrationClusters).
	EstimateCalibratedPooled = "pooled"
	// EstimateCalibratedOwnFit is a trend's band from the trend's own steps,
	// each left out in turn: no calibration covers it, and the steps are of
	// one recording, so it may hold less than it says.
	EstimateCalibratedOwnFit = "own-fit"
	// EstimateCalibratedUntested is a band calibrated on a cell of exactly
	// whatif.MinCalibrationClusters clusters: it meets the rule, but no
	// leave-one-cluster-out fold had enough clusters to calibrate it, so
	// its coverage was never tested on held-out recordings
	// (whatif.EstimateBandRow.HeldOutTested).
	EstimateCalibratedUntested = "untested"
)

// trendKey is one trend: a latency family (whatif.EstimateTTFT,
// EstimateTPOT) at one statistic of backtestStats.
type trendKey struct {
	family string
	q      float64
}

// trendSet is a source's measured trends (whatif.FitTrend), by family and
// statistic, fitted on its own steps, or why each was not; pd says the
// fleet is P/D, which sets the role a TTFT's load is per pod of.
type trendSet struct {
	trends map[trendKey]whatif.Trend
	why    map[trendKey]string
	pd     bool
}

// trendsOf is the trends of e's cycles idx, laid out in steps as a
// backtest's test (layoutOf) and excluded as its steps are (excludedOf),
// each judged step's measured statistic (measuredOf, from source) against
// its load per pod (loadPerPod). A statistic is read only where it is
// comparable, finite, and over as many requests as a backtest scores
// (minRequestsFor).
func trendsOf(e *inputsEntry, idx []int, step, settle time.Duration, source string, pd bool) *trendSet {
	ts := &trendSet{trends: map[trendKey]whatif.Trend{}, why: map[trendKey]string{}, pd: pd}
	keys := make([]trendKey, 0, 2*len(backtestStats))
	for _, family := range []string{whatif.EstimateTTFT, whatif.EstimateTPOT} {
		for _, q := range backtestStats {
			keys = append(keys, trendKey{family, q})
		}
	}
	idx = slices.Clone(idx)
	if len(idx) == 0 || len(e.latency) != len(e.series) {
		for _, k := range keys {
			ts.why[k] = "the source carries no measured latency to read a trend from"
		}
		return ts
	}
	slices.SortStableFunc(idx, func(a, b int) int { return e.series[a].At.Compare(e.series[b].At) })
	points := map[trendKey][]whatif.TrendPoint{}
	steps, changes, first := layoutOf(e, idx, step, 0, source)
	for _, st := range steps {
		if st.anchor < 0 || len(st.window) == 0 {
			continue
		}
		in := stepInputsOf(seriesAt(e.series, st.window), 0)
		if !(in.rate > 0) {
			continue
		}
		if why, _ := excludedOf(e, in, st, changes, first, settle, pd); why != "" {
			continue
		}
		m := measuredOf(e.latency[st.anchor], source, st.windowSeconds, pd)
		for i, q := range backtestStats {
			add := func(family string, v *float64, why string, requests float64) {
				x, ok := loadPerPod(family, pd, in.rate, in.prefill, in.decode)
				if !ok || v == nil || math.IsInf(*v, 0) || why != "" || requests < minRequestsFor(q) {
					return
				}
				k := trendKey{family, q}
				points[k] = append(points[k], whatif.TrendPoint{X: x, Y: *v})
			}
			add(whatif.EstimateTTFT, m.ttft[i], m.ttftWhy[i], m.requests)
			add(whatif.EstimateTPOT, m.tpot[i], m.tpotWhy[i], m.tpotRequests)
		}
	}
	for _, k := range keys {
		t, why, ok := whatif.FitTrend(points[k])
		if ok {
			ts.trends[k] = t
		} else {
			ts.why[k] = why
		}
	}
	return ts
}

// loadPerPod is a step's load per pod for a latency family: a P/D TTFT's
// over its prefill pods, any other over its decode pods (an aggregated
// pod serves both roles). ok is false with no pod of that role.
func loadPerPod(family string, pd bool, rate float64, prefill, decode int) (float64, bool) {
	pods := decode
	if family == whatif.EstimateTTFT && pd {
		pods = prefill
	}
	if pods <= 0 || !(rate >= 0) {
		return 0, false
	}
	return rate / float64(pods), true
}

// attach sets every latency figure of the backtest step s its estimate.
func (ts *trendSet) attach(s *BacktestStep) {
	for i := range s.TTFT {
		q, _ := parseStatistic("", s.TTFT[i].Statistic)
		x, ok := loadPerPod(whatif.EstimateTTFT, ts.pd, s.Rate, s.Prefill, s.Decode)
		s.TTFT[i].Predicted.Estimate = ts.estimate(s.TTFT[i].Predicted, whatif.EstimateTTFT, q, x, ok, s.Prefill, shareOrZero(s.KneeShare))
	}
	for i := range s.TPOT {
		q, _ := parseStatistic("", s.TPOT[i].Statistic)
		x, ok := loadPerPod(whatif.EstimateTPOT, ts.pd, s.Rate, s.Prefill, s.Decode)
		s.TPOT[i].Predicted.Estimate = ts.estimate(s.TPOT[i].Predicted, whatif.EstimateTPOT, q, x, ok, s.Prefill, 0)
	}
}

// attachReport sets every TTFT and TPOT figure of the report r's tables
// (each row's TTFT statistics, TPOT mean and percentile, and its summary
// cell's TTFT and TPOT) its estimate, at the row's rate on the report's
// fleet, as a plan's at its rate: a row's TTFT at its share of the fleet
// knee (ReportRow.ShareOfKnee) or more of whatif.NearKneeShare is a
// near-knee one. A figure at a statistic the trends do not read is left
// with the model's own estimate where it priced, and says so where not.
func (ts *trendSet) attachReport(r *ReportResponse) {
	prefill, decode := r.Fleet.Prefill, r.Fleet.Decode
	set := func(f *Figure, family, stat string, rate, share float64) {
		q, err := parseStatistic("", stat)
		if err != nil {
			return
		}
		x, ok := loadPerPod(family, ts.pd, rate, prefill, decode)
		f.Estimate = ts.estimate(*f, family, q, x, ok, prefill, share)
	}
	for i := range r.Shapes {
		for j := range r.Shapes[i].Table {
			row := &r.Shapes[i].Table[j]
			share := shareOrZero(row.ShareOfKnee)
			for k := range row.TTFT {
				set(&row.TTFT[k].Figure, whatif.EstimateTTFT, row.TTFT[k].Statistic, row.Rate, share)
			}
			set(&row.TPOTMean, whatif.EstimateTPOT, statisticMean, row.Rate, 0)
			if p := row.TPOTPercentile; p != nil {
				set(&p.Figure, whatif.EstimateTPOT, p.Statistic, row.Rate, 0)
			}
			set(&row.Cell.TTFT.Figure, whatif.EstimateTTFT, row.Cell.TTFT.Statistic, row.Rate, share)
			set(&row.Cell.TPOT.Figure, whatif.EstimateTPOT, row.Cell.TPOT.Statistic, row.Rate, 0)
		}
	}
}

// estimate is f's estimate, a figure of family at statistic q, at load per
// pod x (xOK false where the fleet has no pod of the role) on a fleet of
// prefill pods: f's own value where the model priced it, else the trend's,
// else nothing, each with why the sources above it refused, and the band
// calibrated for its source and class in the envelope
// (whatif.Envelope.EstimateBand, classOf), or the trend's own. share is
// the rate over the fleet's knee (0 where none priced): a TTFT the
// planner's own model priced at whatif.NearKneeShare of it or more is
// nearKnee's.
func (ts *trendSet) estimate(f Figure, family string, q, x float64, xOK bool, prefill int, share float64) *Estimate {
	env := whatif.DefaultEnvelope()
	stat := whatif.StatisticName(q)
	class := ts.classOf(f, family, prefill)
	if f.Value != nil && family == whatif.EstimateTTFT && share >= whatif.NearKneeShare &&
		!slices.Contains(f.Flags, string(whatif.RankMixtureTTFT)) {
		return nearKnee(env, f, stat, class)
	}
	if f.Value != nil {
		e := &Estimate{Value: ptr(*f.Value), Unit: unitSeconds, Source: string(whatif.EstimateModel)}
		if r, ok := env.EstimateBand(whatif.EstimateModel, "", family, stat, class); ok {
			e.Band = bandOf(*f.Value, r.Q, "", calibrationOf(r, stat), r.Clusters)
			e.Reason = strings.Join(bandNotes(env, r, class), "; ")
		} else {
			e.Reason = noBandWords
		}
		return e
	}
	var reasons []string
	e := &Estimate{Unit: unitSeconds, Source: EstimateNone}
	if f.Refused != nil {
		e.ModelRefused = f.Refused.Reason
		reasons = append(reasons, "the model refused it ("+f.Refused.Reason+")")
	} else {
		reasons = append(reasons, "the model priced no figure")
	}
	t, ok := ts.trends[trendKey{family, q}]
	switch {
	case !ok:
		why := ts.why[trendKey{family, q}]
		if why == "" {
			why = fmt.Sprintf("the source's %s %s is not read", stat, strings.ToUpper(family))
		}
		reasons = append(reasons, "no trend: "+why)
	case !xOK:
		reasons = append(reasons, "no trend: the fleet has no pod of the role its load is per pod of")
	default:
		v, src, side, why, ok := t.At(x)
		if !ok {
			reasons = append(reasons, "no trend: "+why)
			break
		}
		e.Value, e.Source, e.Bound = ptr(v), string(src), string(side)
		reasons = append(reasons, fmt.Sprintf("read off the source's own %d measured steps against load per pod", t.Points))
		if why != "" {
			reasons = append(reasons, why)
		}
		if r, ok := env.EstimateBand(src, side, family, stat, class); ok {
			e.Band = bandOf(v, r.Q, side, calibrationOf(r, stat), r.Clusters)
			reasons = append(reasons, bandNotes(env, r, class)...)
		} else if oq, ok := t.OwnQuantile(); ok {
			e.Band = bandOf(v, oq, side, EstimateCalibratedOwnFit, 0)
		} else {
			reasons = append(reasons, noBandWords)
		}
	}
	e.Reason = strings.Join(reasons, "; ")
	return e
}

// nearKneeWords is the reason of an estimate near the knee.
var nearKneeWords = fmt.Sprintf("near an uncertain knee (at %g or more of the knee the model's queue term is not reliable)", whatif.NearKneeShare)

// nearKnee is the estimate of a TTFT f the planner's own model priced near
// its knee (whatif.EstimateNearKnee), of statistic stat and class: its
// value with the band calibrated for the source, else a bound from below
// at its no-queue floor, else its value with no band.
func nearKnee(env whatif.Envelope, f Figure, stat string, class map[string]string) *Estimate {
	e := &Estimate{Value: ptr(*f.Value), Unit: unitSeconds, Source: string(whatif.EstimateNearKnee), Reason: nearKneeWords}
	if r, ok := env.EstimateBand(whatif.EstimateNearKnee, "", whatif.EstimateTTFT, stat, class); ok {
		e.Band = bandOf(*f.Value, r.Q, "", calibrationOf(r, stat), r.Clusters)
		e.Reason = strings.Join(append([]string{e.Reason}, bandNotes(env, r, class)...), "; ")
		return e
	}
	if f.Floor != nil && *f.Floor > 0 {
		e.Value, e.Bound = ptr(*f.Floor), string(whatif.AtLeast)
		e.Reason += "; no band calibrated for it: at least its no-queue floor"
		if r, ok := env.EstimateBand(whatif.EstimateNearKnee, whatif.AtLeast, whatif.EstimateTTFT, stat, class); ok {
			e.Band = bandOf(*f.Floor, r.Q, whatif.AtLeast, calibrationOf(r, stat), r.Clusters)
			e.Reason = strings.Join(append([]string{e.Reason}, bandNotes(env, r, class)...), "; ")
		}
		return e
	}
	e.Reason += "; " + noBandWords
	return e
}

// shareOrZero is a knee share, 0 where none priced.
func shareOrZero(s *float64) float64 {
	if s == nil {
		return 0
	}
	return *s
}

// noBandWords is the reason of an estimate with no band.
var noBandWords = fmt.Sprintf("no band: fewer than %d recording clusters calibrate one for it", whatif.MinCalibrationClusters)

// untestedWords is the reason of a band no held-out fold tested.
var untestedWords = fmt.Sprintf("band not yet tested on held-out recordings: its cell has %d recording clusters, "+
	"so no fold that leaves one out had %d to calibrate it", whatif.MinCalibrationClusters, whatif.MinCalibrationClusters)

// bandNotes is what a band read from row r for a figure of class does not
// rest on: a held-out test (EstimateCalibratedUntested), or any recording
// of the figure's serving role, where the bands name the roles they were
// calibrated on (whatif.Envelope.EstimateBandRoles) and not its role.
func bandNotes(env whatif.Envelope, r whatif.EstimateBandRow, class map[string]string) []string {
	var notes []string
	if !r.HeldOutTested() {
		notes = append(notes, untestedWords)
	}
	if role := class[whatif.AxisRole]; role != "" && len(env.EstimateBandRoles) > 0 && !slices.Contains(env.EstimateBandRoles, role) {
		notes = append(notes, fmt.Sprintf("band pooled from %s recordings only: no %s recording calibrates one",
			strings.Join(roleWords(env.EstimateBandRoles), " and "), roleWord(role)))
	}
	return notes
}

// roleWord is a serving role (whatif.AxisRole's values) in words.
func roleWord(role string) string {
	switch role {
	case "pd":
		return "P/D"
	case "agg":
		return "aggregated"
	}
	return role
}

// roleWords is each role in words.
func roleWords(roles []string) []string {
	out := make([]string, len(roles))
	for i, r := range roles {
		out[i] = roleWord(r)
	}
	return out
}

// calibrationOf is what the row r calibrates a figure of statistic stat
// on: a cell no held-out fold tested, a cell of its class at its
// statistic, or a pool.
func calibrationOf(r whatif.EstimateBandRow, stat string) string {
	if !r.HeldOutTested() {
		return EstimateCalibratedUntested
	}
	if r.Axis != "" && r.Statistic == stat {
		return EstimateCalibratedClass
	}
	return EstimateCalibratedPooled
}

// classOf is the class axes the planner reads off the figure f of family
// on a fleet of prefill pods (whatif.AxisRole, AxisVP, AxisPrefillPods),
// with the class matrix's values: for a TTFT, V_P learned where f is priced
// without VPLowerBound, a lower bound queued where priced with it, never
// queued where refused with it; no V where refused without it. A TPOT
// takes no V: V_P is prefill's, and every TPOT the planner prices reads
// "learned", so a V cell for it is its role's cell again.
func (ts *trendSet) classOf(f Figure, family string, prefill int) map[string]string {
	c := map[string]string{whatif.AxisRole: "agg"}
	if !ts.pd {
		return c
	}
	c[whatif.AxisRole] = "pd"
	lb := string(whatif.VPLowerBound)
	switch {
	case family != whatif.EstimateTTFT:
	case f.Value != nil && slices.Contains(f.Flags, lb):
		c[whatif.AxisVP] = "lb-queued"
	case f.Value != nil:
		c[whatif.AxisVP] = "learned"
	case f.Refused != nil && slices.Contains(f.Refused.Flags, lb):
		c[whatif.AxisVP] = "lb-never"
	}
	switch {
	case prefill == 1:
		c[whatif.AxisPrefillPods] = "single"
	case prefill > 1:
		c[whatif.AxisPrefillPods] = "multi"
	}
	return c
}

// bandOf is the band of value v at log quantile q (whatif.EstimateBounds),
// on the wire: Spread for a point only, a bound's band being one-sided, and
// Wide past whatif.EstimateWideFactor.
func bandOf(v, q float64, side whatif.BoundSide, calibration string, clusters int) *EstimateBand {
	lo, hi := whatif.EstimateBounds(v, q, side)
	b := &EstimateBand{Lo: lo, Factor: math.Exp(q), Wide: whatif.EstimateBandWide(q), Coverage: whatif.EstimateCoverage,
		Calibration: calibration, Clusters: clusters}
	if side == "" {
		b.Spread = ptr(math.Exp(q) - 1)
	}
	if !math.IsInf(hi, 1) {
		b.Hi = ptr(hi)
	}
	return b
}

// trendsCache is a kept entry's measured trends, read once
// (measuredTrends). owner is the entry it was made for: a copy of the entry,
// which may change its cycles (a prediction's blind window), shares the
// pointer but not the owner, and reads its own trends.
type trendsCache struct {
	owner *inputsEntry
	once  sync.Once
	ts    *trendSet
}

// withTrendsCache is e with a cache of its measured trends, for an entry
// the server keeps: every plan on it reads them once.
func withTrendsCache(e *inputsEntry) *inputsEntry {
	e.trends = &trendsCache{owner: e}
	return e
}

// measuredTrends is the entry's own measured trends (entryTrends): read
// once per kept entry, which is one snapshot of its source, immutable once
// kept, so every plan on it, a slider's included, reads the same trends.
// An entry with no cache of its own reads them afresh.
func (e *inputsEntry) measuredTrends() *trendSet {
	c := e.trends
	if c == nil || c.owner != e {
		return entryTrends(e)
	}
	c.once.Do(func() { c.ts = entryTrends(e) })
	return c.ts
}

// entryTrends is e's own measured trends over every cycle it holds
// (trendsOf, at the backtest's default step and settle, from the router's
// latency where any cycle holds it): one pass over its cycles, which
// measuredTrends keeps for the entry.
func entryTrends(e *inputsEntry) *trendSet {
	idx := make([]int, len(e.series))
	for i := range idx {
		idx[i] = i
	}
	source := MeasuredEngine
	if len(e.latency) == len(e.series) && slices.ContainsFunc(e.latency, func(l LatencySample) bool {
		return l.Router != nil && len(l.Router.TTFTBuckets) > 0
	}) {
		source = MeasuredRouter
	}
	return trendsOf(e, idx, DefaultBacktestStep, DefaultBacktestSettle, source, e.doc.Fleet.Prefill != nil)
}

// estimate sets the plan's TTFT and TPOT at its rate their estimates, at
// the fleet k prices, read off the source's own trends (measuredTrends);
// share is the rate over the lower knee, 0 where none priced.
func (p *planner) estimate(out *PlanResponse, k Knobs, rate, share float64) {
	ts := p.e.measuredTrends()
	f := &out.TTFT.Line.AtRate.Figure
	x, ok := loadPerPod(whatif.EstimateTTFT, ts.pd, rate, k.Prefill, k.Decode)
	f.Estimate = ts.estimate(*f, whatif.EstimateTTFT, k.TTFTPercentile, x, ok, k.Prefill, share)
	if t := out.TPOT; t != nil {
		x, ok := loadPerPod(whatif.EstimateTPOT, ts.pd, rate, k.Prefill, k.Decode)
		t.AtRate.Figure.Estimate = ts.estimate(t.AtRate.Figure, whatif.EstimateTPOT, k.TPOTPercentile, x, ok, k.Prefill, 0)
	}
}
