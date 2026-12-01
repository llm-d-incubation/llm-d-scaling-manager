package collector

import (
	"context"
	"errors"
	"maps"
	"math"
	"testing"

	promclient "github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/metrics"
)

// routerDetailNames is the router-detail queries by name, as the
// registration declares them.
var routerDetailNames = []string{registration.QuerySLORouterInputTokenBuckets, registration.QuerySLORouterCachedTokenBuckets,
	registration.QuerySLORouterOutputTokenBuckets, registration.QuerySLORouterPrefixPredictedBuckets}

// The router-detail histograms are asked only by a recording cycle with its
// router-detail option: not by a plain cycle, not by a recording without
// the option, not by a cycle that names the option without recording, and
// not once the cycle that named it has ended. Each is asked once per
// namespace however many models read it.
func TestRouterDetailQueries_OnlyARecordingWithTheOptionAsksThem(t *testing.T) {
	require.ElementsMatch(t, routerDetailNames, RouterDetailQueries())
	for _, tc := range []struct {
		record, detail bool
		want           int
	}{
		{false, false, 0},
		{false, true, 0},
		{true, false, 0},
		{true, true, 1},
	} {
		src := &askingSource{}
		c := NewReplicaMetricsCollector(src, nil, nil, nil, nil)
		c.BeginRecordingCycle(tc.record)
		c.RecordRouterDetail(tc.detail)
		for _, m := range []string{"model-a", "model-b"} {
			_ = c.CollectRouterLatency(context.Background(), m, "ns")
		}
		c.EndCycle()
		for _, q := range routerDetailNames {
			assert.Equal(t, tc.want, src.asked[q], "record %v detail %v: %s, once per namespace", tc.record, tc.detail, q)
		}
		assert.False(t, c.recordsRouterDetail(), "the option outlived its cycle")
	}

	// Named outside a cycle it does nothing, and a new cycle starts without it.
	src := &askingSource{}
	c := NewReplicaMetricsCollector(src, nil, nil, nil, nil)
	c.RecordRouterDetail(true)
	c.BeginRecordingCycle(true)
	_ = c.CollectRouterLatency(context.Background(), "model-a", "ns")
	c.EndCycle()
	c.BeginRecordingCycle(true)
	c.RecordRouterDetail(true)
	c.BeginRecordingCycle(true)
	_ = c.CollectRouterLatency(context.Background(), "model-a", "ns")
	c.EndCycle()
	for _, q := range routerDetailNames {
		assert.Zero(t, src.asked[q], "%s: asked without the option in its own cycle", q)
	}
}

// The option adds exactly its four queries to a recording cycle, and nothing
// else moves: the recording's other queries are the ones it asked before.
func TestRouterDetailQueries_AddOnlyThemselves(t *testing.T) {
	ask := func(detail bool) map[string]int {
		src := &askingSource{}
		c := NewReplicaMetricsCollector(src, nil, nil, nil, nil)
		c.BeginRecordingCycle(true)
		c.RecordRouterDetail(detail)
		_ = c.CollectRouterLatency(context.Background(), "model-a", "ns")
		_, _, _ = c.queryReplicaSeries(context.Background(), "model-a", "ns", nil)
		c.EndCycle()
		return src.asked
	}
	off, on := ask(false), ask(true)
	require.NotEmpty(t, off)
	for _, q := range routerDetailNames {
		assert.Zero(t, off[q])
		assert.Equal(t, 1, on[q])
		delete(on, q)
	}
	assert.Equal(t, off, on)
}

// A failed router-detail query is counted under the recording's type.
func TestRouterDetailQueries_FailureCountedAsTheRecordings(t *testing.T) {
	count := func(detail bool) float64 {
		registry := promclient.NewRegistry()
		require.NoError(t, metrics.InitMetrics(registry))
		src := &askingSource{result: func(q string) *source.MetricResult {
			return &source.MetricResult{QueryName: q, Error: errors.New("query timed out")}
		}}
		c := NewReplicaMetricsCollector(src, nil, nil, nil, nil)
		c.BeginRecordingCycle(true)
		c.RecordRouterDetail(detail)
		_ = c.CollectRouterLatency(context.Background(), "model-a", "ns")
		c.EndCycle()
		return errorsOfType(t, registry, constants.QueryTypeLearnerRecording)
	}
	assert.Equal(t, count(false)+4, count(true))
}

// The token histograms are read per model, a model reached under both
// labels summed into one bucket, another model's left out, sorted by bound;
// the prefix histogram per producer and role, over the router Pods that
// serve the model only. A failed query leaves its field nil, and the
// histograms alone keep the reading.
func TestCollectRouterLatency_RouterDetail(t *testing.T) {
	tokens := func(model string, le string, v float64) source.MetricValue {
		return source.MetricValue{Labels: map[string]string{seriesTargetModelLabel: model, "le": le}, Value: v}
	}
	byModelName := func(le string, v float64) source.MetricValue {
		return source.MetricValue{Labels: map[string]string{"model_name": "model-a", "le": le}, Value: v}
	}
	results := endpointResults()
	results[registration.QuerySLORouterInputTokenBuckets] = &source.MetricResult{Values: []source.MetricValue{
		tokens("model-a", "+Inf", 3), tokens("model-a", "1024", 2), byModelName("1024", 0.5), tokens("model-b", "1024", 9),
	}}
	results[registration.QuerySLORouterCachedTokenBuckets] = &source.MetricResult{Values: []source.MetricValue{
		tokens("model-a", "512", 1), tokens("model-a", "+Inf", 3),
	}}
	results[registration.QuerySLORouterOutputTokenBuckets] = &source.MetricResult{Error: errors.New("query timed out")}
	prefix := func(router, plugin, role, le string, v float64) source.MetricValue {
		return routerSeries(router, v, "plugin_name", plugin, "endpoint_role", role, "le", le)
	}
	results[registration.QuerySLORouterPrefixPredictedBuckets] = &source.MetricResult{Values: []source.MetricValue{
		prefix("epp-a", "approx", "prefill", "256", 1), prefix("epp-b", "approx", "prefill", "256", 0.5),
		prefix("epp-a", "approx", "prefill", "+Inf", 2),
		// epp-c serves model-b: not model-a's.
		prefix("epp-c", "approx", "prefill", "256", 7),
	}}

	// The control: a recording without the option reads none of them,
	// whatever the source holds.
	off := collectEndpoints(t, results, true)
	require.NotNil(t, off)
	assert.Nil(t, off.InputTokenBuckets)
	assert.Nil(t, off.PrefixPredictedBuckets)

	got := collectDetail(t, results)
	require.NotNil(t, got)
	inf := math.Inf(1)
	assert.Equal(t, []domain.LengthBucket{{UpperBound: 1024, Rate: 2.5}, {UpperBound: inf, Rate: 3}}, got.InputTokenBuckets)
	assert.Equal(t, []domain.LengthBucket{{UpperBound: 512, Rate: 1}, {UpperBound: inf, Rate: 3}}, got.CachedTokenBuckets)
	assert.Nil(t, got.OutputTokenBuckets, "a failed query is no histogram")
	assert.Equal(t, []domain.RouterPrefixBuckets{{Plugin: "approx", Role: "prefill",
		Buckets: []domain.LengthBucket{{UpperBound: 256, Rate: 1.5}, {UpperBound: inf, Rate: 2}}}}, got.PrefixPredictedBuckets)

	// The histograms alone are a reading the recording keeps, and none the
	// slo analyzer judges.
	alone := map[string]*source.MetricResult{registration.QuerySLORouterInputTokenBuckets: results[registration.QuerySLORouterInputTokenBuckets]}
	got = collectDetail(t, alone)
	require.NotNil(t, got)
	assert.False(t, got.Judgeable())
	assert.NotNil(t, got.InputTokenBuckets)

	// A refused query (403 Forbidden) and an absent series are no
	// histogram either, never an empty or zero one; and the prefix
	// histogram is nil when its placement query failed, though its own
	// query answered.
	refused := maps.Clone(results)
	refused[registration.QuerySLORouterCachedTokenBuckets] = &source.MetricResult{
		Error: errors.New("bad_response: 403 Forbidden")}
	refused[registration.QuerySLORouterInputTokenBuckets] = &source.MetricResult{}
	refused[registration.QuerySLORouterEndpointPlacements] = &source.MetricResult{
		Error: errors.New("bad_response: 403 Forbidden")}
	got = collectDetail(t, refused)
	require.NotNil(t, got)
	assert.Nil(t, got.CachedTokenBuckets, "a Forbidden query is no histogram")
	assert.Nil(t, got.InputTokenBuckets, "an absent series is no histogram")
	assert.Nil(t, got.PrefixPredictedBuckets, "no placements, no join")

	// The control: with no such results the reading is nil, as before.
	assert.Nil(t, collectDetail(t, map[string]*source.MetricResult{}))
}

// collectDetail is collectEndpoints in a recording cycle with the
// router-detail option on.
func collectDetail(t *testing.T, results map[string]*source.MetricResult) *domain.RouterLatency {
	t.Helper()
	src := &mockMetricsSource{refreshFunc: func(context.Context, source.RefreshSpec) (map[string]*source.MetricResult, error) {
		return results, nil
	}}
	c := NewReplicaMetricsCollector(src, nil, nil, nil, nil)
	c.BeginRecordingCycle(true)
	c.RecordRouterDetail(true)
	defer c.EndCycle()
	return c.CollectRouterLatency(context.Background(), "model-a", "ns")
}
