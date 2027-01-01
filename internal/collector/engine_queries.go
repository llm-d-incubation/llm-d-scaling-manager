package collector

import (
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
)

// engineSpecificReplicaQueries are the logical query names collected per replica
// whose metric source is the inference engine (vLLM/SGLang). Each is refreshed
// once per present engine and merged back under its logical name.
//
// This is the per-replica subset of registration.EngineSpecificQueries (the
// authoritative list of engine-specific logical queries). Every entry here MUST
// also appear there — TestEngineSpecificReplicaQueriesSubset enforces it so the
// two lists cannot drift. It intentionally omits registration.QueryModelRequestCount,
// which is engine-specific but a scale-to-zero query (collected on demand by the
// enforcer, not per replica in this collector).
var engineSpecificReplicaQueries = []string{
	registration.QueryKvCacheUsage,
	registration.QueryQueueLength,
	registration.QueryMaxRankKvCacheUsage,
	registration.QueryMaxRankQueueLength,
	registration.QueryCacheConfigInfo,
	registration.QueryAvgOutputTokens,
	registration.QueryAvgOutputTokensRecent,
	registration.QueryOutputTokensBuckets,
	registration.QueryAvgInputTokens,
	registration.QueryAvgInputTokensRecent,
	registration.QueryPrefixCacheHitRate,
	registration.QueryAvgITL,
	registration.QueryAvgTTFT,
	registration.QueryAvgServiceTime,
	registration.QueryGenerationTokenRate,
	registration.QueryKvUsageInstant,
	registration.QueryKvUsageMean,
	registration.QueryRequestRate,
	registration.QueryRunningRequests,
	// For the TTFT model (ttft_inputs.go): QueueMin and AvgQueueTime are
	// read (ttftReadReplicaQueries), the rest recorded.
	registration.QueryPromptTokensBuckets,
	registration.QueryTTFTBuckets,
	registration.QueryAvgQueueTime,
	registration.QueryQueueTimeBuckets,
	registration.QueryQueueMin,
}

// agnosticReplicaQueries are the logical query names collected per replica that
// have no per-engine variant: each is registered once under its bare name and
// refreshed once, whatever engines the model runs. Today they are all vLLM
// series an SGLang fleet simply does not publish (see each entry).
var agnosticReplicaQueries = []string{
	// vLLM publishes the prefill computed-token counter; SGLang publishes no
	// per-stage prefill figure at all (sgl-project/sglang#14303). So it
	// is registered ONCE under its bare name rather than as a per-engine pair:
	// there is no SGLang template to write, and on an SGLang fleet the query
	// simply returns no series, which leaves PrefillComputedTokenRate at zero
	// and saturatedCompletionRate on the request rate it has always used.
	//
	// Putting it in EngineSpecificQueries instead would assert a variant that
	// does not exist, and the parity test says so.
	registration.QueryPrefillComputedTokenRate,
	// vLLM publishes a preemption counter and SGLang none, so this is
	// registered once as well (registration.QueryPreemptionRate).
	registration.QueryPreemptionRate,
	// vLLM's accepted speculative tokens per step; SGLang's ITL is per token
	// already and needs none (registration.QuerySpecAcceptedPerStep).
	registration.QuerySpecAcceptedPerStep,
	// vLLM's waiting count split by reason; SGLang publishes no reason.
	registration.QueryCapacityQueueLength,
	registration.QueryMaxRankCapacityQueueLength,
	// and its least over the minute, for the TTFT model's prefill
	// observation (registration/ttft_inputs.go).
	registration.QueryCapacityQueueMin,
	// vLLM's KV fetches whose KV has landed (v0.32.0 and later); SGLang
	// publishes no such stage.
	registration.QueryLandedQueueLength,
	registration.QueryMaxRankLandedQueueLength,
	// vLLM's own KV cache size, beside cache_config_info's blocks; SGLang
	// reports its capacity directly. No model_name label, so it is not cut
	// down to the model: it is attached by instance, as cache_config_info is.
	registration.QueryCacheConfigSizes,
	// vLLM's prefill time, NIXL transfer time, per-request TPOT histogram and
	// computed-token histogram, for the TTFT model; SGLang publishes none of
	// them (registration/ttft_inputs.go).
	registration.QueryAvgPrefillTime,
	registration.QueryAvgKVTransferTime,
	registration.QueryTPOTBuckets,
	registration.QueryComputedTokensBuckets,
	// vLLM's tokens-per-iteration histogram, recorded only: whether the step
	// budget binds (registration/ttft_inputs.go).
	registration.QueryIterationTokensBuckets,
	// vLLM's KV-connector hits and cached tokens by tier, recorded only
	// (registration/cache_tiers.go); SGLang publishes its own under other
	// names, not read here.
	registration.QueryExternalPrefixCacheHitTokenRate,
	registration.QueryExternalPrefixCacheQueryTokenRate,
	registration.QueryCachedTokenRateBySource,
	// vLLM's KV residency histograms (--kv-cache-metrics), recorded only
	// (registration/cache_tiers.go).
	registration.QueryKVReuseGapBuckets,
	registration.QueryKVIdleBeforeEvictBuckets,
	// vLLM's stated KV offload tiers (registration/cache_tiers.go); no
	// model_name label, attached by instance, as cache_config_info is.
	registration.QueryKVOffloadConfigInfo,
	// What loading those cached tokens cost: the KV moved into the GPU, read
	// from a secondary tier, and moved by NIXL, in bytes and seconds,
	// recorded only (registration/kv_transfers.go).
	registration.QueryKVOffloadLoadByteRate,
	registration.QueryKVOffloadLoadSecondsRate,
	registration.QueryKVOffloadStoreByteRate,
	registration.QueryKVOffloadStoreSecondsRate,
	registration.QueryKVTierReadByteRate,
	registration.QueryKVTierReadSecondsRate,
	registration.QueryNIXLByteRate,
	registration.QueryNIXLSecondsRate,
	// The tokens pulled over a KV connector and the loads in flight, for
	// the KV transfer row (registration/kv_transfers.go).
	registration.QueryExternalKVTransferTokenRate,
	registration.QueryKVFetchInProgress,
	// The API server's own time outside the engine, recorded only
	// (registration/frontend.go). The HTTP series carry no model_name, so
	// they are not cut down to the model: they are attached by instance, as
	// cache_config_info is. vLLM's end-to-end latency carries it.
	registration.QueryAvgHTTPGenerationTime,
	registration.QueryAvgHTTPRenderTime,
	registration.QueryHTTPRenderRate,
	registration.QueryAvgE2ELatency,
}

// ttftAgnosticQueries are the agnostic queries above that carry model_name
// and are cut down to the model like the engine-specific ones: the TTFT
// inputs vLLM alone publishes.
var ttftAgnosticQueries = []string{
	registration.QueryCapacityQueueMin,
	registration.QueryAvgPrefillTime,
	registration.QueryAvgKVTransferTime,
	registration.QueryTPOTBuckets,
	registration.QueryComputedTokensBuckets,
	registration.QueryIterationTokensBuckets,
	registration.QueryExternalPrefixCacheHitTokenRate,
	registration.QueryExternalPrefixCacheQueryTokenRate,
	registration.QueryCachedTokenRateBySource,
	registration.QueryKVReuseGapBuckets,
	registration.QueryKVIdleBeforeEvictBuckets,
	registration.QueryKVOffloadLoadByteRate,
	registration.QueryKVOffloadLoadSecondsRate,
	registration.QueryKVOffloadStoreByteRate,
	registration.QueryKVOffloadStoreSecondsRate,
	registration.QueryKVTierReadByteRate,
	registration.QueryKVTierReadSecondsRate,
	registration.QueryNIXLByteRate,
	registration.QueryNIXLSecondsRate,
	registration.QueryExternalKVTransferTokenRate,
	registration.QueryKVFetchInProgress,
	registration.QueryAvgE2ELatency,
}

// recordOnlyReplicaQueries are the replica queries above issued only while a
// learner recording is on, so a controller that records nothing pays nothing
// for them: the TTFT model's inputs no analyzer reads.
var recordOnlyReplicaQueries = map[string]bool{
	registration.QueryPromptTokensBuckets: true,
	registration.QueryTTFTBuckets:         true,
	registration.QueryQueueTimeBuckets:    true,
	registration.QueryTPOTBuckets:         true,
	// The tokens per iteration: read by the capacity planner only, from the
	// recording (capacity.ReadStepBudgetBinding). An analyzer that prices
	// by the budget's binding takes it out of this list, into
	// ttftReadReplicaQueries, and reads the same rows.
	registration.QueryIterationTokensBuckets: true,
	// The cache tiers: read by the CPU KV tier's limit on the prefill knee
	// (slo.SwitchPlannerKVTier), and so issued every cycle for a model
	// that runs a KV connector or an offload (kvTierReplicaQueries).
	registration.QueryExternalPrefixCacheHitTokenRate:   true,
	registration.QueryExternalPrefixCacheQueryTokenRate: true,
	registration.QueryCachedTokenRateBySource:           true,
	// The KV residency histograms: read by the capacity planner only, from
	// the recording (saturation.SwitchPrefillHitAtCount's reuse-gap rule).
	registration.QueryKVReuseGapBuckets:        true,
	registration.QueryKVIdleBeforeEvictBuckets: true,
	// The stated tiers and the store into them: the CPU KV tier's limit.
	registration.QueryKVOffloadConfigInfo:       true,
	registration.QueryKVOffloadStoreByteRate:    true,
	registration.QueryKVOffloadStoreSecondsRate: true,
	// What loading them cost is in kvTransferReadReplicaQueries: read by
	// the capacity planner from the recording (slo.SwitchTTFTTierLoad), and
	// by the KV transfer row where a namespace asks for it.
	// The API server's own time: read by the capacity planner only, from
	// the recording (whatif.RankMixtureOptions.RemainderServer).
	registration.QueryAvgHTTPGenerationTime: true,
	registration.QueryAvgHTTPRenderTime:     true,
	registration.QueryHTTPRenderRate:        true,
	registration.QueryAvgE2ELatency:         true,
}

// timingReplicaQueries are the per-request timing histograms, agnostic
// queries (vLLM only, cut down to the model like ttftAgnosticQueries) that a
// recording issues only with its timing option on (BeginRecordingCycleWith):
// three more histograms per namespace a cycle. They are in none of the lists
// above, so a cycle without the option, recording or not, issues exactly what
// it did before they existed, and a recording without it is written byte for
// byte as before. Read by nothing yet.
var timingReplicaQueries = []string{
	registration.QueryPrefillTimeBuckets,
	registration.QueryDecodeTimeBuckets,
	registration.QueryKVTransferTimeBuckets,
}

// TimingQueries is timingReplicaQueries: what a capture counts against its
// query bound only when it asks them.
func TimingQueries() []string {
	return slices.Clone(timingReplicaQueries)
}

// ttftReadReplicaQueries are the replica queries above that the TTFT pricing
// reads: the queue minimum (the prefill observation's busy minutes), the
// computed-token histogram (the measured prompt spread), the KV transfer
// time, and the engine's mean queue and prefill time, which the joint
// window (prefill.JointWindow, on from the slo analyzer's constructor) reads
// for its queue-free minutes. The saturation analyzer's prefill busy share
// subtracts the mean queue time wherever it is read, so in a namespace with
// a TTFT target that bound rests on the measured queue, as on every
// recording. A cycle issues them for a namespace with a TTFT target
// (ReadTTFTInputsIn), and while recording; elsewhere nothing reads them and
// nothing pays for them.
var ttftReadReplicaQueries = map[string]bool{
	registration.QueryQueueMin:              true,
	registration.QueryCapacityQueueMin:      true,
	registration.QueryComputedTokensBuckets: true,
	registration.QueryAvgKVTransferTime:     true,
	registration.QueryAvgQueueTime:          true,
	registration.QueryAvgPrefillTime:        true,
}

// kvTransferReadReplicaQueries are the replica queries the KV transfer row
// reads (saturation.SwitchPlannerKVTransfer): what moving KV into the GPU
// cost, by kind, the tokens pulled over a connector and the loads in
// flight. A cycle issues them for a namespace whose variants' engine
// arguments name a KV connector or an offload, while the row is read
// (ReadKVTransferInputsIn), and while recording; elsewhere nothing reads
// them, so other fleets pay nothing for them.
var kvTransferReadReplicaQueries = map[string]bool{
	registration.QueryKVOffloadLoadByteRate:       true,
	registration.QueryKVOffloadLoadSecondsRate:    true,
	registration.QueryKVTierReadByteRate:          true,
	registration.QueryKVTierReadSecondsRate:       true,
	registration.QueryNIXLByteRate:                true,
	registration.QueryNIXLSecondsRate:             true,
	registration.QueryExternalKVTransferTokenRate: true,
	registration.QueryKVFetchInProgress:           true,
}

// isScalingQuery is a replica query issued every cycle for every namespace.
func isScalingQuery(name string) bool {
	return !recordOnlyReplicaQueries[name] && !ttftReadReplicaQueries[name] && !kvTransferReadReplicaQueries[name]
}

// isKVTransferReadQuery is a query of kvTransferReadReplicaQueries.
func isKVTransferReadQuery(name string) bool { return kvTransferReadReplicaQueries[name] }

// isTTFTReadQuery is a query of ttftReadReplicaQueries.
func isTTFTReadQuery(name string) bool { return ttftReadReplicaQueries[name] }

// isRecordOnlyQuery is a query of recordOnlyReplicaQueries.
func isRecordOnlyQuery(name string) bool { return recordOnlyReplicaQueries[name] }

// The replica query lists split once, at start: the scaling queries issued
// every cycle, the TTFT readers' issued where a target asks for them, and the
// record-only ones issued while recording.
var (
	scalingEngineSpecificQueries    = filterQueries(engineSpecificReplicaQueries, isScalingQuery)
	scalingAgnosticQueries          = filterQueries(agnosticReplicaQueries, isScalingQuery)
	ttftReadEngineSpecificQueries   = filterQueries(engineSpecificReplicaQueries, isTTFTReadQuery)
	ttftReadAgnosticQueries         = filterQueries(agnosticReplicaQueries, isTTFTReadQuery)
	recordOnlyEngineSpecificQueries = filterQueries(engineSpecificReplicaQueries, isRecordOnlyQuery)
	recordOnlyAgnosticQueries       = filterQueries(agnosticReplicaQueries, isRecordOnlyQuery)
	kvTransferAgnosticQueries       = filterQueries(agnosticReplicaQueries, isKVTransferReadQuery)
)

// filterQueries is the queries of names that keep holds for, in order.
func filterQueries(names []string, keep func(string) bool) []string {
	var out []string
	for _, n := range names {
		if keep(n) {
			out = append(out, n)
		}
	}
	return out
}

// replicaQueryLists is the logical replica queries a collection issues: the
// scaling queries, the TTFT readers' with ttftRead, and with recording every
// one, the TTFT readers' included.
func replicaQueryLists(recording, ttftRead bool) (engineSpecific, agnostic []string) {
	switch {
	case recording:
		return engineSpecificReplicaQueries, agnosticReplicaQueries
	case ttftRead:
		return slices.Concat(scalingEngineSpecificQueries, ttftReadEngineSpecificQueries),
			slices.Concat(scalingAgnosticQueries, ttftReadAgnosticQueries)
	}
	return scalingEngineSpecificQueries, scalingAgnosticQueries
}

// capacityQueueQueries are the agnostic queries partitioned by model_name like
// the engine-specific ones (filterResultsToModel): their series carry it.
var capacityQueueQueries = []string{
	registration.QueryCapacityQueueLength,
	registration.QueryMaxRankCapacityQueueLength,
	registration.QueryLandedQueueLength,
	registration.QueryMaxRankLandedQueueLength,
}

// unpartitionedReplicaQueries lists the logical replica queries whose series
// cannot be partitioned by model_name, because they do not carry that label.
//
// Everything else in engineSpecificReplicaQueries is filtered down to the model
// being collected; keeping this as the exception list (rather than a second
// copy of the inclusion list) means a query added there is partitioned by
// default and cannot silently leak another model's replicas into this one's.
//
// vllm:cache_config_info is the only such query: it is an info-style metric
// whose labels come from CacheConfig fields, never from the request path. The
// collector attributes it by instance key instead — it attaches cache config
// only to instances the model-scoped KV/queue results already discovered.
var unpartitionedReplicaQueries = map[string]bool{
	registration.QueryCacheConfigInfo: true,
}

// buildEngineQueryList returns the physical query names to refresh for the given
// set of present engines: each agnostic query once, plus each engine-specific
// query for every present engine. For a single-engine vLLM model this is exactly
// the agnostic queries plus the bare engine-specific names (unchanged behavior).
func buildEngineQueryList(engines []inferenceengine.Engine, engineSpecific, agnostic []string) []string {
	queries := make([]string, 0, len(agnostic)+len(engineSpecific)*len(engines))
	queries = append(queries, agnostic...)
	for _, logical := range engineSpecific {
		for _, eng := range engines {
			queries = append(queries, registration.EngineQuery(eng, logical))
		}
	}
	return queries
}

// mergeEngineResults re-keys engine-specific query results under their logical
// names so downstream per-pod processing is engine-agnostic.
//
//   - Single engine: the physical result is aliased to the logical name (a no-op
//     for vLLM, where physical == logical; a rename for SGLang). The physical key
//     is left in place so engine-specific consumers (e.g. the SGLang cache-config
//     pass) can still read it.
//   - Multiple engines: the per-engine series are concatenated into a new result
//     under the logical name. Series are disjoint by pod, so concatenation is safe.
//
// The rename aliases through a copy rather than rewriting QueryName in place:
// the result is shared with every other model in the namespace through the
// collector's per-cycle memo, so mutating it would race with — and rewrite the
// query name under — their collection.
func mergeEngineResults(results map[string]*source.MetricResult, engines []inferenceengine.Engine, logicalNames []string) {
	if len(engines) == 1 {
		eng := engines[0]
		for _, logical := range logicalNames {
			phys := registration.EngineQuery(eng, logical)
			if phys == logical {
				continue // vLLM: already keyed by logical name.
			}
			if r := results[phys]; r != nil {
				aliased := *r
				aliased.QueryName = logical
				results[logical] = &aliased
			}
		}
		return
	}

	for _, logical := range logicalNames {
		var merged *source.MetricResult
		var firstErr error
		for _, eng := range engines {
			r := results[registration.EngineQuery(eng, logical)]
			if r == nil {
				continue
			}
			if merged == nil {
				merged = &source.MetricResult{QueryName: logical, CollectedAt: r.CollectedAt}
			}
			merged.Values = append(merged.Values, r.Values...)
			if firstErr == nil && r.Error != nil {
				firstErr = r.Error
			}
			if !r.CollectedAt.IsZero() && (merged.CollectedAt.IsZero() || r.CollectedAt.Before(merged.CollectedAt)) {
				merged.CollectedAt = r.CollectedAt
			}
		}
		if merged != nil {
			// Only surface an error when NO engine produced any series. A partial
			// success — one engine errored (e.g. transient timeout) while another
			// returned values — must not mark the merged result errored, or the
			// downstream HasError() checks would discard the healthy engine's pods
			// and blackhole scaling for the whole mixed-engine model.
			if len(merged.Values) == 0 {
				merged.Error = firstErr
			}
			results[logical] = merged
		}
	}
}

// containsEngine reports whether the engine set includes the given engine.
func containsEngine(engines []inferenceengine.Engine, target inferenceengine.Engine) bool {
	return slices.Contains(engines, target)
}

// seriesModelLabel is the label engine (vLLM/SGLang) and EPP series carry to
// identify the model being served.
const seriesModelLabel = "model_name"

// seriesTargetModelLabel is the label EPP series carry to identify the model a
// request resolved to after routing (e.g. a specific LoRA adapter). EPP leaves
// it empty when no rewrite happened.
const seriesTargetModelLabel = "target_model_name"

// eppSeriesModel returns the model an EPP series belongs to: target_model_name
// when set, else model_name. This is the Go-side form of the "or" clause the
// model-scoped EPP queries used to carry, and it is applied per series so a
// single namespace-wide (or, for the flow-control metrics, cluster-wide)
// execution can be split across models.
func eppSeriesModel(labels map[string]string) string {
	if target := labels[seriesTargetModelLabel]; target != "" {
		return target
	}
	return labels[seriesModelLabel]
}

// seriesNamespaceLabel is the label Prometheus stamps on every scraped series:
// the namespace of the target it was scraped from. For an EPP series that is
// the router's namespace, which is its InferencePool's and so its model's.
const seriesNamespaceLabel = "namespace"

// eppSeriesInNamespace reports whether an EPP series belongs to namespace.
//
// A series with no namespace label at all is kept. Such a series cannot be
// attributed to any namespace -- a scrape configuration that does not add the
// label -- and keeping it is exactly what this collector did before it read the
// label, so an install of that kind behaves as it always has. Every scrape
// this project installs (ServiceMonitor and PodMonitor) adds it.
func eppSeriesInNamespace(labels map[string]string, namespace string) bool {
	ns := labels[seriesNamespaceLabel]
	return ns == "" || ns == namespace
}

// filterResultsToModel restricts the named results to the series belonging to
// modelID, replacing each entry with a model-scoped copy.
//
// The queries behind these results are namespace-scoped and shared by every
// model in the namespace, so this is where a model's slice of them is taken. A
// series whose model_name differs belongs to another model; one carrying no
// model_name at all cannot be attributed to any model. Both are dropped, which
// is exactly what the model_name matcher these queries used to carry did on the
// Prometheus side.
//
// Queries in unpartitionedReplicaQueries are left untouched — their series have
// no model identity to filter on.
//
// The copy matters: the underlying results are shared through the collector's
// per-cycle memo, so filtering in place would empty them for every model
// collected afterwards.
func filterResultsToModel(results map[string]*source.MetricResult, logicalNames []string, modelID string) {
	for _, name := range logicalNames {
		if unpartitionedReplicaQueries[name] {
			continue
		}
		if r := results[name]; r != nil {
			results[name] = filterSeries(r, func(labels map[string]string) bool {
				return labels[seriesModelLabel] == modelID
			})
		}
	}
}

// filterSeries returns a copy of result holding only the values whose labels
// satisfy keep. The input is never modified.
func filterSeries(result *source.MetricResult, keep func(labels map[string]string) bool) *source.MetricResult {
	filtered := *result
	filtered.Values = make([]source.MetricValue, 0, len(result.Values))
	for _, value := range result.Values {
		if keep(value.Labels) {
			filtered.Values = append(filtered.Values, value)
		}
	}
	return &filtered
}
