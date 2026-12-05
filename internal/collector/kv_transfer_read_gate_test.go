package collector

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
)

// The KV transfer row's inputs (saturation.SwitchPlannerKVTransfer) are read
// on scaling cycles only in a namespace the engine names for them, once per
// namespace; elsewhere, outside a recording, nothing is asked.

var kvTransferReadNames = []string{
	registration.QueryKVOffloadLoadByteRate, registration.QueryKVOffloadLoadSecondsRate,
	registration.QueryKVTierReadByteRate, registration.QueryKVTierReadSecondsRate,
	registration.QueryNIXLByteRate, registration.QueryNIXLSecondsRate,
	registration.QueryExternalKVTransferTokenRate, registration.QueryKVFetchInProgress,
}

// askedForTransfer runs one cycle over namespaces, two models each, reading
// the transfer inputs for named, and returns how often each query was asked.
func askedForTransfer(c *ReplicaMetricsCollector, src *askingSource, record bool, named map[string]bool, namespaces ...string) map[string]int {
	src.asked = nil
	c.BeginRecordingCycle(record)
	defer c.EndCycle()
	c.ReadKVTransferInputsIn(named)
	for _, ns := range namespaces {
		for _, m := range []string{"model-a", "model-b"} {
			_, _, _ = c.queryReplicaSeries(context.Background(), m, ns, nil)
		}
	}
	return src.asked
}

func TestKVTransferReadQueries_OnlyWhereNamed(t *testing.T) {
	src := &askingSource{}
	c := NewReplicaMetricsCollector(src, nil, nil, nil, nil)

	base := askedForTransfer(c, src, false, nil, "pd")
	for _, q := range kvTransferReadNames {
		assert.Zero(t, base[q], "not named: %s was asked", q)
	}
	asked := askedForTransfer(c, src, false, map[string]bool{"pd": true}, "pd", "other")
	for _, q := range kvTransferReadNames {
		assert.Equal(t, 1, asked[q], "%s once for the named namespace, never for the other", q)
	}
	for _, q := range []string{registration.QueryTTFTBuckets, registration.QueryCachedTokenRateBySource} {
		assert.Zero(t, asked[q], "%s stays record-only", q)
	}
	// A recording asks every one already, once.
	asked = askedForTransfer(c, src, true, map[string]bool{"pd": true}, "pd")
	for _, q := range kvTransferReadNames {
		assert.Equal(t, 1, asked[q], "%s once while recording", q)
	}
	// EndCycle clears the names.
	assert.False(t, c.readsKVTransferInputs("pd"))
}

// Each transfer query is in its own class alone: neither record-only nor a
// TTFT reader's, and not a scaling query.
func TestKVTransferReadQueries_TheClassesAreDisjoint(t *testing.T) {
	require.Len(t, kvTransferReadReplicaQueries, len(kvTransferReadNames))
	for _, q := range kvTransferReadNames {
		assert.True(t, kvTransferReadReplicaQueries[q], q)
		assert.False(t, recordOnlyReplicaQueries[q], "%s is in two classes", q)
		assert.False(t, ttftReadReplicaQueries[q], "%s is in two classes", q)
		assert.False(t, isScalingQuery(q), "%s is a scaling query", q)
	}
	assert.Len(t, kvTransferAgnosticQueries, len(kvTransferReadNames), "every one agnostic, vLLM only")
}

// The tokens pulled over the connector and the loads in flight are read
// into the row with their presence bits; an unread one stays unknown.
func TestKVTransferReadQueries_Extracted(t *testing.T) {
	c := NewReplicaMetricsCollector(&askingSource{}, nil, nil, nil, nil)
	labels := map[string]string{"model_name": "m", "pod": "d0", "instance": "10.0.0.1:8000"}
	key, _, _ := c.buildInstanceKey(context.Background(), "ns", labels)
	require.NotEmpty(t, key)
	podData := map[string]*podMetricData{key: {}}
	results := map[string]*source.MetricResult{
		registration.QueryExternalKVTransferTokenRate: {Values: []source.MetricValue{{Labels: labels, Value: 1200}}},
	}
	c.extractKVTransfers(context.Background(), "m", "ns", results, podData)
	d := podData[key]
	assert.True(t, d.externalKVTransferRateKnown)
	assert.InDelta(t, 1200, d.externalKVTransferRate, 0)
	assert.False(t, d.kvFetchInProgressKnown, "not read: unknown, never zero")
}
