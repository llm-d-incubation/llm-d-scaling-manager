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
	fit.refit(context.Background(), last)
	require.NotNil(t, fit.fit, "fitted: %+v", fit.Fits)
	assert.Equal(t, len(series), fit.Fits[0].Cycles)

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
		got, err := fit.fit.plan.Bucket(context.Background(), in)
		require.NoError(t, err, b.Start)
		assert.Equal(t, b.Status, got.Status, b.Start)
		assert.Equal(t, b.SizedRate, got.SizedRate, b.Start)
		assert.Equal(t, b.Needed, got.Needed, b.Start)
		if b.Status == whatifapi.BucketSized {
			sized++
		}
	}
	assert.Positive(t, sized, "the golden's plan sizes some bucket")
}

// The schedule: a fit at once, then again every warm interval while the
// last count was not trusted, and only every fit interval once it was; a
// failed fit is not tried again within the warm interval.
func TestWindowFitter_FitsOftenUntilTrusted(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	c := &windowFitter{}
	assert.True(t, c.due(t0), "no fit yet")
	c.tried = t0
	assert.False(t, c.due(t0.Add(30*time.Second)), "a failed fit waits the warm interval")
	assert.True(t, c.due(t0.Add(defaultWarmFitEvery)))
	c.fit = &fitted{rec: FitRecord{At: t0}}
	assert.True(t, c.due(t0.Add(defaultWarmFitEvery)), "untrusted: again after the warm interval")
	c.fit.trusted = true
	assert.False(t, c.due(t0.Add(defaultWarmFitEvery)), "trusted: not before the fit interval")
	assert.False(t, c.due(t0.Add(defaultFitEvery-time.Second)))
	assert.True(t, c.due(t0.Add(defaultFitEvery)))
}
