package whatifapi

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A bucket the window cuts into counts for the span its samples cover, not
// for a whole step. A window from 10:03:15 has 7 cycles of 15 s in its
// 10:00 bucket; with 2 prefill and 2 decode serving in it and in a full
// bucket of 20 cycles beside it, each role had 2 x (1m45s + 5m) = 0.225
// replica-hours, not 2 x 10m = 0.333. A sized bucket's need, and the
// GPU-hours, are weighed the same way.
func TestSummaryWeighsAPartialBucketByItsSpan(t *testing.T) {
	res, err := (&stubResolver{}).Resolve(t.Context(), InputsRequest{})
	require.NoError(t, err)
	t0 := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	res.Series = slices.Concat(shaped(t0, 2, 1000)[13:], shaped(t0.Add(5*time.Minute), 2, 1000))
	p, err := DayPlan(t.Context(), res, DayPlanRequest{}, "schema-v3")
	require.NoError(t, err)
	require.Len(t, p.Buckets, 2)
	require.Equal(t, 7, p.Buckets[0].Samples)
	span := (105*time.Second + 5*time.Minute).Hours()
	s := p.Summary
	assert.InDelta(t, 2*span, s.HadReplicaHoursAll.Decode, 1e-9)
	require.NotNil(t, s.HadReplicaHoursAll.Prefill)
	assert.InDelta(t, 2*span, *s.HadReplicaHoursAll.Prefill, 1e-9)
	if s.HadReplicaHours != nil {
		assert.InDelta(t, 2*span, s.HadReplicaHours.Decode, 1e-9)
		var want float64
		for _, b := range p.Buckets {
			if b.Needed != nil {
				want += float64(b.Needed.Decode) * min(time.Duration(b.Samples)*15*time.Second, 5*time.Minute).Hours()
			}
		}
		assert.InDelta(t, want, s.NeededReplicaHours.Decode, 1e-9)
	}
	if s.GPUsPerReplica != nil && s.HadGPUHoursAll != nil {
		g := s.GPUsPerReplica
		assert.InDelta(t, 2*span*float64(g.Prefill+g.Decode), *s.HadGPUHoursAll, 1e-9)
	}

	res.Series = slices.Concat(shaped(t0, 2, 1000), shaped(t0.Add(5*time.Minute), 2, 1000))
	p, err = DayPlan(t.Context(), res, DayPlanRequest{}, "schema-v3")
	require.NoError(t, err)
	assert.InDelta(t, 2*(10*time.Minute).Hours(), p.Summary.HadReplicaHoursAll.Decode, 1e-9, "full buckets are the step")
}
