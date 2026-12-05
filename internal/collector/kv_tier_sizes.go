package collector

import (
	"context"
	"strconv"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils/scaletarget"
)

// The CPU KV tier's inputs (docs/proposals/shared-knee.md, "3. KV storage
// tier"): the tiers an engine states, the store into them, the cached tokens
// by tier and the KV residency histograms. They are record-only queries, and
// for a model whose variants' arguments name a KV connector or an offload
// they are issued every cycle too, so the controller's tier limit
// (slo.SwitchPlannerKVTier) reads them live. Other fleets issue nothing new.
//
// By model, not by variant: a collection issues one list for every variant
// of the model, and the queries are namespace-scoped, so a variant of the
// model without a connector reads the same series at no extra query.

// kvTierReplicaQueries are the record-only replica queries a model with a KV
// connector or an offload issues every cycle.
var kvTierReplicaQueries = map[string]bool{
	registration.QueryExternalPrefixCacheHitTokenRate:   true,
	registration.QueryExternalPrefixCacheQueryTokenRate: true,
	registration.QueryCachedTokenRateBySource:           true,
	registration.QueryKVReuseGapBuckets:                 true,
	registration.QueryKVIdleBeforeEvictBuckets:          true,
	registration.QueryKVOffloadConfigInfo:               true,
	registration.QueryKVOffloadStoreByteRate:            true,
	registration.QueryKVOffloadStoreSecondsRate:         true,
}

// kvTierAgnosticQueries is kvTierReplicaQueries in agnosticReplicaQueries'
// order: none of them is engine-specific.
var kvTierAgnosticQueries = filterQueries(agnosticReplicaQueries, func(n string) bool { return kvTierReplicaQueries[n] })

// KVTierNamer reports whether a scale target's engine arguments name a KV
// connector or an offload: the arguments under which a tier past the GPU can
// serve a prompt. The engine hands it in (SetKVTierNamer,
// capacity.KVTierNamed): the collector parses no engine arguments itself.
type KVTierNamer func(scaletarget.ScaleTargetAccessor) bool

// SetKVTierNamer sets what readsKVTier asks of each scale target. A collector
// without one reads no tier's inputs on a scaling cycle.
func (c *ReplicaMetricsCollector) SetKVTierNamer(f KVTierNamer) {
	c.kvTierNamer = f
}

// readsKVTier reports whether any of the model's scale targets runs an engine
// whose arguments name a KV connector or an offload (namer); false without a
// namer.
func readsKVTier(scaleTargets map[string]scaletarget.ScaleTargetAccessor, namer KVTierNamer) bool {
	if namer == nil {
		return false
	}
	for _, st := range scaleTargets {
		if st != nil && namer(st) {
			return true
		}
	}
	return false
}

// withKVTierQueries is agnostic with kvTierAgnosticQueries added, each once,
// for a model that reads the tier (readsKVTier); a recording issues them
// already.
func withKVTierQueries(agnostic []string, tier, recording bool) []string {
	if !tier || recording {
		return agnostic
	}
	have := map[string]bool{}
	for _, q := range agnostic {
		have[q] = true
	}
	out := agnostic[:len(agnostic):len(agnostic)]
	for _, q := range kvTierAgnosticQueries {
		if !have[q] {
			out = append(out, q)
		}
	}
	return out
}

// extractKVTierSizes reads the stated KV offload tiers
// (registration.QueryKVOffloadConfigInfo) into the instances the
// model-scoped queries already found, by instance, as cache_config_info's
// sizes are read: a tier with a stated token count adds it, and its bytes,
// times the ranks that state it. A tier that states none (a peer tier), a
// failed or an unissued query adds nothing.
func (c *ReplicaMetricsCollector) extractKVTierSizes(ctx context.Context, namespace string,
	results map[string]*source.MetricResult, podData map[string]*podMetricData) {
	result := results[registration.QueryKVOffloadConfigInfo]
	if result == nil || result.HasError() {
		return
	}
	for _, value := range result.Values {
		tokens := positiveFloatLabel(value.Labels, "cpu_kv_cache_size_tokens")
		if !(tokens > 0) || !value.Finite() || !(value.Value >= 1) {
			continue
		}
		instanceKey, _, _ := c.buildInstanceKey(ctx, namespace, value.Labels)
		d := podData[instanceKey]
		if instanceKey == "" || d == nil {
			continue
		}
		d.kvTierTokens += tokens * value.Value
		d.kvTierBytes += positiveFloatLabel(value.Labels, "cpu_kv_cache_size_bytes") * value.Value
	}
}

// positiveFloatLabel is a label read as a positive finite number, 0
// otherwise.
func positiveFloatLabel(labels map[string]string, key string) float64 {
	v, err := strconv.ParseFloat(labels[key], 64)
	if err != nil || !(v > 0) || v > 1e300 {
		return 0
	}
	return v
}

// mergeTierSizes is one pod's stated tiers from its ranks' rows: summed, and
// none unless every rank stated one, as the pod's GPU KV is the sum of its
// ranks' and a ratio of the two over some ranks only would read wrong.
func mergeTierSizes(group []domain.ReplicaMetrics) (tokens, bytes float64) {
	for _, m := range group {
		if !(m.KVTierTokens > 0) {
			return 0, 0
		}
		tokens += m.KVTierTokens
		bytes += m.KVTierBytes
	}
	return tokens, bytes
}
