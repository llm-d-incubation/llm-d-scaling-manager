package whatifapi

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// servedBucket is a C3-like lab bucket: 2 decode pods serving 7.5 to 8 r/s,
// every request served, none preempted, and a day question with a p90 TPOT
// target of 22 ms; measured is the router's p90 over the bucket, 20 ms.
func servedBucket() ([]SeriesSample, *dayQuestion, *tpotMeasured) {
	at := time.Unix(1_800_000_000, 0)
	samples := make([]SeriesSample, 0, 3)
	for i, r := range []float64{7.8, 7.5, 8.0} {
		samples = append(samples, SeriesSample{At: at.Add(time.Duration(i) * time.Minute), Rate: r, RateKnown: true, EngineRate: r,
			Decode: 2, DecodeReplicas: 2, DecodePreemptionKnown: true})
	}
	q := &dayQuestion{sc: Scenario{TPOT: &ResolvedObjective{Statistic: "p90", Target: 0.022}}, k: Knobs{TPOTPercentile: 0.9}}
	return samples, q, &tpotMeasured{seconds: 0.020, statistic: 0.9}
}

// A bucket served stably holds decode's knee to the least rate it served at
// the count that ran; any sign it was not served stably holds none: a
// sequence preempted, preemptions unread, under 98% of the arrivals served
// over the bucket, under 90% at one cycle, the router queueing over 20 or
// growing, a pod not serving, the decode count moving, the TPOT
// over its target, or a percentile that fell back to the mean with no ratio
// of the router's to hold it to.
func TestBucketServedRate_OnlyWhereTheBucketServedStably(t *testing.T) {
	samples, q, m := servedBucket()
	assert.Equal(t, whatif.ServedRate{Replicas: 2, Rate: 7.5}, q.bucketServedRate(samples, m), "the least rate the 2 pods served")

	// A mean that stands in for the p90, held to the router's own ratio.
	assert.Equal(t, 2, q.bucketServedRate(samples, &tpotMeasured{seconds: 0.017, ratio: 1.2}).Replicas, "0.017 x 1.2 is under 22 ms")
	for name, mut := range map[string]func([]SeriesSample, *tpotMeasured) *tpotMeasured{
		"preempted":         func(s []SeriesSample, m *tpotMeasured) *tpotMeasured { s[1].DecodePreemptionRate = 0.2; return m },
		"preemption unread": func(s []SeriesSample, m *tpotMeasured) *tpotMeasured { s[1].DecodePreemptionKnown = false; return m },
		"under 98% served over the bucket": func(s []SeriesSample, m *tpotMeasured) *tpotMeasured {
			for i := range s {
				s[i].EngineRate = 0.97 * s[i].Rate
			}
			return m
		},
		"under 90% at one cycle": func(s []SeriesSample, m *tpotMeasured) *tpotMeasured { s[2].EngineRate = 0.89 * s[2].Rate; return m },
		"an engine rate unread":  func(s []SeriesSample, m *tpotMeasured) *tpotMeasured { s[1].EngineRate = math.NaN(); return m },
		"router queue over 20": func(s []SeriesSample, m *tpotMeasured) *tpotMeasured {
			s[0].RouterQueued, s[0].RouterQueue = true, 21
			return m
		},
		"router queue growing": func(s []SeriesSample, m *tpotMeasured) *tpotMeasured {
			for i, n := range []int64{1, 4, 8} {
				s[i].RouterQueued, s[i].RouterQueue = true, n
			}
			return m
		},
		"a pod not serving": func(s []SeriesSample, m *tpotMeasured) *tpotMeasured { s[0].DecodeNotServing = 1; return m },
		"the count moved":   func(s []SeriesSample, m *tpotMeasured) *tpotMeasured { s[2].Decode = 3; return m },
		"TPOT over target": func(_ []SeriesSample, _ *tpotMeasured) *tpotMeasured {
			return &tpotMeasured{seconds: 0.0225, statistic: 0.9}
		},
		"mean, no ratio": func(_ []SeriesSample, _ *tpotMeasured) *tpotMeasured { return &tpotMeasured{seconds: 0.017} },
		"no measurement": func(_ []SeriesSample, _ *tpotMeasured) *tpotMeasured { return nil },
	} {
		s, q, m := servedBucket()
		m = mut(s, m)
		assert.Zero(t, q.bucketServedRate(s, m), name)
	}
}

// A router queue that holds a few requests and does not grow is the flow
// control's own hold, not arrivals running ahead of the engines: the bucket
// still served its rate stably. This is the lab's C3/C4 shape: 20 cycles at
// 2 decode pods, the router holding 0 to 17 requests, flat. A queue past 20
// at any cycle, or one whose last third's mean is more than 2 over its
// first third's, holds no served rate.
func TestBucketServedRate_ASmallStableRouterQueueStillServes(t *testing.T) {
	_, q, m := servedBucket()
	at := time.Unix(1_800_000_000, 0)
	bucket := func(queue []int64) []SeriesSample {
		out := make([]SeriesSample, len(queue))
		for i, n := range queue {
			r := 7.5 + 0.05*float64(i%4)
			out[i] = SeriesSample{At: at.Add(time.Duration(i) * 15 * time.Second), Rate: r, RateKnown: true, EngineRate: r,
				Decode: 2, DecodeReplicas: 2, DecodePreemptionKnown: true, RouterQueued: n > 0, RouterQueue: n}
		}
		return out
	}
	flat := []int64{0, 4, 17, 2, 0, 6, 11, 3, 0, 9, 16, 1, 0, 5, 12, 2, 0, 7, 10, 3}
	got := q.bucketServedRate(bucket(flat), m)
	assert.Equal(t, whatif.ServedRate{Replicas: 2, Rate: 7.5}, got, "a queue of 0 to 17, flat")

	over := slices.Clone(flat)
	over[10] = 21
	assert.Zero(t, q.bucketServedRate(bucket(over), m), "21 at one cycle")

	rising := make([]int64, 21)
	for i := range rising {
		rising[i] = int64(i) / 2
	}
	// First third 0-3 (mean 1.29), last 7-10 (mean 8.29): rising.
	assert.Zero(t, q.bucketServedRate(bucket(rising), m), "a queue growing by 7")
}

// The share served is the bucket's: the engines' rate and the arrivals' are
// read over different windows, so a quiet C3/C4-like window (20 cycles, the
// router holding 0 to 10 requests, every request at its TPOT target) reads
// a cycle or two a few percent under the arrivals and the next ones over.
// Two short cycles at 0.97 hold the served rate; a backlog, the engines
// completing 96% of the arrivals cycle after cycle, holds none, and nor
// does one cycle at 0.85, however the rest read.
func TestBucketServedRate_TheShareServedIsTheWindows(t *testing.T) {
	_, q, m := servedBucket()
	at := time.Unix(1_800_000_000, 0)
	queue := []int64{0, 4, 10, 2, 0, 6, 9, 3, 0, 8, 10, 1, 0, 5, 9, 2, 0, 7, 10, 3}
	window := func(share func(i int) float64) []SeriesSample {
		out := make([]SeriesSample, len(queue))
		for i, n := range queue {
			r := 7.5 + 0.05*float64(i%4)
			out[i] = SeriesSample{At: at.Add(time.Duration(i) * 15 * time.Second), Rate: r, RateKnown: true, EngineRate: share(i) * r,
				Decode: 2, DecodeReplicas: 2, DecodePreemptionKnown: true, RouterQueued: n > 0, RouterQueue: n}
		}
		return out
	}
	quiet := func(i int) float64 {
		switch i {
		case 6, 13:
			return 0.97 // the two short cycles
		case 7, 14:
			return 1.03 // the next cycle reads what the short one missed
		}
		return 1
	}
	assert.Equal(t, whatif.ServedRate{Replicas: 2, Rate: 7.5}, q.bucketServedRate(window(quiet), m), "two cycles at 0.97 in a quiet window")
	assert.Zero(t, q.bucketServedRate(window(func(int) float64 { return 0.96 }), m), "a backlog: 96% served at every cycle")
	assert.Zero(t, q.bucketServedRate(window(func(i int) float64 {
		if i == 9 {
			return 0.85
		}
		return 1.01
	}), m), "one cycle at 0.85")
}

// The day plan prices a bucket served stably with its decode knee held to
// that rate (Knobs.DecodeServed), at every count it prices, and flags the
// bucket; one whose decode pods preempted sequences is priced as before.
func TestDayPlan_ABucketServedStablyHoldsDecodesKnee(t *testing.T) {
	run := func(preempt float64) (DayPlanResponse, []whatif.ServedRate) {
		s, e := mainEntry(t, false)
		for i := range e.series {
			x := &e.series[i]
			x.RateKnown, x.EngineRate, x.DecodePreemptionKnown, x.DecodePreemptionRate = true, x.Rate, true, preempt
			x.DecodeNotServing, x.RouterQueued = 0, false
		}
		for i := range e.latency {
			if l := e.latency[i].Router; l != nil {
				c := *l
				c.TPOTCountRate = max(c.TTFTCountRate, 1)
				c.TPOTSumRate = c.TPOTCountRate * 0.01
				e.latency[i].Router = &c
			}
		}
		r := s.resolver.(*stubResolver)
		var mu sync.Mutex
		var served []whatif.ServedRate
		r.onFleet = func(k Knobs) {
			mu.Lock()
			defer mu.Unlock()
			if k.DecodeServed.Replicas > 0 && !slices.Contains(served, k.DecodeServed) {
				served = append(served, k.DecodeServed)
			}
		}
		body, err := s.dayPlan(context.Background(), DayPlanRequest{InputsID: e.id,
			SLO: &SLORequest{TTFT: &Objective{Statistic: "mean", Target: f64(3)}, TPOT: &Objective{Statistic: "mean", Target: f64(0.02)}}})
		require.NoError(t, err)
		var out DayPlanResponse
		require.NoError(t, json.Unmarshal(body, &out))
		return out, served
	}
	out, served := run(0)
	require.NotEmpty(t, served, "a bucket served stably holds decode's knee to its rate")
	flagged := 0
	for _, b := range out.Buckets {
		if slices.Contains(b.Flags, FlagDecodeServedFloor) {
			flagged++
			require.NotNil(t, b.Actual)
		}
	}
	assert.Positive(t, flagged, "the buckets held say so")

	out, served = run(0.5)
	assert.Empty(t, served, "decode pods that preempted sequences hold no knee")
	for _, b := range out.Buckets {
		assert.NotContains(t, b.Flags, FlagDecodeServedFloor)
	}
}
