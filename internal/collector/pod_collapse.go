package collector

import (
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// collapseToPods merges the per-instance rows of each pod into a single row, so
// a domain.ReplicaMetrics is one *scale-target replica* rather than one engine
// instance.
//
// A vLLM pod running data parallelism with one API server per rank hosts DP
// independently-scraped engine instances, distinguished by the port in the
// instance label; the collector keys them "pod:port". A pod running its ranks
// behind ONE API server is a single instance whose series differ only by vLLM's
// engine label; the per-pod queries fold those ranks in PromQL by the same rules
// as below (registration/saturation.go), so it arrives here as one row already.
// Either way the row's EngineRanks says how many ranks it covers, and the two
// layouts give the same row for the same ranks. Everything downstream, though,
// counts in scale-target units:
// the optimizer's targets, MaxReplicas, GPUsPerReplica, CurrentReplicas and
// PendingReplicas are all pods (or, for LWS, groups). Emitting per-instance rows
// made the analyzers' supply arithmetic disagree with the units its result is
// spent in — a DP=4 variant would have its pod target computed from a per-
// instance capacity. Collapsing here keeps that arithmetic in one unit without
// every consumer having to know a DP factor the cluster never reports.
//
// An LWS group whose Pods each run an engine is merged one step further, by
// collapseToGroups, with the same rules.
//
// Merging is keyed by pod AND MODEL, not by pod alone -- see podModel. A warm
// pool Pod holds several models at once, and summing their capacity into one
// row would credit a variant with cache belonging to a model it is not running.
//
// How each field merges follows from what it measures:
//
//   - Capacities, queue depth, rates and engine ranks are extensive — summed. A
//     pod's KV capacity is the sum of its instances' capacities, and a request
//     served by any instance is a request served by the pod.
//   - Utilization fractions (KvCacheUsage, KvUsageInstant, KvUsageMean) are recomputed as
//     Σtokens/Σcapacity rather than averaged, so an instance with a larger cache
//     weighs proportionally more. Without capacity to weigh by they fall back to
//     the plain mean. The KV capacity, the tokens in use and the fractions are
//     taken over the instances that read their KV cache (kvRanks): an unread
//     instance is no reading, not an empty cache.
//   - The busiest rank's queue and utilization (MaxRankQueueLength,
//     MaxRankKvCacheUsage) take the max over the instances: they describe one
//     engine, the fullest, which the saturation guards judge. The capacity
//     part of the queue (CapacityQueueLength, MaxRankCapacityQueueLength)
//     merges the same way, and is known only if every instance reported it;
//     so do the landed KV fetches (LandedQueueLength,
//     MaxRankLandedQueueLength).
//   - Every other presence bit (the ...Known fields) is likewise known only if
//     every instance reported it. ITL's three states merge as described at
//     the loop: known if one rank measured a mean and none is absent;
//     empty only if every rank is and none generated tokens.
//   - Request-shape ratios (input/output tokens, service time, TTFT) are
//     weighted by RequestRate: they describe the average request, so the
//     instance serving more of them should dominate. ITL is taken over the
//     ranks that measured one and weighs by GenerationTokenRate, which is
//     close to, but not, the per-interval count its PromQL mean divides by
//     (see the merge for why); the prefix hit rate is a fraction of prompt
//     tokens and weighs by the prompt-token rate. Every other weight is the
//     count the matching PromQL mean divides by, so ranks merged here and
//     ranks folded by the per-pod queries give the same value. With no
//     traffic anywhere on the pod they fall back to the plain mean.
//   - Metadata takes the worst freshness and the oldest age across the
//     instances, so a pod is only as trustworthy as its stalest rank.
//
// Input order is preserved by first appearance of each pod. Rows are copied;
// the input slice is not modified.
func collapseToPods(instances []domain.ReplicaMetrics) []domain.ReplicaMetrics {
	if len(instances) < 2 {
		return instances
	}

	order := make([]podModel, 0, len(instances))
	byPod := make(map[podModel][]domain.ReplicaMetrics, len(instances))
	for _, m := range instances {
		k := podModel{pod: m.PodName, model: m.ModelID}
		if _, seen := byPod[k]; !seen {
			order = append(order, k)
		}
		byPod[k] = append(byPod[k], m)
	}
	if len(order) == len(instances) {
		return instances // one instance per pod: nothing to merge
	}

	pods := make([]domain.ReplicaMetrics, 0, len(order))
	for _, k := range order {
		pods = append(pods, mergePodInstances(byPod[k]))
	}
	return pods
}

// kvRanks is the rows of one pod whose KV reading its KV figures are taken
// over: the rows that read their KV cache (KvCacheUsageKnown), or every row
// where none did.
//
// A rank with no KV reading reads a utilization of 0 and no tokens in use
// (collector.attributeInstance), while its capacity is still known from the
// cache config. Summed in, its whole cache read as empty: the pod's demand
// counted only the ranks that reported, against the capacity of all of them,
// and its utilization was diluted by the missing rank. An unread rank is no
// reading, so it adds neither tokens nor capacity, and the pod's KV figures
// are those of the ranks that read one. Its KvCacheUsageKnown stays false.
// Where no rank read one there is nothing to take them over, and the pod
// keeps them as one unread row keeps its own.
func kvRanks(group []domain.ReplicaMetrics) []domain.ReplicaMetrics {
	read := make([]domain.ReplicaMetrics, 0, len(group))
	for _, m := range group {
		if m.KvCacheUsageKnown {
			read = append(read, m)
		}
	}
	if len(read) == 0 {
		return group
	}
	return read
}

// podModel is the merge key: one pod's ranks OF ONE MODEL.
//
// The pod alone is not enough, and the case that breaks it is the warm pool. An
// ordinary Pod belongs to exactly one variant, so its rows can only be DP ranks
// of the same engine. A POOL Pod holds several models at once -- that is what a
// warm set is -- each on its own port, and the collector keys instances
// "pod:port", so they arrive as several rows for one Pod.
//
// Merging those would sum the KV capacity of unrelated models. On a lent Pod
// every row carries the variant it is lent to, so the sleepers' cache would be
// added to the awake model's supply: the variant is told it has more capacity
// than the engine serving it has, which is the direction that causes a
// scale-DOWN the fleet cannot then serve.
//
// Data parallelism is ranks of the SAME model, so the model separates the two.
type podModel struct {
	pod   string
	model string
}

// mergePodInstances merges one pod's instance rows per the rules documented on
// collapseToPods. group is non-empty.
func mergePodInstances(group []domain.ReplicaMetrics) domain.ReplicaMetrics {
	if len(group) == 1 {
		return group[0]
	}

	// Identity is shared by construction: the rows were grouped by pod, and a
	// pod belongs to one variant of one model.
	pod := group[0]

	pod.NumGpuBlocks = 0
	pod.TotalKvCapacityTokens = 0
	pod.EngineRanks = 0
	pod.TokensInUse = 0
	pod.QueueLength = 0
	pod.MaxRankQueueLength = 0
	pod.MaxRankKvCacheUsage = 0
	pod.CapacityQueueLength = 0
	pod.MaxRankCapacityQueueLength = 0
	pod.LandedQueueLength = 0
	pod.MaxRankLandedQueueLength = 0
	pod.RequestRate = 0
	pod.GenerationTokenRate = 0
	pod.RunningRequests = 0
	pod.PreemptionRate = 0

	var weightedKvUsage, weightedKvInstant, weightedKvMean float64
	// Known only if every rank reported it: a rank with no series would
	// otherwise be averaged in as an empty cache.
	pod.KvUsageInstantKnown = true
	pod.KvUsageMeanKnown = true
	// The same for the capacity part of the queue: a rank without it would
	// count none of its queue as waiting for capacity.
	pod.CapacityQueueKnown = true
	pod.LandedQueueKnown = true
	pod.PreemptionRateKnown = true
	pod.KvCacheUsageKnown = true
	pod.PrefillComputedTokenRateKnown = true
	pod.GenerationTokenRateKnown = true
	pod.RequestRateKnown = true
	pod.RunningRequestsKnown = true
	pod.QueueLengthKnown = true
	pod.AvgServiceTimeKnown = true
	pod.AvgTTFTKnown = true
	// ITL has three states (domain.ITLState). The pod's mean is known when
	// at least one rank measured one (Finite) and no rank is Absent: a
	// missing rank would hide its own mean, so any Absent rank makes the pod
	// Absent. It is Empty only when every rank is Empty and none generated
	// tokens.
	//
	// The mean is taken over the Finite ranks only (AvgITL below). An Empty
	// rank has no inter-token interval to give, even when it GENERATED
	// tokens (max_tokens=1 requests give a generation rate and no interval).
	// Weighing it in by its generation rate would add its tokens at an ITL
	// of 0 and read the pod low, which prices mu high. So an Empty rank,
	// with or without tokens, neither enters the mean nor blocks Finite. A
	// pod whose ranks are all Empty and one of which generated tokens stays
	// Absent: it served tokens and measured no interval, so it is neither a
	// mean nor an idle window.
	itlAllEmpty, itlNoneAbsent, itlEmptyGenerated := true, true, false
	itlFinite := make([]domain.ReplicaMetrics, 0, len(group))
	// The ranks whose KV reading the pod's KV figures are taken over: every
	// rank that read one, or every rank where none did (see kvRanks).
	kvRows := kvRanks(group)
	for _, m := range kvRows {
		pod.NumGpuBlocks += m.NumGpuBlocks
		pod.TotalKvCapacityTokens += m.TotalKvCapacityTokens
		pod.TokensInUse += m.TokensInUse
		weightedKvUsage += m.KvCacheUsage * float64(m.TotalKvCapacityTokens)
		weightedKvInstant += m.KvUsageInstant * float64(m.TotalKvCapacityTokens)
		weightedKvMean += m.KvUsageMean * float64(m.TotalKvCapacityTokens)
	}
	for _, m := range group {
		pod.KvUsageInstantKnown = pod.KvUsageInstantKnown && m.KvUsageInstantKnown
		pod.KvUsageMeanKnown = pod.KvUsageMeanKnown && m.KvUsageMeanKnown
		pod.PreemptionRateKnown = pod.PreemptionRateKnown && m.PreemptionRateKnown
		pod.CapacityQueueKnown = pod.CapacityQueueKnown && m.CapacityQueueKnown
		pod.LandedQueueKnown = pod.LandedQueueKnown && m.LandedQueueKnown
		pod.KvCacheUsageKnown = pod.KvCacheUsageKnown && m.KvCacheUsageKnown
		pod.PrefillComputedTokenRateKnown = pod.PrefillComputedTokenRateKnown && m.PrefillComputedTokenRateKnown
		pod.GenerationTokenRateKnown = pod.GenerationTokenRateKnown && m.GenerationTokenRateKnown
		pod.RequestRateKnown = pod.RequestRateKnown && m.RequestRateKnown
		pod.RunningRequestsKnown = pod.RunningRequestsKnown && m.RunningRequestsKnown
		pod.QueueLengthKnown = pod.QueueLengthKnown && m.QueueLengthKnown
		pod.AvgServiceTimeKnown = pod.AvgServiceTimeKnown && m.AvgServiceTimeKnown
		pod.AvgTTFTKnown = pod.AvgTTFTKnown && m.AvgTTFTKnown
		state := m.ITLState()
		if state == domain.ITLFinite {
			itlFinite = append(itlFinite, m)
		}
		itlAllEmpty = itlAllEmpty && state == domain.ITLEmpty
		itlNoneAbsent = itlNoneAbsent && state != domain.ITLAbsent
		itlEmptyGenerated = itlEmptyGenerated || (state == domain.ITLEmpty && m.GenerationTokenRate > 0)
		pod.CapacityQueueLength += m.CapacityQueueLength
		pod.MaxRankCapacityQueueLength = max(pod.MaxRankCapacityQueueLength, m.BusiestRankCapacityQueue())
		pod.LandedQueueLength += m.LandedQueueLength
		pod.MaxRankLandedQueueLength = max(pod.MaxRankLandedQueueLength, m.BusiestRankLandedQueue())
		// Ranks(), not EngineRanks: a row without a cache_config_info series
		// is still one engine, and the pod still has one rank per row.
		pod.EngineRanks += m.Ranks()
		pod.QueueLength += m.QueueLength
		// The busiest rank of the pod is the busiest rank of its busiest
		// row: a max, as the per-pod query takes it over ranks behind one
		// API server. Each row's figure is read through the row's own ranks,
		// so a row of one rank gives its queue and utilization as they are.
		pod.MaxRankQueueLength = max(pod.MaxRankQueueLength, m.BusiestRankQueue())
		pod.MaxRankKvCacheUsage = max(pod.MaxRankKvCacheUsage, m.BusiestRankKvUsage())
		pod.RequestRate += m.RequestRate
		pod.GenerationTokenRate += m.GenerationTokenRate
		pod.RunningRequests += m.RunningRequests
		pod.PreemptionRate += m.PreemptionRate
	}

	if !pod.CapacityQueueKnown {
		pod.CapacityQueueLength, pod.MaxRankCapacityQueueLength = 0, 0
	}
	if !pod.LandedQueueKnown {
		pod.LandedQueueLength, pod.MaxRankLandedQueueLength = 0, 0
	}
	pod.AvgITLKnown = len(itlFinite) > 0 && itlNoneAbsent
	pod.AvgITLEmpty = itlAllEmpty && !itlEmptyGenerated

	// BlockSize is a per-instance config value, uniform across a pod's ranks,
	// so the first is kept; the capacity is the sum of the ranks' own.
	capacity := float64(pod.TotalKvCapacityTokens)
	if capacity > 0 {
		pod.KvCacheUsage = weightedKvUsage / capacity
		pod.KvUsageInstant = weightedKvInstant / capacity
		pod.KvUsageMean = weightedKvMean / capacity
	} else {
		pod.KvCacheUsage = mean(kvRows, func(m domain.ReplicaMetrics) float64 { return m.KvCacheUsage })
		pod.KvUsageInstant = mean(kvRows, func(m domain.ReplicaMetrics) float64 { return m.KvUsageInstant })
		pod.KvUsageMean = mean(kvRows, func(m domain.ReplicaMetrics) float64 { return m.KvUsageMean })
	}

	pod.AvgInputTokens = weightedByRequestRate(group, func(m domain.ReplicaMetrics) float64 { return m.AvgInputTokens })
	pod.AvgOutputTokens = weightedByRequestRate(group, func(m domain.ReplicaMetrics) float64 { return m.AvgOutputTokens })
	pod.AvgOutputTokensSquared, pod.AvgOutputTokensSquaredKnown = mergeOutputSquared(group)
	// Weighted like their [5m] siblings: both are per-request costs, so the
	// instance that served more requests counts for more.
	pod.AvgOutputTokensRecent = weightedByRequestRate(group, func(m domain.ReplicaMetrics) float64 { return m.AvgOutputTokensRecent })
	pod.AvgInputTokensRecent = weightedByRequestRate(group, func(m domain.ReplicaMetrics) float64 { return m.AvgInputTokensRecent })
	// ITL is the mean over the Finite ranks, each weighted by the tokens it
	// generated. An Empty rank has no interval at all, so it is left out.
	// Falls back to the request rate when no Finite rank reports a
	// generation rate.
	//
	// The per-pod ITL query, for ranks behind one API server, divides by the
	// ITL count instead: one per inter-token interval, so a rank's tokens
	// less one first token per request (and, under speculative decoding, one
	// count per step, not per token). The two weights differ only by that
	// first token, so they agree unless requests are a few tokens long:
	// 1 req/s of 100 tokens at 20ms beside 50 req/s of 2 tokens at 60ms reads
	// 40ms here and 33.4ms per interval.
	//
	// Weighing by intervals here would need GenerationTokenRate -
	// RequestRate, and that is not a steady-state count: RequestRate counts
	// FINISHED requests, so it is zero through a long generation and bursts
	// when a batch drains. A busy rank would clamp to weight 0 for a cycle
	// and drop out of the mean, and dropping a slow rank reads the pod's ITL
	// low, the unsafe side. Token weights are smooth. Where they differ from
	// the per-interval mean they weigh a rank serving short requests more,
	// and short requests carry more prefill per decoded token, which usually
	// makes that rank the slower one: the pod then reads higher, the safe
	// side. That is usual, not certain; a hot rank of long requests reads a
	// little low instead (the dp8-0 fixture: 0.042411 against 0.042428).
	//
	// The value is computed even when an Absent rank makes the state Absent:
	// readers that gate on the value rather than the state get the Finite
	// ranks' mean, not one diluted by the missing rank. With no Finite rank
	// there is no mean, and AvgITL is 0, so a reader of AvgITL > 0 sees no
	// reading.
	pod.AvgITL = 0
	if len(itlFinite) > 0 {
		pod.AvgITL = weightedBy(itlFinite, func(m domain.ReplicaMetrics) float64 { return m.AvgITL },
			func(m domain.ReplicaMetrics) float64 { return m.GenerationTokenRate })
	}
	// Per step, so weighted by each rank's steps: the tokens it generated
	// over the tokens a step emits, G / (1 + E). Weighting by the tokens
	// alone gave a high-acceptance rank more than its share and over-stated
	// E, the direction that under-orders. It covers the ranks AvgITL covers,
	// the Finite ones, since 1 + E divides that mean: an Empty rank ran no
	// decode step to count, and an Absent rank's ITL is not in the mean.
	// Known only when every Finite rank was read, so a rank that speculates
	// and was not read keeps the pod unknown. The pod's AvgITL above is
	// token-weighted, so dividing it by 1 + this E is exact only when its
	// ranks run alike (equal ITL and E), the normal homogeneous data-parallel
	// layout; ranks behind one API server are summed exactly in PromQL and
	// never reach this merge.
	pod.SpecAcceptedPerStepKnown = len(itlFinite) > 0
	for _, m := range itlFinite {
		pod.SpecAcceptedPerStepKnown = pod.SpecAcceptedPerStepKnown && m.SpecAcceptedPerStepKnown
	}
	pod.SpecAcceptedPerStep = 0
	if pod.SpecAcceptedPerStepKnown {
		pod.SpecAcceptedPerStep = weightedBy(itlFinite, func(m domain.ReplicaMetrics) float64 { return m.SpecAcceptedPerStep },
			func(m domain.ReplicaMetrics) float64 {
				return m.GenerationTokenRate / (1 + max(m.SpecAcceptedPerStep, 0))
			})
	}
	// Weighted like AvgITL: both are per-request costs, so the engine instance
	// that served more requests should count for more when merging a pod's
	// instances into one replica.
	pod.AvgServiceTime = weightedByRequestRate(group, func(m domain.ReplicaMetrics) float64 { return m.AvgServiceTime })
	pod.AvgTTFT = weightedByRequestRate(group, func(m domain.ReplicaMetrics) float64 { return m.AvgTTFT })
	// SUMMED, not weighted: the engines of one pod each compute part of
	// the prefill work and their token rates add. Averaging them would
	// halve a two-engine replica's capacity.
	pod.PrefillComputedTokenRate = 0
	for _, m := range group {
		pod.PrefillComputedTokenRate += m.PrefillComputedTokenRate
	}
	// The hit rate is a fraction of the prompt tokens looked up, so each
	// instance weighs by its prompt-token rate, as the per-pod query weighs a
	// rank by its prefix_cache_queries_total. Falls back to the request rate.
	pod.PrefixCacheHitRate = weightedBy(group, func(m domain.ReplicaMetrics) float64 { return m.PrefixCacheHitRate },
		func(m domain.ReplicaMetrics) float64 { return m.RequestRate * m.AvgInputTokens })

	// The TTFT model's inputs (ttft_inputs.go): each bound's rate summed
	// over the ranks, the means weighted by their own counts where the row
	// has them and by request rate otherwise (mergeKnownMean), each present
	// only when every rank had it.
	pod.PromptTokensBuckets = mergeBuckets(group, func(m domain.ReplicaMetrics) []domain.LengthBucket { return m.PromptTokensBuckets })
	pod.ComputedTokensBuckets = mergeBuckets(group, func(m domain.ReplicaMetrics) []domain.LengthBucket { return m.ComputedTokensBuckets })
	pod.OutputTokensBuckets = mergeBuckets(group, func(m domain.ReplicaMetrics) []domain.LengthBucket { return m.OutputTokensBuckets })
	pod.TTFTBuckets = mergeBuckets(group, func(m domain.ReplicaMetrics) []domain.LatencyBucket { return m.TTFTBuckets })
	pod.QueueTimeBuckets = mergeBuckets(group, func(m domain.ReplicaMetrics) []domain.LatencyBucket { return m.QueueTimeBuckets })
	pod.TPOTBuckets = mergeBuckets(group, func(m domain.ReplicaMetrics) []domain.LatencyBucket { return m.TPOTBuckets })
	pod.KVReuseGapBuckets = mergeBuckets(group, func(m domain.ReplicaMetrics) []domain.LatencyBucket { return m.KVReuseGapBuckets })
	pod.KVIdleBeforeEvictBuckets = mergeBuckets(group, func(m domain.ReplicaMetrics) []domain.LatencyBucket {
		return m.KVIdleBeforeEvictBuckets
	})
	pod.IterationTokensBuckets = mergeBuckets(group, func(m domain.ReplicaMetrics) []domain.LengthBucket {
		return m.IterationTokensBuckets
	})
	pod.PrefillTimeBuckets = mergeBuckets(group, func(m domain.ReplicaMetrics) []domain.LatencyBucket { return m.PrefillTimeBuckets })
	pod.DecodeTimeBuckets = mergeBuckets(group, func(m domain.ReplicaMetrics) []domain.LatencyBucket { return m.DecodeTimeBuckets })
	pod.KVTransferTimeBuckets = mergeBuckets(group, func(m domain.ReplicaMetrics) []domain.LatencyBucket {
		return m.KVTransferTimeBuckets
	})
	pod.AvgQueueTime, pod.AvgQueueTimeKnown = mergeKnownMean(group, func(m domain.ReplicaMetrics) (float64, bool) {
		return m.AvgQueueTime, m.AvgQueueTimeKnown
	}, queueTimeCountRate)
	pod.AvgPrefillTime, pod.AvgPrefillTimeKnown = mergeKnownMean(group, func(m domain.ReplicaMetrics) (float64, bool) {
		return m.AvgPrefillTime, m.AvgPrefillTimeKnown
	}, nil)
	pod.AvgKVTransferTime, pod.AvgKVTransferTimeKnown = mergeKnownMean(group, func(m domain.ReplicaMetrics) (float64, bool) {
		return m.AvgKVTransferTime, m.AvgKVTransferTimeKnown
	}, nil)
	// Summed, as the pod's queue length is: each rank's least summed is a
	// floor under the pod's own least, and tighter than the largest rank's.
	pod.QueueMin, pod.QueueMinKnown = mergeKnownSum(group, func(m domain.ReplicaMetrics) (float64, bool) {
		return m.QueueMin, m.QueueMinKnown
	})
	// Its capacity part the same way: each instance's least of its summed
	// wait, summed. Above zero, some instance's ranks waited for capacity at
	// every sample; a wait that moved from one instance to another reads as
	// none, the safe side. Its query failed for the row if it failed for any
	// instance: one query reads them all.
	pod.CapacityQueueMin, pod.CapacityQueueMinKnown = mergeKnownSum(group, func(m domain.ReplicaMetrics) (float64, bool) {
		return m.CapacityQueueMin, m.CapacityQueueMinKnown
	})
	for _, m := range group {
		pod.CapacityQueueMinFailed = pod.CapacityQueueMinFailed || m.CapacityQueueMinFailed
	}
	// The cache tiers (cache_tiers.go): rates, summed over the ranks, each
	// present only when every rank had it.
	pod.ExternalPrefixCacheHitTokenRate, pod.ExternalPrefixCacheHitTokenRateKnown = mergeKnownSum(group,
		func(m domain.ReplicaMetrics) (float64, bool) {
			return m.ExternalPrefixCacheHitTokenRate, m.ExternalPrefixCacheHitTokenRateKnown
		})
	pod.ExternalPrefixCacheQueryTokenRate, pod.ExternalPrefixCacheQueryTokenRateKnown = mergeKnownSum(group,
		func(m domain.ReplicaMetrics) (float64, bool) {
			return m.ExternalPrefixCacheQueryTokenRate, m.ExternalPrefixCacheQueryTokenRateKnown
		})
	pod.CachedTokenRateBySource = mergeSources(group)
	pod.KVTransferRates = mergeTransfers(group)
	pod.KVTierTokens, pod.KVTierBytes = mergeTierSizes(group)
	// The /dev/shm mount is the Pod's, read beside any rank's tier.
	for _, m := range group {
		if m.DevShmKnown {
			pod.DevShmKnown, pod.DevShmMemory, pod.DevShmSizeLimit = true, m.DevShmMemory, m.DevShmSizeLimit
			break
		}
	}
	pod.ExternalKVTransferTokenRate, pod.ExternalKVTransferTokenRateKnown = mergeKnownSum(group,
		func(m domain.ReplicaMetrics) (float64, bool) {
			return m.ExternalKVTransferTokenRate, m.ExternalKVTransferTokenRateKnown
		})
	pod.KVFetchInProgress, pod.KVFetchInProgressKnown = mergeKnownSum(group,
		func(m domain.ReplicaMetrics) (float64, bool) { return m.KVFetchInProgress, m.KVFetchInProgressKnown })
	mergeFrontend(&pod, group)

	pod.Metadata = mergeMetadata(group)
	return pod
}

// weightedByRequestRate averages field across the group weighted by each
// instance's RequestRate, falling back to the plain mean when the pod is idle
// (every rate zero) and so carries no traffic to weigh by.
func weightedByRequestRate(group []domain.ReplicaMetrics, field func(domain.ReplicaMetrics) float64) float64 {
	var weighted, totalRate float64
	for _, m := range group {
		weighted += field(m) * m.RequestRate
		totalRate += m.RequestRate
	}
	if totalRate > 0 {
		return weighted / totalRate
	}
	return mean(group, field)
}

// weightedBy averages field across the group weighted by weight, falling back
// to weightedByRequestRate when no instance carries any weight, or a weight is
// not a finite non-negative number.
func weightedBy(group []domain.ReplicaMetrics, field, weight func(domain.ReplicaMetrics) float64) float64 {
	var weighted, total float64
	for _, m := range group {
		w := weight(m)
		if !(w >= 0) || math.IsInf(w, 0) {
			return weightedByRequestRate(group, field)
		}
		weighted += field(m) * w
		total += w
	}
	if total > 0 {
		return weighted / total
	}
	return weightedByRequestRate(group, field)
}

// mean returns the arithmetic mean of field across the group. group is non-empty.
func mean(group []domain.ReplicaMetrics, field func(domain.ReplicaMetrics) float64) float64 {
	var sum float64
	for _, m := range group {
		sum += field(m)
	}
	return sum / float64(len(group))
}

// mergeMetadata reports the pod as only as fresh as its least fresh instance:
// the worst FreshnessStatus and the oldest Age. Returns nil when no instance
// carried metadata.
func mergeMetadata(group []domain.ReplicaMetrics) *domain.ReplicaMetricsMetadata {
	var merged *domain.ReplicaMetricsMetadata
	for _, m := range group {
		if m.Metadata == nil {
			continue
		}
		if merged == nil {
			copied := *m.Metadata
			merged = &copied
			continue
		}
		if m.Metadata.Age > merged.Age {
			merged.Age = m.Metadata.Age
		}
		if freshnessSeverity[m.Metadata.FreshnessStatus] > freshnessSeverity[merged.FreshnessStatus] {
			merged.FreshnessStatus = m.Metadata.FreshnessStatus
		}
		if m.Metadata.CollectedAt.After(merged.CollectedAt) {
			merged.CollectedAt = m.Metadata.CollectedAt
		}
	}
	return merged
}

// mergeOutputSquared is the pod's E[O^2] bound, weighted as AvgOutputTokens
// is (weightedByRequestRate), so the two divide into the pod's spread of
// output lengths.
//
// It is known only when every rank that completed requests (AvgOutputTokens
// > 0) read one: a rank without a histogram would otherwise count as no
// spread. A rank with no output length adds nothing only while it carries no
// weight. One that reports a request rate (its mean series missing, the rate
// present) would weigh both the mean and the bound with a zero, dividing
// each by the same share, which multiplies their ratio by its inverse: two
// equal ranks, one without a mean, doubled the spread. So a rank with a rate
// and no output length leaves the pod unknown. With no rate anywhere the
// merge falls back to a plain mean, which counts every rank, so it is known
// only when every rank completed requests.
func mergeOutputSquared(group []domain.ReplicaMetrics) (float64, bool) {
	var counted int
	var rate float64
	for _, m := range group {
		rate += m.RequestRate
		if !(m.AvgOutputTokens > 0) {
			if m.RequestRate > 0 {
				return 0, false
			}
			continue
		}
		if !m.AvgOutputTokensSquaredKnown {
			return 0, false
		}
		counted++
	}
	if counted == 0 || (!(rate > 0) && counted < len(group)) {
		return 0, false
	}
	return weightedByRequestRate(group, func(m domain.ReplicaMetrics) float64 { return m.AvgOutputTokensSquared }), true
}
