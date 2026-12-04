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

// The streaming="false" series are read into their own fields, never into
// the TTFT, and only with the TTFT inputs: a namespace with no TTFT target,
// and no recording, asks nothing more.
func TestCollectRouterLatency_TheNonStreamedSeriesApart(t *testing.T) {
	model := func(v float64, le string) source.MetricValue {
		l := map[string]string{seriesTargetModelLabel: "model-a"}
		if le != "" {
			l["le"] = le
		}
		return source.MetricValue{Labels: l, Value: v}
	}
	results := map[string]*source.MetricResult{
		registration.QuerySLORouterTTFTBuckets:            {Values: []source.MetricValue{model(9, "1"), model(10, "+Inf")}},
		registration.QuerySLORouterTTFTSum:                {Values: []source.MetricValue{model(24, "")}},
		registration.QuerySLORouterTTFTCount:              {Values: []source.MetricValue{model(10, "")}},
		registration.QuerySLORouterNonStreamedTTFTBuckets: {Values: []source.MetricValue{model(0.1, "1"), model(0.5, "+Inf")}},
		registration.QuerySLORouterNonStreamedTTFTSum:     {Values: []source.MetricValue{model(6, "")}},
		registration.QuerySLORouterNonStreamedTTFTCount:   {Values: []source.MetricValue{model(0.5, "")}},
	}
	src := &mockMetricsSource{refreshFunc: func(_ context.Context, _ source.RefreshSpec) (map[string]*source.MetricResult, error) {
		return results, nil
	}}
	c := NewReplicaMetricsCollector(src, nil, nil, nil, nil)
	c.BeginCycle()
	c.ReadTTFTInputsIn(map[string]bool{"ns": true})
	got := c.CollectRouterLatency(context.Background(), "model-a", "ns")
	c.EndCycle()
	require.NotNil(t, got)
	assert.Equal(t, 24.0, got.TTFTSumRate)
	assert.Equal(t, 10.0, got.TTFTCountRate)
	assert.Equal(t, []domain.LatencyBucket{{UpperBound: 1, Rate: 9}, {UpperBound: math.Inf(1), Rate: 10}}, got.TTFTBuckets)
	assert.Equal(t, 6.0, got.NonStreamedTTFTSumRate)
	assert.Equal(t, 0.5, got.NonStreamedTTFTCountRate)
	assert.Equal(t, []domain.LatencyBucket{{UpperBound: 1, Rate: 0.1}, {UpperBound: math.Inf(1), Rate: 0.5}}, got.NonStreamedTTFTBuckets)

	asked := func(prepare func(*ReplicaMetricsCollector)) map[string]int {
		a := &askingSource{}
		c := NewReplicaMetricsCollector(a, nil, nil, nil, nil)
		prepare(c)
		c.CollectRouterLatency(context.Background(), "model-a", "ns")
		c.EndCycle()
		return a.asked
	}
	for name, cs := range map[string]struct {
		prepare func(*ReplicaMetricsCollector)
		want    bool
	}{
		"a cycle of no TTFT target": {func(c *ReplicaMetricsCollector) {
			c.BeginCycle()
			c.ReadTTFTInputsIn(map[string]bool{"other": true})
		}, false},
		"a cycle of a TTFT target": {func(c *ReplicaMetricsCollector) {
			c.BeginCycle()
			c.ReadTTFTInputsIn(map[string]bool{"ns": true})
		}, true},
		"a recording": {func(c *ReplicaMetricsCollector) { c.BeginRecordingCycle(true) }, true},
	} {
		got := asked(cs.prepare)
		for _, q := range nonStreamedTTFTQueries {
			assert.Equal(t, cs.want, got[q] > 0, "%s: %s", name, q)
		}
	}
}
