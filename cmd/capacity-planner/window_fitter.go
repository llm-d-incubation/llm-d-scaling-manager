package main

import (
	"context"
	"io"
	"slices"
	"sync"
	"sync/atomic"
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
	// defaultFitEvery is how often a fit is made, at the boundaries of the
	// day plan's buckets, whether the count is trusted or not.
	defaultFitEvery = whatifapi.DefaultDayPlanStep
	// minShapeCycles is the fewest cycles of the current bucket its shape
	// is read from; with fewer, the curve is priced at the trailing
	// bucket's cycles, the last bucket's mostly.
	minShapeCycles = 3
	// defaultCarryHalfLife is the half-life of the structure carried across
	// the fits (carriedStructure): of 6, 12 and 24 h, the one whose carried
	// decode line best predicted the line fitted three hours later on a
	// recorded production day (median |ln| of the fill at the TPOT target
	// 0.118, against 0.081 for each fit on its own window, whose p90 was
	// 0.40 against 0.22).
	defaultCarryHalfLife = 24 * time.Hour
)

// warmFactors are the rates, as factors of the cycle's sized rate,
// a limit curve is priced at when it is made: the rate moves a little from
// cycle to cycle, and the count at it is read off the fleets priced.
var warmFactors = []float64{1, 0.98, 1.02, 0.95, 1.05, 1.1, 1.2}

// windowFitter is the planner's fit of a controller's own trailing cycles,
// the slo analyzer's fitter under slo.SwitchSizesOnPlannerFit. The
// recording's events, as the controller writes them, are kept in memory
// over the fit window (learnreplay.CycleWindow). Off the cycle path, one job
// at a time (fitJobs): every fit interval, at the day plan's bucket
// boundaries, the window is resolved as day-plan resolves a recording, on
// day-plan's own flags; and on every other cycle the limit curve of the
// current bucket is made on the last fit, at that bucket's shape so far
// (whatifapi.LimitCurve). On the cycle path only a lookup: the sized rate
// of the trailing five minutes (whatifapi.TrailingRate, the day plan's
// statistic over a bucket's span) read off the last curve made. At a
// bucket's last cycle the trailing five minutes are the bucket, so the rate
// is the day plan's bucket's, and the shape the curve was read at is the
// bucket's less what came after the last job started. A bucket's first
// cycles are not sized at the mean of the few they hold: that mean, a
// noisier and lower statistic than the bucket's, swung the count within
// the bucket. SizeOnFit is called from one goroutine.
type windowFitter struct {
	base *dayPlanFlags
	req  whatifapi.DayPlanRequest
	// window and every are the fit's schedule (the defaults above where
	// zero).
	window, every time.Duration
	// jobs runs the fits and curves; a goroutine (goJobs) where nil.
	jobs fitJobs
	// carry is the structure carried across the fits, each fit priced on
	// it; nil prices each fit on its own window. Only the jobs touch it.
	carry *carriedStructure
	w     learnreplay.CycleWindow
	// mu guards what a job publishes: fit, curve and the records.
	mu    sync.Mutex
	fit   *fitted
	curve *curveMade
	// Fits and Curves are every fit and curve made, in order.
	Fits   []FitRecord
	Curves []CurveRecord
	// The cycle path's own: the trailing five minutes' rates, the current
	// bucket and its rates, the fit slot last started, the rate a lookup
	// could not place, and the last count placed.
	trailing whatifapi.TrailingRate
	bucket   time.Time
	rates    []whatifapi.SeriesSample
	fitSlot  time.Time
	missed   float64
	last     *slo.PlannerFitAnswer
}

// fitted is one fit.
type fitted struct {
	plan *whatifapi.DayPlanFit
	v    learnreplay.SeriesVariants
	rec  FitRecord
}

// curveMade is one limit curve, on the fit it was made on.
type curveMade struct {
	c   *whatifapi.LimitCurve
	fit *fitted
	rec CurveRecord
}

// FitRecord is one fit as made: when, over which cycles, at what cost, and
// its error, "" where it fitted.
type FitRecord struct {
	At, From time.Time
	Cycles   int
	Cost     time.Duration
	Err      string
}

// CurveRecord is one limit curve as made: when, on which fit, the bucket it
// is for, how many of that bucket's cycles its shape was read from (Own, 0
// where the trailing bucket's) and how many cycles in all, the rates it was
// priced at, the fleets it holds, what it cost, and its error.
type CurveRecord struct {
	At, FitAt, Start    time.Time
	Own, Cycles, Priced int
	Rates               []float64
	Cost                time.Duration
	Err                 string
}

// fitJobs runs a windowFitter's jobs off the cycle path, one at a time. A
// job returns what publishes its result; Start is false while one runs.
type fitJobs interface {
	Start(at time.Time, job func(context.Context) func()) bool
	// Done publishes what has finished by now; a goroutine publishes as it
	// finishes.
	Done(now time.Time)
}

// goJobs runs each job on its own goroutine, publishing as it ends.
type goJobs struct {
	ctx  context.Context
	busy atomic.Bool
}

// Start is fitJobs.
func (g *goJobs) Start(_ time.Time, job func(context.Context) func()) bool {
	if !g.busy.CompareAndSwap(false, true) {
		return false
	}
	go func() {
		defer g.busy.Store(false)
		job(g.ctx)()
	}()
	return true
}

// Done is fitJobs: nothing waits.
func (*goJobs) Done(time.Time) {}

// replayJobs runs a job at once, as a replay steps cycles faster than they
// came, and publishes it at the first cycle at or after its start plus what
// it took: as a goroutine started at that cycle would have, on this
// machine.
type replayJobs struct {
	ctx     context.Context
	due     time.Time
	publish func()
}

// Start is fitJobs.
func (r *replayJobs) Start(at time.Time, job func(context.Context) func()) bool {
	if r.publish != nil {
		return false
	}
	t0 := time.Now()
	r.publish = job(r.ctx)
	r.due = at.Add(time.Since(t0))
	return true
}

// Done is fitJobs.
func (r *replayJobs) Done(now time.Time) {
	if r.publish != nil && !now.Before(r.due) {
		p := r.publish
		r.publish = nil
		p()
	}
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
	return &windowFitter{base: f, req: req, carry: newCarriedStructure(defaultCarryHalfLife)}, nil
}

// Add keeps one recording event, written at or before the cycle the next
// SizeOnFit is asked at.
func (c *windowFitter) Add(ev learnrec.RawEvent) {
	c.w.Add(ev)
}

// windowLen and fitEvery are the schedule, defaults filled.
func (c *windowFitter) windowLen() time.Duration { return cmpOr(c.window, defaultFitWindow) }
func (c *windowFitter) fitEvery() time.Duration  { return cmpOr(c.every, defaultFitEvery) }

// cmpOr is d, or def where d is not above 0.
func cmpOr(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// runner is the fitter's jobs, a goroutine's by default.
func (c *windowFitter) runner(ctx context.Context) fitJobs {
	if c.jobs == nil {
		c.jobs = &goJobs{ctx: context.WithoutCancel(ctx)}
	}
	return c.jobs
}

// fitOf resolves w at now as day-plan resolves a recording, and its record.
func (c *windowFitter) fitOf(ctx context.Context, w *learnreplay.CycleWindow, now time.Time) (*fitted, FitRecord) {
	start := time.Now()
	rec := FitRecord{At: now, Cycles: w.Cycles()}
	if first, ok := w.First(); ok {
		rec.From = first
	}
	data, err := w.Recording(now.Add(-c.windowLen()))
	if err != nil || data == nil {
		rec.Err = "no cycles"
		if err != nil {
			rec.Err = err.Error()
		}
		rec.Cost = time.Since(start)
		return nil, rec
	}
	f := *c.base
	f.memory = data
	res, err := f.resolve(ctx, io.Discard)
	if err != nil {
		rec.Err, rec.Cost = err.Error(), time.Since(start)
		return nil, rec
	}
	if c.carry != nil {
		c.carry.fit(now, res)
	}
	req := c.req
	req.ExperimentalModels = req.ExperimentalModels || f.rankMixtureTTFT || f.tpotDistribution
	v := learnreplay.SeriesVariants{Decode: res.Inputs.Fleet.Decode.Variant}
	if p := res.Inputs.Fleet.Prefill; p != nil {
		v.Prefill = p.Variant
	}
	plan := whatifapi.NewDayPlanFit(res, req)
	rec.Cost = time.Since(start)
	return &fitted{plan: plan, v: v, rec: rec}, rec
}

// curveOf is the limit curve of the bucket starting at bucket, at its
// shape in w up to q.Now (the trailing bucket's where it holds fewer than
// minShapeCycles), on fit, priced at the rates.
func (c *windowFitter) curveOf(ctx context.Context, w *learnreplay.CycleWindow, fit *fitted, q slo.PlannerFitQuery,
	bucket time.Time, rates []float64) (*whatifapi.LimitCurve, CurveRecord) {
	start := time.Now()
	rec := CurveRecord{At: q.Now, FitAt: fit.rec.At, Start: bucket, Rates: rates}
	lc, err := c.curveAt(ctx, w, fit, q, bucket, rates, &rec)
	if err != nil {
		rec.Err = err.Error()
		lc = nil
	}
	rec.Cost = time.Since(start)
	return lc, rec
}

// curveAt is curveOf's curve, rec's counts set.
func (c *windowFitter) curveAt(ctx context.Context, w *learnreplay.CycleWindow, fit *fitted, q slo.PlannerFitQuery,
	bucket time.Time, rates []float64, rec *CurveRecord) (*whatifapi.LimitCurve, error) {
	from := q.Now.Add(-whatifapi.DefaultDayPlanStep)
	data, err := w.Recording(from.Add(time.Nanosecond))
	if err != nil {
		return nil, err
	}
	if data == nil {
		return nil, whatifapi.InputErrorf("no cycles")
	}
	cycles, _, err := learnreplay.SeriesWithLatencyFrom(learnreplay.BytesSource(data),
		learnreplay.StateQuery{Namespace: q.Namespace, ModelID: q.ModelID}, fit.v)
	if err != nil {
		return nil, err
	}
	all := slices.DeleteFunc(seriesSamplesOf(cycles), func(x whatifapi.SeriesSample) bool { return !x.At.After(from) || x.At.After(q.Now) })
	shape := slices.DeleteFunc(slices.Clone(all), func(x whatifapi.SeriesSample) bool { return x.At.Before(bucket) })
	rec.Own = len(shape)
	if len(shape) < minShapeCycles {
		shape, rec.Own = all, 0
	}
	if len(shape) == 0 {
		return nil, whatifapi.InputErrorf("no cycles")
	}
	rec.Cycles = len(shape)
	lc, err := fit.plan.Curve(ctx, shape)
	if err != nil {
		return nil, err
	}
	if lc, err = lc.Warm(ctx, rates); err != nil {
		return nil, err
	}
	rec.Priced = lc.Priced()
	return lc, nil
}

// SizeOnFit is slo.PlannerFitter: the trailing five minutes' sized rate looked up
// on the last limit curve, the next job started where one is due.
func (c *windowFitter) SizeOnFit(ctx context.Context, q slo.PlannerFitQuery) (slo.PlannerFitAnswer, bool) {
	start := time.Now()
	jobs := c.runner(ctx)
	jobs.Done(q.Now)
	c.w.Trim(q.Now.Add(-c.windowLen()))
	if b := q.Now.UTC().Truncate(whatifapi.DefaultDayPlanStep); !b.Equal(c.bucket) {
		c.bucket, c.rates = b, nil
	}
	c.rates = append(c.rates, whatifapi.SeriesSample{At: q.Now, Rate: q.Rate, RateKnown: q.RateKnown})
	rate := c.trailing.Note(q.Now, q.Rate, q.RateKnown)
	c.mu.Lock()
	fit, made := c.fit, c.curve
	c.mu.Unlock()
	// A replay runs the job here (replayJobs); a goroutine does not.
	t0 := time.Now()
	c.schedule(jobs, q, fit, made, rate)
	ans := slo.PlannerFitAnswer{Sized: rate}
	if _, ok := jobs.(*replayJobs); ok {
		ans.Job = time.Since(t0)
	}
	if made == nil {
		ans.Lookup = time.Since(start) - ans.Job
		return ans, false
	}
	ans.FitAt, ans.From, ans.Cycles, ans.FitCost = made.fit.rec.At, made.fit.rec.From, made.fit.rec.Cycles, made.fit.rec.Cost
	ans.CurveStart, ans.CurveCycles = made.rec.Start, made.rec.Own
	got, err := made.c.Count(ctx, rate)
	switch {
	case whatifapi.ErrCurveMiss(err) && got.Status != "":
		// The next rate priced up, or above them all the highest scaled to
		// the rate: asks no fewer than the rate needs.
		c.missed, ans.Miss = rate, true
		readCount(&ans, got, made.c)
	case whatifapi.ErrCurveMiss(err):
		c.missed, ans.Miss = rate, true
		if l := c.last; l != nil {
			ans.Decode, ans.Prefill, ans.Source, ans.Trusted, ans.Band, ans.Status = l.Decode, l.Prefill, l.Source, l.Trusted, l.Band, l.Status
		}
	case err == nil:
		readCount(&ans, got, made.c)
		if ans.Decode > 0 {
			last := ans
			c.last = &last
		}
	}
	ans.Lookup = time.Since(start) - ans.Job
	return ans, ans.Decode > 0
}

// schedule starts the job due, if the last has ended: a fit at the first
// cycle of each fit slot (and every cycle until the first fit), with the
// current bucket's curve on it; else, where the bucket has cycles the last
// curve did not read or a rate it could not place, the bucket's curve at
// its shape so far, on the last fit.
func (c *windowFitter) schedule(jobs fitJobs, q slo.PlannerFitQuery, fit *fitted, made *curveMade, rate float64) {
	slot := q.Now.UTC().Truncate(c.fitEvery())
	bucket := c.bucket
	rates := make([]float64, 0, len(warmFactors)+1)
	for _, f := range warmFactors {
		rates = append(rates, rate*f)
	}
	if c.missed > 0 {
		rates = append(rates, c.missed)
	}
	if fit == nil || !slot.Equal(c.fitSlot) {
		w := c.w.Snapshot()
		if jobs.Start(q.Now, func(ctx context.Context) func() {
			f, rec := c.fitOf(ctx, w, q.Now)
			var lc *whatifapi.LimitCurve
			var crec CurveRecord
			if f != nil {
				lc, crec = c.curveOf(ctx, w, f, q, bucket, rates)
			}
			return func() {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.Fits = append(c.Fits, rec)
				if f == nil {
					return
				}
				c.fit = f
				c.Curves = append(c.Curves, crec)
				if lc != nil {
					c.curve = &curveMade{c: lc, fit: f, rec: crec}
				}
			}
		}) {
			c.fitSlot, c.missed = slot, 0
		}
		return
	}
	if made != nil && made.fit == fit && made.rec.Start.Equal(bucket) && made.rec.Own >= len(c.rates) && c.missed == 0 {
		return
	}
	w := c.w.Snapshot()
	if jobs.Start(q.Now, func(ctx context.Context) func() {
		lc, crec := c.curveOf(ctx, w, fit, q, bucket, rates)
		return func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.Curves = append(c.Curves, crec)
			if lc != nil {
				c.curve = &curveMade{c: lc, fit: fit, rec: crec}
			}
		}
	}) {
		c.missed = 0
	}
}

// readCount sets ans from a curve's count.
func readCount(ans *slo.PlannerFitAnswer, got whatifapi.CurveCount, lc *whatifapi.LimitCurve) {
	ans.Status = got.Status
	if got.Status != whatifapi.BucketSized {
		return
	}
	ans.Decode, ans.Prefill = got.Decode, got.Prefill
	ans.Source, ans.Trusted = slo.PlannerFitFull, true
	if got.Fallback {
		ans.Source, ans.Trusted, ans.Band = slo.PlannerFitFallback, false, got.Band
	}
	if slices.Contains(lc.Flags, whatifapi.FlagTPOTNotPriced) {
		ans.Trusted = false
	}
}
