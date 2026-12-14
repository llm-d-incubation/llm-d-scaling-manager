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

// The calibrations an estimate's band names (EstimateBand.Calibration),
// as the shared estimates name them (whatif.EstimateBandRow.Calibration).
const (
	EstimateCalibratedClass    = whatif.EstimateCalibratedClass
	EstimateCalibratedPooled   = whatif.EstimateCalibratedPooled
	EstimateCalibratedOwnFit   = whatif.EstimateCalibratedOwnFit
	EstimateCalibratedUntested = whatif.EstimateCalibratedUntested
	// EstimateCalibratedSpan is a band from a model figure's own span over
	// V_P and f (Figure.Sensitivity), the band of a limit the model priced
	// where it sets the fleet's estimate (fleetLimitEstimate): the
	// figure's sensitivity to its assumed terms, never tested on held-out
	// figures.
	EstimateCalibratedSpan = "span"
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
	// moe is the fleet's MoE class as the class table names it
	// (whatif.ClassAxisMoE): the class its bands are read by. Empty reads
	// the pooled rows only.
	moe string
	// hitLo and hitHi are the lowest and highest prefix-cache hit rate of
	// the steps the TTFT trends were read from, each step's rate-weighted
	// over its cycles (bucketShape); hitOK says any step read one. A TTFT
	// trend was measured at those hits only (offHit).
	hitLo, hitHi float64
	hitOK        bool
	// offHit is why the TTFT trends do not stand in for a figure the model
	// refused: a plan at a stated hit outside [hitLo, hitHi] (withHit).
	// Empty reads them.
	offHit string
}

// withHit is ts for a plan priced at the prefix hit k states: ts itself
// where k states none (or reads its hit from the source) or the hit lies
// within the hits the TTFT trends were measured at; else a copy whose TTFT
// trends stand in for nothing (offHit). A TTFT trend reads the latency the
// source measured at its own hits against load per pod: below them the
// prompt computed per request grows by the ratio of misses, and the trend
// read a What-if at a hit of 0.5 at the bucket's 0.957, a TTFT under target
// where the prefill limit the model priced at 0.8 was 0.09 r/s.
//
// A hit stated at a bucket is a move off the bucket's own
// (Knobs.StatedHit), which leaves PrefixHit the bucket's: it is the hit
// judged there. Read off PrefixHit alone, the panel's hit slider, which
// always states the hit at a bucket, never reached this test.
func (ts *trendSet) withHit(k Knobs) *trendSet {
	stated := k.StatedHit
	if stated == nil && !k.PrefixHitRead {
		stated = k.PrefixHit
	}
	if stated == nil || !ts.hitOK {
		return ts
	}
	h := *stated
	if h >= ts.hitLo-hitTolerance && h <= ts.hitHi+hitTolerance {
		return ts
	}
	out := *ts
	out.offHit = fmt.Sprintf("hit outside the measured range: %.3g stated, %.3g–%.3g measured; the source's TTFT trend was read at those hits only", h, ts.hitLo, ts.hitHi)
	return &out
}

// hitTolerance is how far a stated hit may lie outside the steps' hits and
// still be read on their trends: a bucket's own hit, rate-weighted over
// cycles that steps of another layout split, may sit a hair past them.
const hitTolerance = 1e-3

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
		ttftRead := false
		for i, q := range backtestStats {
			add := func(family string, v *float64, why string, requests float64) bool {
				x, ok := loadPerPod(family, pd, in.rate, in.prefill, in.decode)
				if !ok || v == nil || math.IsInf(*v, 0) || why != "" || requests < minRequestsFor(q) {
					return false
				}
				k := trendKey{family, q}
				points[k] = append(points[k], whatif.TrendPoint{X: x, Y: *v})
				return true
			}
			ttftRead = add(whatif.EstimateTTFT, m.ttft[i], m.ttftWhy[i], m.requests) || ttftRead
			add(whatif.EstimateTPOT, m.tpot[i], m.tpotWhy[i], m.tpotRequests)
		}
		if _, _, h, ok := bucketShape(seriesAt(e.series, st.window)); ttftRead && ok {
			if !ts.hitOK {
				ts.hitLo, ts.hitHi, ts.hitOK = h, h, true
			}
			ts.hitLo, ts.hitHi = min(ts.hitLo, h), max(ts.hitHi, h)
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
	if e := fallbackKept(f); e != nil {
		return e
	}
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
			bq := r.Q
			if slices.Contains(f.Flags, string(whatif.QueueRankPrior)) {
				// The queue's rank with the prompt is the prior, not a fit:
				// the band is wider until rows enough read it.
				bq *= whatif.QueueRankPriorBand
			}
			e.Band = rowBand(*f.Value, bq, "", r, stat)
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
	case family == whatif.EstimateTTFT && ts.offHit != "":
		reasons = append(reasons, "no trend: "+ts.offHit)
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
			e.Band = rowBand(v, r.Q, side, r, stat)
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

// limitEstimate is the estimate of a limit f, the rate at which a figure
// of family at statistic q meets target, on a fleet of prefill and decode
// pods: nil where the model priced f, whose own value carries no band
// calibrated on limits; else the source's own trend of that figure
// inverted at the target (whatif.Trend.LoadAt) over the pods of the role
// the family's load is per pod of, with the latency band calibrated for
// the trend's source and class carried through the line to the rate
// (whatif.Trend.LoadQuantile), or why each source refused. It moves
// nothing: f stays refused.
func (ts *trendSet) limitEstimate(f Figure, family string, q, target float64, prefill, decode int) *Estimate {
	if e := fallbackKept(f); e != nil {
		return e
	}
	if f.Value != nil {
		return nil
	}
	env := whatif.DefaultEnvelope()
	stat := whatif.StatisticName(q)
	name := stat + " " + strings.ToUpper(family)
	e := &Estimate{Unit: unitRate, Source: EstimateNone}
	reasons := []string{"the model priced no figure"}
	if f.Refused != nil {
		e.ModelRefused = f.Refused.Reason
		reasons[0] = "the model refused it (" + f.Refused.Reason + ")"
	}
	t, ok := ts.trends[trendKey{family, q}]
	perPod, podsOK := loadPerPod(family, ts.pd, 1, prefill, decode)
	switch {
	case family == whatif.EstimateTTFT && ts.offHit != "":
		reasons = append(reasons, "no trend: "+ts.offHit)
	case !ok:
		why := ts.why[trendKey{family, q}]
		if why == "" {
			why = fmt.Sprintf("the source's %s is not read", name)
		}
		reasons = append(reasons, "no trend: "+why)
	case !podsOK || !(perPod > 0):
		reasons = append(reasons, "no trend: the fleet has no pod of the role its load is per pod of")
	case !(target > 0):
		reasons = append(reasons, "no trend: no "+name+" target to read the rate at")
	default:
		x, src, side, why, read := t.LoadAt(target)
		if !read {
			reasons = append(reasons, "no trend: "+why)
			break
		}
		rate := x / perPod
		e.Value, e.Source, e.Bound = ptr(rate), string(src), string(side)
		reasons = append(reasons, fmt.Sprintf("the rate at which the source's own %s trend (%d measured steps against load per pod) reads the target %s",
			name, t.Points, secondsWords(target)))
		if why != "" {
			reasons = append(reasons, why)
		}
		// The latency is read inside the measured load, at the target or at
		// the edge a bound stops at, never past it: the band is the trend's
		// own (the point row), whatever side the rate's bound is.
		class := ts.classOf(f, family, prefill)
		if r, ok := env.EstimateBand(whatif.EstimateTrend, "", family, stat, class); ok {
			e.Band = rowBand(rate, t.LoadQuantile(x, target, r.Q, side), side, r, stat)
			reasons = append(reasons, bandNotes(env, r, class)...)
		} else if oq, ok := t.OwnQuantile(); ok {
			e.Band = bandOf(rate, t.LoadQuantile(x, target, oq, side), side, EstimateCalibratedOwnFit, 0)
		} else {
			reasons = append(reasons, noBandWords)
		}
		if e.Band != nil {
			reasons = append(reasons, "the band is the "+name+" band carried through the trend to the rate: calibrated on latencies, not itself tested on rates")
		}
	}
	e.Reason = strings.Join(reasons, "; ")
	return e
}

// fleetLimitEstimate is the estimate of the fleet's limit where the model
// refused it: the lower of the roles' limits, each its own value where the
// model priced it and its limitEstimate where not, with no operating-point
// cap (a refused knee leaves none, curveSet.capRefused). nil where the model
// priced the fleet's limit, or no role reads a value; a role with no value
// is named in the reason.
//
// The fleet's limit is the lower of the roles', so its side follows theirs
// (roleLimit.side): at most the lowest of the roles' upper ends (a point's
// value, an at-most bound's), at least the lowest of their lower ends (a
// point's value, an at-least bound's). A point where both ends are the lower
// value, an at-most or at-least bound where only one is, and a point whose
// band spans both ends where neither is. A role read only as at least its
// value is never said to bind. The band is the lower role's, on the fleet's
// side, reaching down to the other role's band where that reads lower.
func fleetLimitEstimate(fleet Figure, roles []roleLimit) *Estimate {
	if e := fallbackKept(fleet); e != nil {
		return e
	}
	if fleet.Value != nil {
		return nil
	}
	var lower *roleLimit
	var none []string
	v, loEnd, hiEnd := math.Inf(1), math.Inf(1), math.Inf(1)
	for i := range roles {
		r := &roles[i]
		rv, ok := r.value()
		if !ok {
			none = append(none, r.role)
			continue
		}
		if lower == nil || rv < v {
			lower, v = r, rv
		}
		side := r.side()
		if side != whatif.AtMost {
			loEnd = min(loEnd, rv)
		} else {
			loEnd = 0
		}
		if side != whatif.AtLeast {
			hiEnd = min(hiEnd, rv)
		}
	}
	if lower == nil {
		return nil
	}
	var side whatif.BoundSide
	switch {
	case loEnd == v && hiEnd == v:
	case hiEnd == v:
		side = whatif.AtMost
	case loEnd == v:
		side = whatif.AtLeast
	}
	e := &Estimate{Value: ptr(v), Unit: unitRate, Source: string(whatif.EstimateModel), Bound: string(side)}
	reasons := []string{"the model priced no figure"}
	if fleet.Refused != nil {
		e.ModelRefused = fleet.Refused.Reason
		reasons[0] = "the model refused it (" + fleet.Refused.Reason + ")"
	}
	if lower.side() == whatif.AtLeast {
		reasons = append(reasons, "the lower of the roles' limits is the "+lower.role+" limit's, known only as at least its value: it is not said to bind")
	} else {
		reasons = append(reasons, "the lower of the roles' limits: the "+lower.role+" limit binds")
	}
	var base *EstimateBand
	if lower.est != nil {
		e.Source = lower.est.Source
		if lower.est.Band != nil {
			b := *lower.est.Band
			base = &b
		}
	} else if b := spanBand(lower.f); b != nil {
		base = b
		reasons = append(reasons, "the "+lower.role+" limit is the model's own value; the band is its span over V_P and f, not calibrated on held-out figures")
	} else {
		reasons = append(reasons, "the "+lower.role+" limit is the model's own value, with no band calibrated on limits")
	}
	e.Band = onSide(base, v, side)
	switch {
	case side == whatif.AtMost && lower.side() != whatif.AtMost:
		reasons = append(reasons, "at most that: another role's limit is known only as at most its value")
	case side == whatif.AtLeast && lower.side() != whatif.AtLeast:
		reasons = append(reasons, "at least that: another role's limit is known only as at least its value")
	case side == "" && (loEnd < v || hiEnd > v):
		reasons = append(reasons, fmt.Sprintf("neither a point nor a bound: between %s and %s", rateWords(loEnd), rateWords(hiEnd)))
		if e.Band == nil || e.Band.Lo > loEnd {
			e.Band = widenedDown(e.Band, v, loEnd, &EstimateBand{Coverage: whatif.EstimateCoverage, Calibration: EstimateCalibratedUntested}, side)
		}
		if e.Band != nil && !math.IsInf(hiEnd, 1) && (e.Band.Hi == nil || *e.Band.Hi > hiEnd) {
			e.Band.Hi = ptr(hiEnd)
		}
	}
	if side != whatif.AtMost {
		for i := range roles {
			r := &roles[i]
			if r == lower || r.est == nil || r.est.Band == nil {
				continue
			}
			if lo := r.est.Band.Lo; (e.Band != nil && lo < e.Band.Lo) || (e.Band == nil && lo < v) {
				e.Band = widenedDown(e.Band, v, lo, r.est.Band, side)
				reasons = append(reasons, "the band reaches down to the "+r.role+" limit's")
			}
		}
	}
	if len(none) > 0 {
		reasons = append(reasons, "no figure for the "+strings.Join(none, " and ")+" limit: the fleet's may be lower")
	}
	reasons = append(reasons, "no operating-point cap: a refused knee leaves none")
	e.Reason = strings.Join(reasons, "; ")
	return e
}

// fallbackKept is f's own estimate where it was priced on the decode
// fallback line or the decode class prior (decodeFallbackEstimate), which
// the estimates read off the source's trends do not replace: the figure is
// the model's own, on a line with a calibrated band. nil otherwise.
func fallbackKept(f Figure) *Estimate {
	if e := f.Estimate; e != nil && (e.Source == string(whatif.EstimateDecodeFallback) || e.Source == string(whatif.EstimateDecodeClassPrior) || e.Source == string(whatif.EstimateTTFTFallback)) {
		return e
	}
	return nil
}

// headroomEstimate is the estimate of the headroom at rate where the model
// refused it: the fleet's limit estimate less the rate, on the same side,
// its band's ends moved by the rate (no spread: a headroom can be 0 or
// below, so no share of it is a band). Factor and Wide stay the fleet
// limit's: they say how far the limit may be off, which the page's
// too-wide test reads. nil where the fleet's limit has no estimate with a
// value.
func headroomEstimate(fleet *Estimate, rate float64) *Estimate {
	if fleet == nil || fleet.Value == nil {
		return nil
	}
	e := &Estimate{Value: ptr(*fleet.Value - rate), Unit: unitRate, Source: fleet.Source, Bound: fleet.Bound,
		ModelRefused: fleet.ModelRefused,
		Reason:       "the fleet limit's estimate less the chosen rate, " + rateWords(rate) + "; " + fleet.Reason}
	if b := fleet.Band; b != nil {
		out := *b
		// An at-most bound's band has no low end (its Lo is 0): the limit is
		// at least 0, so the headroom at least -rate.
		out.Spread, out.Lo = nil, b.Lo-rate
		if b.Hi != nil {
			out.Hi = ptr(*b.Hi - rate)
		}
		e.Band = &out
	}
	return e
}

// onSide is band b of value v (nil none) on side: an at-least bound's has
// no high end, an at-most bound's no low end (0), neither a spread. A point
// is b as it is.
func onSide(b *EstimateBand, v float64, side whatif.BoundSide) *EstimateBand {
	if b == nil {
		return nil
	}
	out := *b
	switch side {
	case whatif.AtLeast:
		out.Hi, out.Spread = nil, nil
	case whatif.AtMost:
		out.Lo, out.Spread = 0, nil
		if out.Hi == nil {
			out.Hi = ptr(v * out.Factor)
		}
	}
	return &out
}

// rateWords is a rate in words, "6.74 r/s", "unbounded" past any.
func rateWords(r float64) string {
	if math.IsInf(r, 1) {
		return "unbounded"
	}
	return fmt.Sprintf("%.3g r/s", r)
}

// spanBand is the band of a priced figure f from its span over V_P and f
// (Figure.Sensitivity), two-sided at the wider side's factor so that it
// holds both; nil where f has no value or no span on either side.
func spanBand(f Figure) *EstimateBand {
	s := f.Sensitivity
	if f.Value == nil || !(*f.Value > 0) || s == nil {
		return nil
	}
	v, factor := *f.Value, 1.0
	if s.Lo != nil && *s.Lo > 0 {
		factor = max(factor, v / *s.Lo, *s.Lo/v)
	}
	if s.Hi != nil && *s.Hi > 0 {
		factor = max(factor, v / *s.Hi, *s.Hi/v)
	}
	if !(factor > 1) || math.IsInf(factor, 0) {
		return nil
	}
	return bandOf(v, math.Log(factor), "", EstimateCalibratedSpan, 0)
}

// widenedDown is band b (nil none) of value v on side with its low side
// moved down to lo, the low side of other. A point's band (side "") stays
// two-sided, with a spread, its factor at least v/lo, so it holds both, and
// keeps its high end; a bound's keeps its one side and no spread, whatever
// band b it starts from.
func widenedDown(b *EstimateBand, v, lo float64, other *EstimateBand, side whatif.BoundSide) *EstimateBand {
	out := EstimateBand{Coverage: other.Coverage, Calibration: other.Calibration, Clusters: other.Clusters}
	if b != nil {
		out = *b
	}
	point := side == ""
	out.Lo = max(lo, 0)
	if !(lo > 0) {
		out.Factor, out.Wide = whatif.EstimateLoadFactorCap, true
	} else {
		out.Factor = max(out.Factor, v/lo)
		out.Wide = out.Factor > whatif.EstimateWideFactor
	}
	switch {
	case point:
		out.Spread, out.Hi = ptr(out.Factor-1), ptr(v*out.Factor)
		if b != nil && b.Hi != nil && *b.Hi > *out.Hi {
			out.Hi = ptr(*b.Hi)
		}
	case side == whatif.AtLeast:
		out.Spread, out.Hi = nil, nil
	default:
		out.Spread = nil
		if out.Hi != nil {
			out.Hi = ptr(v * out.Factor)
		}
	}
	return &out
}

// roleLimit is one role's limit for fleetLimitEstimate: the model's
// figure, and its estimate where the model refused it.
type roleLimit struct {
	role string
	f    Figure
	est  *Estimate
}

// value is the role's limit: the model's own, else its estimate's; none
// where neither is a finite rate (NaN would pass every comparison below
// and fail the JSON encoding).
func (r *roleLimit) value() (float64, bool) {
	var v float64
	switch {
	case r.f.Value != nil:
		v = *r.f.Value
	case r.est != nil && r.est.Value != nil:
		v = *r.est.Value
	default:
		return 0, false
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

// side is the side of the role's value: a priced limit is a point, unless
// it was priced from a lower bound of V_P or at the served work
// (whatif.VPLowerBound, whatif.KneeAtServedWork), so at least its value, as
// the page reads it (kneeLowerBound); an estimate is its own bound.
func (r *roleLimit) side() whatif.BoundSide {
	if r.f.Value != nil {
		if slices.Contains(r.f.Flags, string(whatif.VPLowerBound)) || slices.Contains(r.f.Flags, string(whatif.KneeAtServedWork)) {
			return whatif.AtLeast
		}
		return ""
	}
	if r.est != nil {
		return whatif.BoundSide(r.est.Bound)
	}
	return ""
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
		e.Band = rowBand(*f.Value, r.Q, "", r, stat)
		e.Reason = strings.Join(append([]string{e.Reason}, bandNotes(env, r, class)...), "; ")
		return e
	}
	if f.Floor != nil && *f.Floor > 0 {
		e.Value, e.Bound = ptr(*f.Floor), string(whatif.AtLeast)
		e.Reason += "; no band calibrated for it: at least its no-queue floor"
		if r, ok := env.EstimateBand(whatif.EstimateNearKnee, whatif.AtLeast, whatif.EstimateTTFT, stat, class); ok {
			e.Band = rowBand(*f.Floor, r.Q, whatif.AtLeast, r, stat)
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

// classOf is the class axes the planner reads off the figure f of family
// on a fleet of prefill pods (whatif.AxisRole, AxisVP, AxisPrefillPods),
// with the class matrix's values: for a TTFT, V_P learned where f is priced
// without VPLowerBound, a lower bound queued where priced with it, never
// queued where refused with it; no V where refused without it. A TPOT
// takes no V: V_P is prefill's, and every TPOT the planner prices reads
// "learned", so a V cell for it is its role's cell again. The fleet's MoE
// class (whatif.ClassAxisMoE, ts.moe) is added where set: the bands are
// calibrated per MoE class (cells M=...).
func (ts *trendSet) classOf(f Figure, family string, prefill int) map[string]string {
	c := ts.roleClassOf(f, family, prefill)
	if ts.moe != "" {
		c[whatif.ClassAxisMoE] = ts.moe
	}
	return c
}

// roleClassOf is classOf less the MoE class.
func (ts *trendSet) roleClassOf(f Figure, family string, prefill int) map[string]string {
	if !ts.pd {
		return whatif.EstimateClass(false, "", prefill)
	}
	lb := string(whatif.VPLowerBound)
	vp := ""
	switch {
	case family != whatif.EstimateTTFT:
	case f.Value != nil && slices.Contains(f.Flags, lb):
		vp = "lb-queued"
	case f.Value != nil:
		vp = "learned"
	case f.Refused != nil && slices.Contains(f.Refused.Flags, lb):
		vp = "lb-never"
	}
	return whatif.EstimateClass(true, vp, prefill)
}

// rowBand is the band of value v at log quantile q read from row r for a
// figure of statistic stat (bandOf): it names r's calibration and clusters,
// and is wide where r is (whatif.EstimateBandRow.Wide).
func rowBand(v, q float64, side whatif.BoundSide, r whatif.EstimateBandRow, stat string) *EstimateBand {
	b := bandOf(v, q, side, r.Calibration(stat), r.Clusters)
	b.Wide = b.Wide || r.Wide
	return b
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
	ts := trendsOf(e, idx, DefaultBacktestStep, DefaultBacktestSettle, source, e.doc.Fleet.Prefill != nil)
	ts.moe = moeClassOf(&e.doc)
	return ts
}

// moeClassOf is doc's fleet's MoE class as the class table names it
// (whatif.ClassAxisMoE, read by whatif.ClassOf): the class an estimate's
// band is read by, "unknown" where the engines' configuration says none.
func moeClassOf(doc *InputsResponse) string {
	return whatif.ClassOf(signalsOf(doc))[whatif.ClassAxisMoE]
}

// estimate sets the plan's TTFT and TPOT at its rate their estimates, at
// the fleet k prices, read off the source's own trends (measuredTrends);
// share is the rate over the lower knee, 0 where none priced. A TTFT the
// model refused past the fleet's capacity, where the knee lies past the
// load the source measured, is at least what fl prices at that knee
// (atLeastPriced).
func (p *planner) estimate(out *PlanResponse, k Knobs, fl Fleet, rate, share float64) {
	ts := p.e.measuredTrends().withHit(k)
	f := &out.TTFT.Line.AtRate.Figure
	x, ok := loadPerPod(whatif.EstimateTTFT, ts.pd, rate, k.Prefill, k.Decode)
	var kneeLoad float64
	if share > 0 {
		kneeLoad, _ = loadPerPod(whatif.EstimateTTFT, ts.pd, rate/share, k.Prefill, k.Decode)
	}
	measured := p.measuredLoadAtShape(ts, k)
	e := ts.estimate(*f, whatif.EstimateTTFT, k.TTFTPercentile, x, ok, k.Prefill, share)
	if kneeLoad > 0 && kneeLoad > measured {
		e = atLeastPriced(e, *f, fl.TTFTAt, rate, rate/share)
	}
	f.Estimate = e
	if t := out.TPOT; t != nil {
		x, ok := loadPerPod(whatif.EstimateTPOT, ts.pd, rate, k.Prefill, k.Decode)
		t.AtRate.Figure.Estimate = ts.estimate(t.AtRate.Figure, whatif.EstimateTPOT, k.TPOTPercentile, x, ok, k.Prefill, 0)
	}
	p.limitEstimates(ts, out, k)
}

// measuredLoadAtShape is the highest load per pod the source's TTFT trend
// measured (whatif.Trend.Hi), as a load at the prompt k prices: the trend's
// highest prefill work per pod, at the source's own uncached prompt, over
// the uncached prompt priced. A pod's prefill work is its load times the
// prompt it computes, and the knee is where that work meets its capacity,
// so the knee lies past what was measured where its load is above this. 0
// where no TTFT trend was fitted: nothing was measured.
func (p *planner) measuredLoadAtShape(ts *trendSet, k Knobs) float64 {
	t, ok := ts.trends[trendKey{whatif.EstimateTTFT, k.TTFTPercentile}]
	if !ok {
		return 0
	}
	obs := p.e.doc.Observed
	prompt, hit := 0.0, 0.0
	if obs.PromptTokens.Value != nil {
		prompt = *obs.PromptTokens.Value
	}
	if obs.PrefixHitRate != nil && obs.PrefixHitRate.Value != nil {
		hit = *obs.PrefixHitRate.Value
	}
	measured := prompt * (1 - hit)
	if k.PromptTokens > 0 {
		prompt = k.PromptTokens
	}
	if k.PrefixHit != nil {
		hit = *k.PrefixHit
	}
	priced := prompt * (1 - hit)
	if !(measured > 0) || !(priced > 0) || !whatif.Finite(measured/priced) {
		return t.Hi
	}
	return t.Hi * measured / priced
}

// atLeastPriced is e, the estimate of f, a TTFT at rate that the model
// refused past the fleet's capacity (whatif.PastCapacity), raised to the
// TTFT price gives at the fleet's knee, knee (whatif.KneeLatency), where e
// is the trend's at-least bound past the highest load measured, or has no
// value, and reads under it. The caller raises only where the knee lies
// past the load measured (measuredLoadAtShape): inside it the trend is what
// the fleet was measured to see, and a model priced from a V_P that is
// only a lower bound over-states the queue near its knee. A trend point,
// inside the measured range, is never raised.
//
// A latency rises with the rate, so the TTFT at the knee is a lower bound
// of the one refused. The trend's bound reads load per pod alone, at the
// highest load measured whatever the load asked: it read one value for
// every refused fleet, rate and prompt, under the figure the model priced
// at a lower load, a latency that fell as the load rose. The answer is an
// at-least bound whose band's lower edge is the bound itself. Any other e
// is returned as it is.
func atLeastPriced(e *Estimate, f Figure, price func(rate float64) whatif.Result, rate, knee float64) *Estimate {
	if e == nil || f.Refused == nil || !whatif.PastCapacity(whatif.Reason(f.Refused.Reason)) {
		return e
	}
	switch {
	case e.Source == string(whatif.EstimateBound) && e.Bound == string(whatif.AtLeast):
	case e.Source == EstimateNone:
	default:
		return e
	}
	v, at := whatif.KneeLatency(price, rate, knee)
	if !(v > 0) || e.Value != nil && *e.Value >= v {
		return e
	}
	out := *e
	out.Band = nil
	if b := e.Band; b != nil {
		out.Band = &EstimateBand{Lo: v, Factor: 1, Coverage: b.Coverage, Calibration: b.Calibration, Clusters: b.Clusters}
	}
	out.Value, out.Source, out.Bound = ptr(v), string(whatif.EstimateBound), string(whatif.AtLeast)
	// The trend's own "at least the trend there" is the lower of two lower
	// bounds: say it once, for the bound the figure reads.
	why := strings.Replace(e.Reason, ": "+whatif.TrendAtLeastWords, ", over the trend there", 1)
	out.Reason = strings.TrimPrefix(why+"; ", "; ") + fmt.Sprintf("at least the TTFT the model prices at %s, "+
		"at or under the fleet's knee, which lies past the load measured: %.3g s", rateWords(at), v)
	return &out
}

// limitEstimates sets the estimate of each limit the model refused: a
// role's from its latency trend at the SLO's target (limitEstimate), the
// prefill role's from the TTFT trend and the decode role's from the TPOT
// trend, and the fleet's from the roles' (fleetLimitEstimate), so that a
// refused limit, and the headroom read off it, still has a figure with a
// band and the reason. The headroom the model refused carries the fleet's
// estimate less the rate (headroomEstimate). A priced limit carries none,
// and so does the fleet's limit without the cap (withoutHeadroom), which
// the page reads only where the cap applied. On a fleet with no
// prefill role the prefill limit is the fleet's TTFT limit, read off the
// TTFT trend over the decode pods.
func (p *planner) limitEstimates(ts *trendSet, out *PlanResponse, k Knobs) {
	sc := p.sc
	lim := &out.Limits
	lim.Prefill.Estimate = ts.limitEstimate(lim.Prefill, whatif.EstimateTTFT, k.TTFTPercentile, sc.TTFT.Target, k.Prefill, k.Decode)
	roles := []roleLimit{{role: rolePrefill, f: lim.Prefill, est: lim.Prefill.Estimate}}
	if d := lim.Decode; d != nil {
		if sc.TPOT != nil {
			d.Estimate = ts.limitEstimate(*d, whatif.EstimateTPOT, k.TPOTPercentile, sc.TPOT.Target, k.Prefill, k.Decode)
		}
		roles = append(roles, roleLimit{role: roleDecode, f: *d, est: d.Estimate})
	}
	lim.Fleet.Estimate = fleetLimitEstimate(lim.Fleet.Figure, roles)
	if e := lim.Fleet.Estimate; e != nil && ts.offHit != "" && lim.Prefill.Value == nil && e.Source != string(whatif.EstimateTTFTFallback) {
		// The prefill limit is not known at a hit off the trends: the
		// fleet's is not the decode limit's, which reads as if prefill
		// kept up at the measured hit.
		lim.Fleet.Estimate = &Estimate{Unit: unitRate, Source: EstimateNone, ModelRefused: e.ModelRefused,
			Reason: "the prefill limit is not known: " + ts.offHit + "; the fleet's limit may be far lower than the decode limit"}
	}
	if lim.Chosen.Headroom.Value == nil {
		lim.Chosen.Headroom.Estimate = headroomEstimate(lim.Fleet.Estimate, lim.Chosen.Rate)
	}
}
