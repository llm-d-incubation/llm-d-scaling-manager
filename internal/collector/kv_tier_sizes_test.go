package collector

import (
	"slices"
	"testing"
	"time"

	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	appsv1 "k8s.io/api/apps/v1"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils/scaletarget"
)

// tierInfo is one kv_offload_config_info row for the test pod: a tier, its
// stated sizes ("" for none), counted over ranks engines. It carries no
// model_name, as the engine's series does not.
func tierInfo(tier, tokens, bytes string, ranks float64) *model.Sample {
	m := model.Metric{"pod": presencePod, "instance": "10.0.0.1:8000", "tier": model.LabelValue(tier)}
	if tokens != "" {
		m["cpu_kv_cache_size_tokens"] = model.LabelValue(tokens)
		m["cpu_kv_cache_size_bytes"] = model.LabelValue(bytes)
	}
	return &model.Sample{Metric: m, Value: model.SampleValue(ranks), Timestamp: model.TimeFromUnixNano(time.Now().UnixNano())}
}

// The stated tiers, through the real Prometheus parse path: a sized tier's
// tokens and bytes times the ranks that state it, a peer tier with no size
// adding nothing; absent or failed, the row states none.
func TestKVTierSizesThroughPrometheusParse(t *testing.T) {
	q := registration.QueryKVOffloadConfigInfo
	got := collectParsed(t, map[string]model.Value{q: model.Vector{
		tierInfo("0:primary", "24524288", "1342165233664", 1), tierInfo("1:p2p", "", "", 1)}}, nil, nil)
	assert.Equal(t, 24524288.0, got.KVTierTokens)
	assert.Equal(t, 1342165233664.0, got.KVTierBytes)

	two := collectParsed(t, map[string]model.Value{q: model.Vector{tierInfo("0:primary", "1000", "8000", 2)}}, nil, nil)
	assert.Equal(t, 2000.0, two.KVTierTokens, "each rank's tier")
	assert.Equal(t, 16000.0, two.KVTierBytes)

	none := collectParsed(t, nil, map[string]bool{q: true}, nil)
	assert.Zero(t, none.KVTierTokens)
	assert.Zero(t, collectParsed(t, nil, nil, nil).KVTierTokens)
}

// A pod's tiers are its ranks' summed, and none where a rank stated none.
func TestMergeTierSizes(t *testing.T) {
	tok, b := mergeTierSizes([]domain.ReplicaMetrics{{KVTierTokens: 10, KVTierBytes: 80}, {KVTierTokens: 5, KVTierBytes: 40}})
	assert.Equal(t, []float64{15, 120}, []float64{tok, b})
	tok, b = mergeTierSizes([]domain.ReplicaMetrics{{KVTierTokens: 10, KVTierBytes: 80}, {}})
	assert.Equal(t, []float64{0, 0}, []float64{tok, b})
}

// The tier's inputs are issued every cycle only for a model whose engines
// name a connector or an offload; a recording issues them already, and a
// model with neither issues nothing new.
func TestKVTierQueries_OnlyWhereAConnectorOrAnOffloadIsNamed(t *testing.T) {
	targets := map[string]scaletarget.ScaleTargetAccessor{"a": nil, "b": scaletarget.NewDeploymentAccessor(&appsv1.Deployment{})}
	assert.False(t, readsKVTier(targets, nil), "no namer: no tier")
	assert.False(t, readsKVTier(targets, func(scaletarget.ScaleTargetAccessor) bool { return false }))
	assert.True(t, readsKVTier(targets, func(scaletarget.ScaleTargetAccessor) bool { return true }))

	_, scaling := replicaQueryLists(false, false)
	assert.Equal(t, scaling, withKVTierQueries(scaling, false, false), "no connector: nothing new")
	for q := range kvTierReplicaQueries {
		assert.NotContains(t, scaling, q, "%s is no scaling query of its own", q)
		assert.True(t, isRecordOnlyQuery(q), "%s is issued while recording", q)
	}
	got := withKVTierQueries(scaling, true, false)
	assert.Len(t, got, len(scaling)+len(kvTierReplicaQueries))
	for q := range kvTierReplicaQueries {
		assert.Contains(t, got, q)
	}
	assert.Equal(t, scaling, got[:len(scaling)], "the scaling list is kept as it was")

	_, recording := replicaQueryLists(true, false)
	assert.Equal(t, recording, withKVTierQueries(recording, true, true), "a recording issues them already")
	assert.True(t, slices.Contains(recording, registration.QueryKVOffloadConfigInfo))
}
