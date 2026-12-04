package collector

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// A rank whose KV series is missing or NaN reads a utilization of 0 and no
// tokens in use, while its capacity is still known from the cache config
// (attributeInstance). Summed into its pod, its whole cache read as empty:
// the pod's demand covered the ranks that reported, against the capacity of
// all of them. An unread rank is no reading: the pod's KV figures are those
// of the ranks that read one, and the pod is still not known.
func TestCollapseToPods_AnUnreadRankAddsNoKVCapacity(t *testing.T) {
	read := domain.ReplicaMetrics{PodName: "pod-0", KvCacheUsageKnown: true,
		KvCacheUsage: 0.75, KvUsageInstant: 0.5, KvUsageMean: 0.625,
		NumGpuBlocks: 1000, TotalKvCapacityTokens: 16000, TokensInUse: 12000}
	unread := domain.ReplicaMetrics{PodName: "pod-0",
		NumGpuBlocks: 1000, TotalKvCapacityTokens: 16000}

	pods := collapseToPods([]domain.ReplicaMetrics{read, unread})

	require.Len(t, pods, 1)
	p := pods[0]
	assert.Equal(t, int64(16000), p.TotalKvCapacityTokens, "only the rank that read its cache")
	assert.Equal(t, int64(1000), p.NumGpuBlocks)
	assert.Equal(t, int64(12000), p.TokensInUse)
	assert.InDelta(t, 0.75, p.KvCacheUsage, 1e-12, "not diluted to 0.375 by the unread rank")
	assert.InDelta(t, 0.5, p.KvUsageInstant, 1e-12)
	assert.InDelta(t, 0.625, p.KvUsageMean, 1e-12)
	assert.False(t, p.KvCacheUsageKnown, "a rank did not report")
	assert.Equal(t, 2, p.EngineRanks, "both ranks are still engines of the pod")
}

// Without capacity to weigh by, the fallback mean is over the ranks that read
// their cache, too.
func TestCollapseToPods_TheNoCapacityMeanLeavesAnUnreadRankOut(t *testing.T) {
	pods := collapseToPods([]domain.ReplicaMetrics{
		{PodName: "pod-0", KvCacheUsageKnown: true, KvCacheUsage: 0.6},
		{PodName: "pod-0"},
	})

	require.Len(t, pods, 1)
	assert.InDelta(t, 0.6, pods[0].KvCacheUsage, 1e-12)
}

// Where no rank read its cache there is nothing to take the figures over:
// the pod keeps them as one unread row keeps its own.
func TestCollapseToPods_NoRankReadKeepsTheRows(t *testing.T) {
	pods := collapseToPods([]domain.ReplicaMetrics{
		{PodName: "pod-0", TotalKvCapacityTokens: 16000},
		{PodName: "pod-0", TotalKvCapacityTokens: 16000},
	})

	require.Len(t, pods, 1)
	assert.Equal(t, int64(32000), pods[0].TotalKvCapacityTokens)
	assert.False(t, pods[0].KvCacheUsageKnown)
}
