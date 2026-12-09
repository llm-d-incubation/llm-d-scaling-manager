package whatifapi

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A plan of the latest sizes the window's latest complete bucket alone, as
// the whole window's plan sizes it: the newest bucket, three cycles of the
// usual twenty, is only partly read and is not it. It is another answer,
// under another id.
func TestDayPlanLatestSizesTheLastCompleteBucket(t *testing.T) {
	res, err := (&stubResolver{}).Resolve(t.Context(), InputsRequest{})
	require.NoError(t, err)
	t0 := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	res.Series = slices.Concat(shaped(t0, 2, 1000), shaped(t0.Add(5*time.Minute), 2, 8000), shaped(t0.Add(10*time.Minute), 5.5, 1000),
		shaped(t0.Add(15*time.Minute), 3, 1000)[:3])
	full, err := DayPlan(t.Context(), res, DayPlanRequest{}, "schema-v3")
	require.NoError(t, err)
	require.Len(t, full.Buckets, 4)
	latest, err := DayPlan(t.Context(), res, DayPlanRequest{Latest: true}, "schema-v3")
	require.NoError(t, err)
	require.Len(t, latest.Buckets, 1, "the latest complete bucket alone is sized")
	got, want := latest.Buckets[0], full.Buckets[2]
	assert.Equal(t, want.Start, got.Start, "the newest bucket, 3 cycles of 20, is not complete")
	assert.Equal(t, BucketSized, got.Status)
	require.NotNil(t, got.Needed)
	assert.Equal(t, want.Needed, got.Needed, "sized as the whole window's plan sizes it")
	assert.Equal(t, want.SizedRate, got.SizedRate)
	assert.Equal(t, want.Start, latest.From)
	assert.Equal(t, want.Start.Add(5*time.Minute), latest.To)
	assert.True(t, slices.ContainsFunc(latest.Notes, func(n string) bool { return strings.HasPrefix(n, "LATEST:") }), "%q", latest.Notes)

	e := &inputsEntry{id: "x", doc: res.Inputs, pricer: res.Pricer, series: res.Series}
	qf, err := dayQuestionOf(e, DayPlanRequest{})
	require.NoError(t, err)
	ql, err := dayQuestionOf(e, DayPlanRequest{Latest: true})
	require.NoError(t, err)
	assert.NotEqual(t, contentID("dayplan", qf.key()), contentID("dayplan", ql.key()), "the latest bucket alone is another answer")
}

// The latest complete bucket is the latest that served traffic with at
// least 0.8 of the median cycles; a window with no traffic takes its last
// bucket that holds a cycle.
func TestLatestComplete(t *testing.T) {
	t0 := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		series []SeriesSample
		want   int
	}{
		{"last complete", slices.Concat(shaped(t0, 2, 1000), shaped(t0.Add(5*time.Minute), 2, 1000)), 1},
		{"newest partly read", slices.Concat(shaped(t0, 2, 1000), shaped(t0.Add(5*time.Minute), 2, 1000)[:15]), 0},
		{"newest at 0.8 of the median", slices.Concat(shaped(t0, 2, 1000), shaped(t0.Add(5*time.Minute), 2, 1000)[:16]), 1},
		{"newest served nothing", slices.Concat(shaped(t0, 2, 1000), shaped(t0.Add(5*time.Minute), 0, 1000)), 0},
		{"no traffic", slices.Concat(shaped(t0, 0, 1000), shaped(t0.Add(5*time.Minute), 0, 1000)[:2]), 1},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, latestComplete(bucketize(c.series, 5*time.Minute)), c.name)
	}
}
