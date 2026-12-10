package whatifapi

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A day plan's bucket that measured its TPOT prices decode held to that
// measurement (Knobs.TPOTScale), against the model's own TPOT at the decode
// fleet that ran in it: decode's model is checked at the count that ran,
// not only at the window's line. The negative control is no scale: every
// bucket's decode is priced as the line stands, and a live window whose
// line read 9.7 ms at the 11 decode pods that ran and measured 10.6 ms was
// sized at 8 against that measured TPOT set as the target.
func TestDayPlan_ABucketIsHeldToItsOwnMeasuredTPOT(t *testing.T) {
	s, e := mainEntry(t, false)
	// The router's mean TPOT rises through the window, so each bucket
	// measures its own.
	for i := range e.latency {
		if l := e.latency[i].Router; l != nil {
			c := *l
			c.TPOTCountRate = max(c.TTFTCountRate, 1)
			c.TPOTSumRate = c.TPOTCountRate * 0.01 * (1 + float64(i)/float64(len(e.latency)))
			e.latency[i].Router = &c
		}
	}
	r := s.resolver.(*stubResolver)
	var mu sync.Mutex
	var scales []float64
	anchored := map[int]bool{}
	r.onFleet = func(k Knobs) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case k.TPOTScale > 0:
			scales = append(scales, k.TPOTScale)
		case k.Prefill == 1 && k.TTFTAnchor == nil:
			anchored[k.Decode] = true
		}
	}
	plan := func(slo *SLORequest) DayPlanResponse {
		body, err := s.dayPlan(context.Background(), DayPlanRequest{InputsID: e.id, SLO: slo})
		require.NoError(t, err)
		var out DayPlanResponse
		require.NoError(t, json.Unmarshal(body, &out))
		return out
	}
	out := plan(&SLORequest{TTFT: &Objective{Statistic: "mean", Target: f64(3)}, TPOT: &Objective{Statistic: "mean", Target: f64(0.02)}})
	distinct := map[float64]bool{}
	for _, v := range scales {
		distinct[v] = true
	}
	require.Greater(t, len(distinct), 1, "each bucket measured its own TPOT, so each holds decode to its own scale")
	sized := 0
	for _, b := range out.Buckets {
		if b.Actual == nil || b.Actual.Decode < 1 || b.Status == BucketTooLittleData {
			continue
		}
		sized++
		assert.True(t, anchored[b.Actual.Decode], "the bucket at %s held decode at another fleet than the %d decode replicas that ran", b.Start, b.Actual.Decode)
	}
	require.Positive(t, sized)
}
