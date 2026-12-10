package whatifapi

import (
	"context"
	"encoding/json"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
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
	// The steps the scale holds decode to are priced that much longer.
	r.scaledSteps = true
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

// measuredRouterTPOT is a cycle's router latency at count requests a second
// over a 300 s window, mean TPOT mean, its per-request TPOT histogram with
// every request in one bucket from lo to hi seconds.
func measuredRouterTPOT(count, mean, lo, hi float64) LatencySample {
	return LatencySample{Router: &domain.RouterLatency{WindowSeconds: 300, TPOTCountRate: count, TPOTSumRate: count * mean,
		TPOTBuckets: []domain.LatencyBucket{{UpperBound: lo, Rate: 0}, {UpperBound: hi, Rate: count}, {UpperBound: math.Inf(1), Rate: count}}}}
}

// tpotBucketAt is a bucket of two cycles at 5.4 and 6.1 r/s, the last at
// at, and a day question with a p90 TPOT target.
func tpotBucketAt(at time.Time) ([]SeriesSample, *dayQuestion) {
	samples := []SeriesSample{{At: at.Add(-time.Minute), Rate: 5.4}, {At: at, Rate: 6.1}}
	return samples, &dayQuestion{sc: Scenario{TPOT: &ResolvedObjective{Statistic: "p90", Target: 0.022}}, k: Knobs{TPOTPercentile: 0.9}}
}

// A bucket's TPOT is measured at the target's statistic where the router
// places it, and at its mean where the percentile's histogram bucket is too
// wide to place it: the scale is of decode's steps, not of a statistic. The
// negative control is the scale read at the target's statistic alone: a
// live P/D fleet's p90 fell in the router's 10-15 ms bucket at every
// cycle, so no p90 bucket held decode to what was measured.
func TestMeasuredTPOT_AtTheMeanWhereThePercentileIsUnplaced(t *testing.T) {
	at := time.Unix(1796887800, 0)
	samples, q := tpotBucketAt(at)
	m := q.measuredTPOT(samples, map[time.Time]LatencySample{at: measuredRouterTPOT(5.7, 0.0106, 0.010, 0.015)})
	require.NotNil(t, m, "a p90 in a 10-15 ms bucket: the mean measures the steps")
	assert.Zero(t, m.statistic)
	assert.InDelta(t, 0.0106, m.seconds, 1e-12)

	m = q.measuredTPOT(samples, map[time.Time]LatencySample{at: measuredRouterTPOT(5.7, 0.0106, 0.0120, 0.0125)})
	require.NotNil(t, m)
	assert.InDelta(t, 0.9, m.statistic, 1e-12, "a p90 the router places is the p90")
}

// A router window that completed more requests a second than any of the
// bucket's cycles saw arrive is draining an earlier load, and no
// measurement of the bucket; fewer is a window where not every request
// reports a TPOT, as on a live P/D fleet. The negative control is a window
// read whatever it completed: a staircase's last bucket fell to 8.6 r/s
// while the window still completed 32 a second, and its 20.8 ms TPOT
// against the model's 2.7 ms at 8.6 r/s held decode to 7.8 times its steps.
func TestMeasuredTPOT_OnlyAtTheBucketsOwnLoad(t *testing.T) {
	at := time.Unix(1796887800, 0)
	samples, q := tpotBucketAt(at)
	q.k.TPOTPercentile = 0
	assert.Nil(t, q.measuredTPOT(samples, map[time.Time]LatencySample{at: measuredRouterTPOT(32.3, 0.0208, 0.010, 0.015)}),
		"the window drained another load than the bucket's")
	assert.NotNil(t, q.measuredTPOT(samples, map[time.Time]LatencySample{at: measuredRouterTPOT(5.7, 0.0106, 0.010, 0.015)}),
		"a window at the bucket's load")
	assert.NotNil(t, q.measuredTPOT(samples, map[time.Time]LatencySample{at: measuredRouterTPOT(4.3, 0.0106, 0.010, 0.015)}),
		"a window where fewer requests reported a TPOT than arrived")
}

// A bucket's TPOT scale is of decode's steps, read only where the fleet that
// ran was under its decode knee, before the scale and after it, and solved
// so the scaled model prices the measured TPOT at that fleet. The negative
// control is the scale read off as measured over modelled at any load: on
// a staircase 2 decode pods past their knee measured 32 ms, and a scale of
// 2.2 held every count to that queue, asking 6 decode pods where 3 meet the
// target; 3 pods draining an overload measured 19.5 ms at 7.4 r/s, and a
// scale of 5 cut their knee under that load, asking 15; 3 pods at 8.3 r/s
// scaled by 1.17 read 7.8 ms where 5.4 was measured.
func TestBucketTPOTScale_OnlyUnderTheKnee(t *testing.T) {
	r := &stubResolver{scaledKnee: true}
	q := &dayQuestion{e: &inputsEntry{pricer: r}}
	// 2 decode replicas, steps s times as long: a knee of 24/s r/s, a mean
	// TPOT of 5s ms over 1 - rate/knee.
	bucket := func(rates ...float64) []SeriesSample {
		out := make([]SeriesSample, 0, len(rates))
		for i, r := range rates {
			out = append(out, SeriesSample{At: time.Unix(int64(60*i), 0), Rate: r, Prefill: 1, Decode: 2})
		}
		return out
	}
	scale := func(samples []SeriesSample, seconds float64) float64 {
		mean := 0.0
		for _, x := range samples {
			mean += x.Rate / float64(len(samples))
		}
		return q.bucketTPOTScale(samples, &tpotMeasured{seconds: seconds}, mean, Knobs{}, nil)
	}
	// At 19 r/s the model reads 24 ms.
	steady := bucket(18, 20)
	for _, measured := range []float64{0.0264, 0.020} {
		s := scale(steady, measured)
		require.Positive(t, s, "%g s measured under the knee", measured)
		fl, err := r.Fleet(Knobs{Prefill: 1, Decode: 2, TPOTScale: s})
		require.NoError(t, err)
		mean, _ := fl.TPOTAt(19)
		v, ok := valueOf(mean)
		require.True(t, ok)
		assert.InEpsilon(t, measured, v, 0.01, "scaled by %.4g, the fleet that ran prices the TPOT it measured", s)
		assert.InDelta(t, 1, s, math.Abs(measured/0.024-1), "the TPOT rises faster than the steps: the scale lies within the ratio %.4g", measured/0.024)
	}
	assert.Zero(t, scale(bucket(22, 25), 0.040), "a cycle at 25 r/s ran past the 24 r/s knee: the TPOT is a queue's")
	assert.Zero(t, scale(steady, 0.2), "every scale that prices 200 ms cuts the knee under the 20 r/s the fleet served at that TPOT")
}
