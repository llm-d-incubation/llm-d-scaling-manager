package collector

import (
	"context"
	"errors"
	"testing"

	promclient "github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/metrics"
)

// The per-request timing histograms are asked only by a recording cycle with
// its timing option: not by a plain cycle, not by a recording without the
// option, and not by a cycle that names the option without recording.
func TestTimingQueries_OnlyARecordingWithTheOptionAsksThem(t *testing.T) {
	names := []string{registration.QueryPrefillTimeBuckets, registration.QueryDecodeTimeBuckets,
		registration.QueryKVTransferTimeBuckets}
	require.ElementsMatch(t, names, TimingQueries())
	for _, tc := range []struct {
		record, timings bool
		want            int
	}{
		{false, false, 0},
		{false, true, 0},
		{true, false, 0},
		{true, true, 1},
	} {
		src := &askingSource{}
		c := NewReplicaMetricsCollector(src, nil, nil, nil, nil)
		c.BeginRecordingCycleWith(tc.record, tc.timings)
		for _, m := range []string{"model-a", "model-b"} {
			_, _, _ = c.queryReplicaSeries(context.Background(), m, "ns", nil)
		}
		c.EndCycle()
		for _, q := range names {
			assert.Equal(t, tc.want, src.asked[q], "record %v timings %v: %s, once per namespace", tc.record, tc.timings, q)
		}
		assert.False(t, c.recordsTimings(), "the option outlived its cycle")
	}
}

// The option adds exactly its three queries to a recording cycle, and nothing
// else moves: the recording's other queries are the ones it asked before.
func TestTimingQueries_AddOnlyThemselves(t *testing.T) {
	ask := func(timings bool) map[string]int {
		src := &askingSource{}
		c := NewReplicaMetricsCollector(src, nil, nil, nil, nil)
		c.BeginRecordingCycleWith(true, timings)
		_, _, _ = c.queryReplicaSeries(context.Background(), "model-a", "ns", nil)
		c.EndCycle()
		return src.asked
	}
	off, on := ask(false), ask(true)
	for _, q := range TimingQueries() {
		assert.Zero(t, off[q])
		delete(on, q)
	}
	assert.Equal(t, off, on)
}

// A failed timing query is counted under the recording's type.
func TestTimingQueries_FailureCountedAsTheRecordings(t *testing.T) {
	count := func(timings bool) float64 {
		registry := promclient.NewRegistry()
		require.NoError(t, metrics.InitMetrics(registry))
		src := &askingSource{result: func(q string) *source.MetricResult {
			return &source.MetricResult{QueryName: q, Error: errors.New("query timed out")}
		}}
		c := NewReplicaMetricsCollector(src, nil, nil, nil, nil)
		c.BeginRecordingCycleWith(true, timings)
		_, _, _ = c.queryReplicaSeries(context.Background(), "model-a", "ns", nil)
		c.EndCycle()
		return errorsOfType(t, registry, constants.QueryTypeLearnerRecording)
	}
	assert.Equal(t, count(false)+3, count(true))
}
