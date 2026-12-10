package whatifapi

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A day plan's bucket that measured its TTFT is priced held to that
// measurement, on the fleet that ran in it: the TTFT fallback's band at a
// bucket of the past is the error measured there, not at the window's end.
// Held to the window's latest bucket, a bucket whose TTFT differed was sized
// against another bucket's error, and on a live window the plan asked for 3
// prefill pods where 5 ran and met the mean TTFT set as the target.
func TestDayPlan_ABucketIsHeldToItsOwnMeasuredTTFT(t *testing.T) {
	s, e := mainEntry(t, false)
	// The router's mean TTFT rises through the window, so each bucket
	// measures its own.
	for i := range e.latency {
		if l := e.latency[i].Router; l != nil {
			c := *l
			c.TTFTSumRate *= 1 + float64(i)/float64(len(e.latency))
			e.latency[i].Router = &c
		}
	}
	r := s.resolver.(*stubResolver)
	var mu sync.Mutex
	anchors := map[float64][]Knobs{}
	r.onFleet = func(k Knobs) {
		if k.TTFTAnchor == nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		anchors[k.TTFTAnchor.Seconds] = append(anchors[k.TTFTAnchor.Seconds], k.TTFTAnchor.At)
	}
	body, err := s.dayPlan(context.Background(), DayPlanRequest{InputsID: e.id,
		SLO: &SLORequest{TTFT: &Objective{Statistic: "mean", Target: f64(3)}}})
	require.NoError(t, err)
	var out DayPlanResponse
	require.NoError(t, json.Unmarshal(body, &out))
	measured := map[float64]bool{}
	for _, b := range out.Buckets {
		if b.MeasuredTTFT == nil || b.Actual == nil || b.Actual.Prefill < 1 || b.Actual.Decode < 1 || b.Status == BucketTooLittleData {
			continue
		}
		measured[*b.MeasuredTTFT] = true
		mu.Lock()
		at, ok := anchors[*b.MeasuredTTFT]
		mu.Unlock()
		if !assert.True(t, ok, "the bucket at %s, measured %.4g s, was priced held to another bucket's TTFT", b.Start, *b.MeasuredTTFT) {
			continue
		}
		found := false
		for _, k := range at {
			found = found || (k.Prefill == b.Actual.Prefill && k.Decode == b.Actual.Decode)
		}
		assert.True(t, found, "the bucket at %s is held on the fleet that ran in it, %d/%d", b.Start, b.Actual.Prefill, b.Actual.Decode)
	}
	require.Greater(t, len(measured), 1, "the window measured more than one TTFT, so a held latest bucket would show")
}
