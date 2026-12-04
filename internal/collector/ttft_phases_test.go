package collector

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// coordinatedResults is what the router queries return for model-a behind a
// coordinator with a prefill-phase EPP and a decode-phase EPP, as a live
// fleet read: 10 requests a second, the decode phase's streamed TTFT 0.45 s
// on average, the prefill phase's calls 1.75 s, and 0.37 s outside the
// EPPs. phases false is the same router with no prefill phase of its own
// and no coordinator: what a single-EPP layout returns.
func coordinatedResults(phases bool) map[string]*source.MetricResult {
	m := func(v float64, more ...string) source.MetricValue {
		l := map[string]string{seriesTargetModelLabel: "model-a", seriesModelLabel: "model-a"}
		for i := 0; i+1 < len(more); i += 2 {
			l[more[i]] = more[i+1]
		}
		return source.MetricValue{Labels: l, Value: v}
	}
	out := map[string]*source.MetricResult{
		registration.QuerySLORouterTTFTBuckets: {Values: []source.MetricValue{
			m(6, "le", "0.5"), m(10, "le", "1"), m(10, "le", "+Inf"),
		}},
		registration.QuerySLORouterTTFTSum:   {Values: []source.MetricValue{m(4.5)}},
		registration.QuerySLORouterTTFTCount: {Values: []source.MetricValue{m(10)}},
		registration.QuerySLORouterTPOTSum:   {Values: []source.MetricValue{m(0.2)}},
		registration.QuerySLORouterTPOTCount: {Values: []source.MetricValue{m(10)}},
	}
	if phases {
		out[registration.QuerySLORouterPrefillPhaseBuckets] = &source.MetricResult{Values: []source.MetricValue{
			m(2, "le", "1.5"), m(10, "le", "2"), m(10, "le", "+Inf"),
		}}
		out[registration.QuerySLORouterPrefillPhaseSum] = &source.MetricResult{Values: []source.MetricValue{m(17.5)}}
		out[registration.QuerySLORouterPrefillPhaseCount] = &source.MetricResult{Values: []source.MetricValue{m(10)}}
		out[registration.QuerySLORouterCoordinatorOverhead] = &source.MetricResult{Values: []source.MetricValue{m(0.37)}}
	}
	return out
}

func collectWith(t *testing.T, results map[string]*source.MetricResult) *domain.RouterLatency {
	t.Helper()
	src := &mockMetricsSource{refreshFunc: func(context.Context, source.RefreshSpec) (map[string]*source.MetricResult, error) {
		return results, nil
	}}
	c := NewReplicaMetricsCollector(src, nil, nil, nil, nil)
	c.BeginCycle()
	defer c.EndCycle()
	c.ReadTTFTInputsIn(map[string]bool{"ns": true})
	return c.CollectRouterLatency(context.Background(), "model-a", "ns")
}

// TestCollectRouterLatency_CoordinatorTTFTIsEndToEnd pins the client's TTFT
// behind a coordinator that exports none of its own: the prefill phase, the
// time outside the EPPs and the decode phase, summed. The parent read the
// decode phase alone, 0.45 s, and a p90 under 1 s.
func TestCollectRouterLatency_CoordinatorTTFTIsEndToEnd(t *testing.T) {
	got := collectWith(t, coordinatedResults(true))
	require.NotNil(t, got)
	require.Greater(t, got.TTFTCountRate, 0.0)
	assert.InDelta(t, 0.45+1.75+0.37, got.TTFTSumRate/got.TTFTCountRate, 1e-9, "the mean is the three means' sum")
	assert.Equal(t, 10.0, got.TTFTCountRate, "counted over the decode phase's streamed requests")
	h, ok := newTestHist(got.TTFTBuckets)
	require.True(t, ok)
	// Within 0.5 s, past the 0.37 s overhead, hardly any; within 1 s at
	// most the prefill phase's first bucket, 2 of 10 spread over [0, 1.5].
	require.Equal(t, 0.5, got.TTFTBuckets[0].UpperBound)
	assert.Less(t, got.TTFTBuckets[0].Rate, 0.01*10)
	assert.Less(t, h.at(1), 0.1*10, "at most the prefill phase's fast fifth can be within 1 s")
	assert.Equal(t, 10.0, h.at(math.Inf(1)))
}

// TestCollectRouterLatency_SingleEPPUnchanged is the negative control: with
// no phase series, the router's TTFT is read as it always was.
func TestCollectRouterLatency_SingleEPPUnchanged(t *testing.T) {
	got := collectWith(t, coordinatedResults(false))
	require.NotNil(t, got)
	assert.Empty(t, got.TTFTSource)
	assert.Equal(t, []domain.LatencyBucket{{UpperBound: 0.5, Rate: 6}, {UpperBound: 1, Rate: 10}, {UpperBound: math.Inf(1), Rate: 10}},
		got.TTFTBuckets)
	assert.Equal(t, 4.5, got.TTFTSumRate)
	assert.Equal(t, 10.0, got.TTFTCountRate)
	assert.Nil(t, got.PrefillPhaseBuckets)
	assert.Nil(t, got.DecodePhaseTTFTBuckets)
	assert.False(t, got.CoordinatorOverheadKnown)
}

// TestCollectRouterLatency_TTFTSources pins what each layout says its TTFT
// was read from, and the phases a combined TTFT keeps.
func TestCollectRouterLatency_TTFTSources(t *testing.T) {
	got := collectWith(t, coordinatedResults(true))
	require.NotNil(t, got)
	assert.Equal(t, domain.TTFTSourceCombinedPhases, got.TTFTSource)
	assert.Equal(t, 17.5, got.PrefillPhaseSumRate)
	assert.Equal(t, 10.0, got.PrefillPhaseCountRate)
	assert.Equal(t, 4.5, got.DecodePhaseTTFTSumRate)
	assert.Equal(t, 10.0, got.DecodePhaseTTFTCountRate)
	assert.Len(t, got.DecodePhaseTTFTBuckets, 3)
	assert.True(t, got.CoordinatorOverheadKnown)
	assert.Equal(t, 0.37, got.CoordinatorOverhead)

	// One EPP serving both phases: the overhead reads, the prefill phase
	// does not, and the TTFT is the decode phase's, said so.
	r := coordinatedResults(true)
	delete(r, registration.QuerySLORouterPrefillPhaseBuckets)
	got = collectWith(t, r)
	assert.Equal(t, domain.TTFTSourceDecodePhase, got.TTFTSource)
	assert.Equal(t, 4.5, got.TTFTSumRate)

	// The coordinator's own TTFT: its label says so, and nothing is
	// combined.
	r = coordinatedResults(true)
	for i := range r[registration.QuerySLORouterTTFTBuckets].Values {
		r[registration.QuerySLORouterTTFTBuckets].Values[i].Labels[registration.TTFTSourceLabel] = domain.TTFTSourceCoordinator
	}
	got = collectWith(t, r)
	assert.Equal(t, domain.TTFTSourceCoordinator, got.TTFTSource)
	assert.Equal(t, 4.5, got.TTFTSumRate)
	assert.Nil(t, got.PrefillPhaseBuckets)

	// No prefill-phase mean: the buckets combine, the mean is none.
	r = coordinatedResults(true)
	delete(r, registration.QuerySLORouterPrefillPhaseCount)
	got = collectWith(t, r)
	assert.Equal(t, domain.TTFTSourceCombinedPhases, got.TTFTSource)
	assert.Zero(t, got.TTFTSumRate)
	assert.Zero(t, got.TTFTCountRate)
}

// TestCombinePhaseBuckets_Convolution pins the sum's law on two uniform
// phases on [0, 1]: triangular on [0, 2], F(0.5) 1/8, F(1) 1/2, F(1.5) 7/8.
func TestCombinePhaseBuckets_Convolution(t *testing.T) {
	prefill := []domain.LatencyBucket{{UpperBound: 1, Rate: 4}, {UpperBound: math.Inf(1), Rate: 4}}
	decode := []domain.LatencyBucket{{UpperBound: 0.5, Rate: 1}, {UpperBound: 1, Rate: 2}, {UpperBound: 1.5, Rate: 2},
		{UpperBound: 2, Rate: 2}, {UpperBound: math.Inf(1), Rate: 2}}
	got := CombinePhaseBuckets(prefill, decode, 0)
	want := map[float64]float64{0.5: 0.125 * 2, 1: 0.5 * 2, 1.5: 0.875 * 2, 2: 2}
	require.Len(t, got, 5)
	for _, b := range got {
		if math.IsInf(b.UpperBound, 1) {
			assert.Equal(t, 2.0, b.Rate)
			continue
		}
		assert.InDelta(t, want[b.UpperBound], b.Rate, 2e-3, "at %g", b.UpperBound)
	}

	// A shift moves the law: with 0.5 added, F(1) is the unshifted F(0.5).
	shifted := CombinePhaseBuckets(prefill, decode, 0.5)
	assert.InDelta(t, 0.125*2, shifted[1].Rate, 2e-3)

	// Mass past the prefill phase's last bound is past every bound.
	tail := []domain.LatencyBucket{{UpperBound: 1, Rate: 2}, {UpperBound: math.Inf(1), Rate: 4}}
	for _, b := range CombinePhaseBuckets(tail, decode, 0) {
		if !math.IsInf(b.UpperBound, 1) {
			assert.LessOrEqual(t, b.Rate, 1.0+1e-9, "at most half within %g", b.UpperBound)
		}
	}

	assert.Nil(t, CombinePhaseBuckets(nil, decode, 0))
	assert.Nil(t, CombinePhaseBuckets(prefill, []domain.LatencyBucket{{UpperBound: math.Inf(1), Rate: 0}}, 0))
}

// testHist reads a cumulative histogram's rate at a bound.
type testHist []domain.LatencyBucket

func newTestHist(b []domain.LatencyBucket) (testHist, bool) { return testHist(b), len(b) > 0 }

// at is the cumulative rate at bound t, linear inside a bucket.
func (h testHist) at(t float64) float64 {
	lo, prev := 0.0, 0.0
	for _, b := range h {
		if t <= b.UpperBound {
			if math.IsInf(b.UpperBound, 1) {
				if math.IsInf(t, 1) {
					return b.Rate
				}
				return prev
			}
			return prev + (b.Rate-prev)*(t-lo)/(b.UpperBound-lo)
		}
		lo, prev = b.UpperBound, b.Rate
	}
	return prev
}
