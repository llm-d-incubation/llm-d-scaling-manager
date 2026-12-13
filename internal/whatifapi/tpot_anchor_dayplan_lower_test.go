package whatifapi

import (
	"context"
	"encoding/json"
	"math"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// A day plan's bucket held to the router's R_q, read inside a bucket too
// wide to place the p90, hands the pricer that bucket's lower edge over
// the mean beside it (Knobs.TPOTRatioAnchorLower): the day plan's own
// path, not a ratio built by hand. The serve side turns it into the
// anchored ratio's Lower (TestServeTPOTRatioAnchorKeepsTheBucketsLowerEdge),
// where a p90 target under the floor but over that edge is unresolved. The
// negative control is the edge dropped on the way: at e61f8b397 every 12 ms
// p90 slot of the live P/D day read "not reachable by adding replicas".
func TestDayPlan_ABucketsRouterRatioCarriesItsLowerEdge(t *testing.T) {
	s, e := mainEntry(t, false)
	means := map[float64]bool{}
	for i := range e.latency {
		if l := e.latency[i].Router; l != nil {
			c := *l
			c.TPOTCountRate = max(c.TTFTCountRate, 1)
			mean := 0.01 * (1 + float64(i)/float64(len(e.latency)))
			means[mean] = true
			c.TPOTSumRate = c.TPOTCountRate * mean
			// Every request in one 5-30 ms bucket: too wide to place a p90.
			c.TPOTBuckets = []domain.LatencyBucket{{UpperBound: 0.005, Rate: 0}, {UpperBound: 0.030, Rate: c.TPOTCountRate},
				{UpperBound: math.Inf(1), Rate: c.TPOTCountRate}}
			e.latency[i].Router = &c
		}
	}
	r := s.resolver.(*stubResolver)
	r.scaledSteps = true
	var mu sync.Mutex
	held, edged := 0, 0
	r.onFleet = func(k Knobs) {
		mu.Lock()
		defer mu.Unlock()
		if !(k.TPOTRatioAnchor > 0) {
			return
		}
		held++
		lo := k.TPOTRatioAnchorLower
		if !(lo > 0) {
			return
		}
		edged++
		assert.Less(t, lo, k.TPOTRatioAnchor, "the lower edge is under the ratio read inside the bucket")
		// The 5 ms lower edge over one of the router's means.
		mean := 0.005 / lo
		found := false
		for m := range means {
			if math.Abs(m-mean) <= 1e-9*m {
				found = true
			}
		}
		assert.True(t, found, "lower edge %v is 5 ms over a mean the router read (%v ms)", lo, 1000*mean)
	}
	body, err := s.dayPlan(context.Background(), DayPlanRequest{InputsID: e.id,
		SLO: &SLORequest{TTFT: &Objective{Statistic: "mean", Target: f64(3)}, TPOT: &Objective{Statistic: "p90", Target: f64(0.04)}}})
	require.NoError(t, err)
	var out DayPlanResponse
	require.NoError(t, json.Unmarshal(body, &out))
	require.Positive(t, held, "a bucket whose router could not place its p90 holds it to the router's ratio")
	assert.Equal(t, held, edged, "every fleet held to the router's ratio carries its bucket's lower edge")
}
