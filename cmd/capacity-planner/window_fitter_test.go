package main

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// fitterGolden is the learner golden the fitter's tests read: a P/D fleet
// whose day plan sizes decode on some buckets.
var fitterGolden = filepath.Join("..", "..", "internal", "engines", "analyzers", "learnreplay", "testdata", "goldens", "pd-restart", "recording.jsonl.gz")

// The fitter's count is the day plan's by construction: fitted on a window
// holding the whole recording, each bucket of the day plan of that
// recording, its own cycles sized on the fit (whatifapi.DayPlanFit), needs
// the fleet the day plan says it needs, on every bucket it sized, with the
// same status where it did not.
func TestWindowFitter_SizesABucketAsTheDayPlan(t *testing.T) {
	args := []string{"--ttft", "8s@p90", "--tpot", "20ms", "--no-self-check"}
	var plan *whatifapi.DayPlanResponse
	var series []whatifapi.SeriesSample
	keep, keepRes := planDay, resolveDay
	planDay = func(ctx context.Context, res *whatifapi.Resolved, req whatifapi.DayPlanRequest, v string) (*whatifapi.DayPlanResponse, error) {
		p, err := keep(ctx, res, req, v)
		plan, series = p, res.Series
		return p, err
	}
	defer func() { planDay, resolveDay = keep, keepRes }()
	_ = runDayPlan(context.Background(), append([]string{"--recording", fitterGolden, "-o", "json"}, args...), io.Discard, io.Discard)
	require.NotNil(t, plan, "the day plan")

	fit, err := newWindowFitter(args)
	require.NoError(t, err)
	src, err := openRecording(fitterGolden, true)
	require.NoError(t, err)
	defer func() { _ = src.Close() }()
	rc, err := src.open()
	require.NoError(t, err)
	data, err := io.ReadAll(rc)
	require.NoError(t, err)
	s := learnrec.NewScanner(bytes.NewReader(data))
	for s.Scan() {
		fit.Add(s.Event())
	}
	require.NoError(t, s.Err())
	last := series[len(series)-1].At
	fit.window = 24 * time.Hour
	fitted, rec := fit.fitOf(context.Background(), &fit.w, last)
	require.NotNil(t, fitted, "fitted: %+v", rec)
	assert.Equal(t, len(series), rec.Cycles)

	sized := 0
	for _, b := range plan.Buckets {
		var in []whatifapi.SeriesSample
		for _, x := range series {
			if !x.At.Before(b.Start) && x.At.Before(b.Start.Add(time.Duration(plan.Step*float64(time.Second)))) {
				in = append(in, x)
			}
		}
		if len(in) == 0 {
			continue
		}
		got, err := fitted.plan.Bucket(context.Background(), in)
		require.NoError(t, err, b.Start)
		assert.Equal(t, b.Status, got.Status, b.Start)
		assert.Equal(t, b.SizedRate, got.SizedRate, b.Start)
		assert.Equal(t, b.Needed, got.Needed, b.Start)
		if b.Status != whatifapi.BucketSized {
			continue
		}
		sized++
		// The limit curve at the bucket's own shape, priced at its rate,
		// gives the day plan's count at that rate: the lookup is the plan.
		rate := *b.SizedRate
		assert.InDelta(t, rate, whatifapi.P95ModulationRate(in), 1e-12, "the lookup's statistic is the bucket's, %s", b.Start)
		lc, err := fitted.plan.Curve(context.Background(), in)
		require.NoError(t, err, b.Start)
		lc, err = lc.Warm(context.Background(), []float64{rate})
		require.NoError(t, err, b.Start)
		cc, err := lc.Count(context.Background(), rate)
		require.NoError(t, err, b.Start)
		assert.Equal(t, whatifapi.BucketSized, cc.Status, b.Start)
		assert.Equal(t, b.Needed.Decode, cc.Decode, b.Start)
		if b.Needed.Prefill != nil {
			assert.Equal(t, *b.Needed.Prefill, cc.Prefill, b.Start)
		}
	}
	assert.Positive(t, sized, "the golden's plan sizes some bucket")
}

// A replayed job is published at the first cycle at or after its start
// plus what it took, and no other starts before then.
func TestReplayJobs_PublishesAfterItsCost(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	r := &replayJobs{ctx: context.Background()}
	published := false
	require.True(t, r.Start(t0, func(context.Context) func() {
		time.Sleep(20 * time.Millisecond)
		return func() { published = true }
	}))
	assert.False(t, r.Start(t0, func(context.Context) func() { return func() {} }), "one job at a time")
	r.Done(t0.Add(time.Millisecond))
	assert.False(t, published, "not before its cost")
	r.Done(t0.Add(time.Second))
	assert.True(t, published)
	assert.True(t, r.Start(t0.Add(time.Second), func(context.Context) func() { return func() {} }), "free again")
}

// countJobs counts the jobs started and runs none.
type countJobs struct{ n int }

func (j *countJobs) Start(time.Time, func(context.Context) func()) bool { j.n++; return true }
func (*countJobs) Done(time.Time)                                       {}

// The schedule: a fit on every cycle until there is one, then one at the
// first cycle of each fit slot, whether its counts are trusted or not; on
// the cycles between, a curve where the bucket has cycles the last curve
// did not read, or a rate it could not place.
func TestWindowFitter_Schedule(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	j := &countJobs{}
	c := &windowFitter{jobs: j}
	q := func(at time.Time) slo.PlannerFitQuery { return slo.PlannerFitQuery{Now: at} }
	step := func(at time.Time, fit *fitted, made *curveMade) {
		c.bucket = at.UTC().Truncate(whatifapi.DefaultDayPlanStep)
		c.rates = append(c.rates, whatifapi.SeriesSample{At: at})
		c.schedule(j, q(at), fit, made, 1)
	}
	step(t0, nil, nil)
	step(t0.Add(15*time.Second), nil, nil)
	assert.Equal(t, 2, j.n, "a fit each cycle until the first")
	f := &fitted{rec: FitRecord{At: t0}}
	made := &curveMade{fit: f, rec: CurveRecord{Start: t0, Own: 99}}
	step(t0.Add(30*time.Second), f, made)
	assert.Equal(t, 2, j.n, "nothing due: the fit's slot, a curve that read every cycle")
	made.rec.Own = 1
	step(t0.Add(45*time.Second), f, made)
	assert.Equal(t, 3, j.n, "a curve for the bucket's new cycles")
	c.missed, made.rec.Own = 2, 99
	step(t0.Add(50*time.Second), f, made)
	assert.Equal(t, 4, j.n, "a curve for a rate it could not place")
	assert.Zero(t, c.missed)
	before := c.fitSlot
	step(t0.Add(defaultFitEvery), f, made)
	assert.Equal(t, 5, j.n)
	assert.True(t, c.fitSlot.After(before), "a fit at the next slot, though the fit is trusted")
}

// Each cycle is sized at the trailing five minutes' rate, the day plan's
// statistic over a bucket's span: a bucket's first cycle is not sized at its
// own rate alone, and its last is sized at the bucket's, as the day plan
// sizes it.
func TestWindowFitter_SizesTheTrailingFiveMinutes(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	c := &windowFitter{jobs: &countJobs{}}
	var prev, cur []whatifapi.SeriesSample
	var got slo.PlannerFitAnswer
	for i := range 40 {
		at := t0.Add(time.Duration(i) * 15 * time.Second)
		rate := 10 + float64(i%3)
		if i >= 20 {
			rate = 30 + float64(i%4)
		}
		s := whatifapi.SeriesSample{At: at, Rate: rate, RateKnown: true}
		if i < 20 {
			prev = append(prev, s)
		} else {
			cur = append(cur, s)
		}
		got, _ = c.SizeOnFit(context.Background(), slo.PlannerFitQuery{Now: at, Rate: rate, RateKnown: true})
		if i == 20 {
			trailing := append(append([]whatifapi.SeriesSample{}, prev[1:]...), s)
			assert.InDelta(t, whatifapi.P95ModulationRate(trailing), got.Sized, 1e-12, "the first cycle reads the trailing five minutes")
			assert.Less(t, got.Sized, 30.0, "not the cycle's own rate")
		}
	}
	assert.InDelta(t, whatifapi.P95ModulationRate(cur), got.Sized, 1e-12, "the bucket's last cycle reads the bucket")
}
