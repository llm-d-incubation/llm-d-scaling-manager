package main

import (
	"context"
	"io"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The fit schedule of a controller sized on the planner's fit
// (windowFitter), its defaults.
const (
	// defaultFitWindow is how much of the controller's own trailing cycles
	// a fit reads.
	defaultFitWindow = 3 * time.Hour
	// defaultFitEvery is how often a trusted fit is made again.
	defaultFitEvery = 15 * time.Minute
	// defaultWarmFitEvery is how often a fit is made again while the last
	// one is not trusted: a cold start's, on a few minutes of cycles.
	defaultWarmFitEvery = time.Minute
)

// windowFitter is the planner's fit of a controller's own trailing cycles,
// the slo analyzer's fitter under slo.SwitchSizesOnPlannerFit: the
// recording's events as the controller writes them, kept in memory over the
// fit window (learnreplay.CycleWindow); a fit is that window resolved as
// day-plan resolves a recording, on day-plan's own flags, and each cycle's
// count is the trailing five minutes of cycles sized as day-plan sizes a
// bucket (whatifapi.DayPlanFit). Not safe for concurrent use.
type windowFitter struct {
	base *dayPlanFlags
	req  whatifapi.DayPlanRequest
	// window, every and warmEvery are the fit's schedule (the defaults
	// above where zero).
	window, every, warmEvery time.Duration
	// warmBand, set, sizes a count whose fit is not trusted at the rate
	// raised by its decode band: the band's conservative end.
	warmBand bool
	w        learnreplay.CycleWindow
	fit      *fitted
	// tried is when the last fit was tried, made or not.
	tried time.Time
	// Fits is every fit made, in order.
	Fits []FitRecord
}

// fitted is one fit.
type fitted struct {
	res  *whatifapi.Resolved
	plan *whatifapi.DayPlanFit
	v    learnreplay.SeriesVariants
	rec  FitRecord
	// trusted is the last count's: whether the fit priced a full line.
	trusted bool
}

// FitRecord is one fit as made: when, over which cycles, at what cost, and
// its error, "" where it fitted.
type FitRecord struct {
	At, From time.Time
	Cycles   int
	Cost     time.Duration
	Err      string
}

// newWindowFitter is a fitter on day-plan's flags args (--ttft, --tpot and
// the rest; no source: the source is the window).
func newWindowFitter(args []string) (*windowFitter, error) {
	f, req, ok, err := parseDayPlan(args, io.Discard, io.Discard)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, usagef("day-plan flags %q parsed to nothing", args)
	}
	return &windowFitter{base: f, req: req}, nil
}

// Add keeps one recording event, written at or before the cycle the next
// SizeOnFit is asked at, and drops what is past the window.
func (c *windowFitter) Add(ev learnrec.RawEvent) {
	c.w.Add(ev)
}

// windowLen and the rest are the schedule, defaults filled.
func (c *windowFitter) windowLen() time.Duration { return cmpOr(c.window, defaultFitWindow) }
func (c *windowFitter) fitEvery() time.Duration  { return cmpOr(c.every, defaultFitEvery) }
func (c *windowFitter) warmEveryLen() time.Duration {
	return cmpOr(c.warmEvery, defaultWarmFitEvery)
}

// cmpOr is d, or def where d is not above 0.
func cmpOr(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// refit fits the window at now, keeping the last fit where this one fails.
func (c *windowFitter) refit(ctx context.Context, now time.Time) {
	c.w.Trim(now.Add(-c.windowLen()))
	c.tried = now
	start := time.Now()
	rec := FitRecord{At: now}
	if first, ok := c.w.First(); ok {
		rec.From = first
	}
	rec.Cycles = c.w.Cycles()
	defer func() {
		rec.Cost = time.Since(start)
		c.Fits = append(c.Fits, rec)
		if c.fit != nil && c.fit.rec.At.Equal(now) {
			c.fit.rec = rec
		}
	}()
	data, err := c.w.Recording(now.Add(-c.windowLen()))
	if err != nil || data == nil {
		rec.Err = "no cycles"
		if err != nil {
			rec.Err = err.Error()
		}
		return
	}
	f := *c.base
	f.memory = data
	res, err := f.resolve(ctx, io.Discard)
	if err != nil {
		rec.Err = err.Error()
		return
	}
	req := c.req
	req.ExperimentalModels = req.ExperimentalModels || f.rankMixtureTTFT || f.tpotDistribution
	v := learnreplay.SeriesVariants{Decode: res.Inputs.Fleet.Decode.Variant}
	if p := res.Inputs.Fleet.Prefill; p != nil {
		v.Prefill = p.Variant
	}
	c.fit = &fitted{res: res, plan: whatifapi.NewDayPlanFit(res, req), v: v, rec: rec}
}

// due reports whether a fit is to be made at now.
func (c *windowFitter) due(now time.Time) bool {
	if !c.tried.IsZero() && now.Sub(c.tried) < c.warmEveryLen() {
		return false
	}
	if c.fit == nil {
		return true
	}
	age := now.Sub(c.fit.rec.At)
	return age >= c.fitEvery() || (!c.fit.trusted && age >= c.warmEveryLen())
}

// trailing is the cycles of the last day-plan step up to now, as the
// planner's series reads them.
func (c *windowFitter) trailing(q slo.PlannerFitQuery, v learnreplay.SeriesVariants) ([]whatifapi.SeriesSample, error) {
	from := q.Now.Add(-whatifapi.DefaultDayPlanStep)
	data, err := c.w.Recording(from.Add(time.Nanosecond))
	if err != nil || data == nil {
		return nil, err
	}
	cycles, _, err := learnreplay.SeriesWithLatencyFrom(learnreplay.BytesSource(data),
		learnreplay.StateQuery{Namespace: q.Namespace, ModelID: q.ModelID}, v)
	if err != nil {
		return nil, err
	}
	out := seriesSamplesOf(cycles)
	return slices.DeleteFunc(out, func(x whatifapi.SeriesSample) bool { return !x.At.After(from) || x.At.After(q.Now) }), nil
}

// SizeOnFit is slo.PlannerFitter: the trailing cycles sized on the fit, fit
// first where one is due.
func (c *windowFitter) SizeOnFit(ctx context.Context, q slo.PlannerFitQuery) (slo.PlannerFitAnswer, bool) {
	if c.due(q.Now) {
		c.refit(ctx, q.Now)
	}
	fit := c.fit
	if fit == nil {
		return slo.PlannerFitAnswer{}, false
	}
	ans := slo.PlannerFitAnswer{FitAt: fit.rec.At, From: fit.rec.From, Cycles: fit.rec.Cycles, FitCost: fit.rec.Cost}
	samples, err := c.trailing(q, fit.v)
	if err != nil || len(samples) == 0 {
		return ans, false
	}
	b, err := fit.plan.Bucket(ctx, samples)
	if err != nil {
		return ans, false
	}
	readBucket(&ans, b)
	fit.trusted = ans.Trusted
	if c.warmBand && !ans.Trusted && ans.Band > 1 && ans.Decode > 0 {
		// The band's conservative end: the rate the figure's band puts the
		// limit at, read low.
		up := slices.Clone(samples)
		for i := range up {
			up[i].Rate *= ans.Band
		}
		if hb, err := fit.plan.Bucket(ctx, up); err == nil && hb.Needed != nil && hb.Needed.Decode > ans.Decode {
			ans.Decode = hb.Needed.Decode
			if hb.Needed.Prefill != nil {
				ans.Prefill = max(ans.Prefill, *hb.Needed.Prefill)
			}
		}
	}
	return ans, ans.Decode > 0
}

// readBucket sets ans from a bucket's sizing.
func readBucket(ans *slo.PlannerFitAnswer, b *whatifapi.DayBucket) {
	ans.Status = b.Status
	if b.SizedRate != nil {
		ans.Sized = *b.SizedRate
	}
	if b.Needed == nil || b.Status != whatifapi.BucketSized {
		return
	}
	ans.Decode = b.Needed.Decode
	if b.Needed.Prefill != nil {
		ans.Prefill = *b.Needed.Prefill
	}
	ans.Source, ans.Trusted = slo.PlannerFitFull, true
	if l := b.Limit; l != nil && l.Estimate != nil {
		ans.Source, ans.Trusted = slo.PlannerFitFallback, false
		if l.Estimate.Band != nil {
			ans.Band = l.Estimate.Band.Factor
		}
	}
	if slices.Contains(b.Flags, whatifapi.FlagTPOTNotPriced) {
		ans.Trusted = false
	}
}
