/*
Copyright 2025 The llm-d Authors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package collector provides replica metrics collection functionality.
//
// This package provides ReplicaMetricsCollector which collects replica-level
// metrics for both saturation analysis and queueing model analysis using the
// source infrastructure. Saturation metrics (KV cache, queue length, token
// capacity), per-request timings (average ITL, average service time) and the
// throughput analyzer's rates are collected together and exposed via the
// shared ReplicaMetrics struct.
//
// # Pod label fallback
//
// Every replica series passes through buildInstanceKey (attribute.go), which takes
// the Pod's name from the labels through seriesPodName
// (pod_serving_state.go) with a two-step fallback: "pod", then "pod_name".
//
// Engine metrics are typically scraped via a PodMonitor or ServiceMonitor that
// applies the Prometheus operator's default target-relabeling, which produces
// a "pod" label. Some scrape configurations (e.g., raw Prometheus scrape jobs,
// kube-state-metrics–style configs) instead expose the pod identity as
// "pod_name". The fallback handles both conventions so the collector works
// regardless of how the Prometheus scrape is configured.
package collector

import (
	"context"
	"fmt"
	"sync"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/locator"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/metrics"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils/scaletarget"
	llmdvariant "github.com/llm-d-incubation/llm-d-scaling-manager/internal/variant"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/clock"
)

// BridgeResolver answers which variant a warm-pool Pod is lent to right now,
// and since when.
// The decision store implements it; the collector takes it as an interface so
// that collecting does not import deciding -- the lending is a decision
// output that reaches the collector as an input, the way everything else the
// collector attributes by does.
type BridgeResolver interface {
	LendFor(namespace, pod string, maxAge time.Duration, now time.Time) (string, time.Time, bool)
}

// ReplicaMetricsCollector collects replica-level metrics for both saturation
// analysis and queueing model analysis using the source infrastructure.
//
// One collection is four steps, one file each: the queries (query.go), the
// series into per-instance data (extract.go), each instance into the row the
// analyzers read -- or a reason it is not one (attribute.go), with the
// series' freshness classified beside it (freshness.go); then the instances
// of one Pod are merged into its replica (pod_collapse.go). Around them:
// engine_queries.go names the queries per engine and merges and filters their
// results; pod_serving_state.go reads the Pods' serving state (gone, Ready,
// started) once per namespace per cycle; query.go also holds the two
// model-level collectors that share refreshShared's memo.
type ReplicaMetricsCollector struct {
	source    source.MetricsSource
	k8sClient client.Client
	// bridges says which Pods are lent bridges this cycle and to whom. Nil
	// means no warm pool: no Pod is a bridge.
	bridges BridgeResolver

	// kvTierNamer says which scale targets name a KV tier (SetKVTierNamer).
	// Nil: no tier's inputs are read on a scaling cycle.
	kvTierNamer KVTierNamer
	// apiReader is UNCACHED, and is how Pod serving state is read. The manager's
	// cache holds no Pods, so reading them through k8sClient would start a Pod
	// informer -- cluster-wide on a cluster-scoped install. See podStates.
	apiReader client.Reader
	recorder  record.EventRecorder
	locator   locator.PodLocator
	// metricsAvailableState tracks whether metrics were available in the previous
	// cycle for each VA (keyed by namespace/name). Used for edge-triggered events.
	metricsAvailableState map[string]bool
	mu                    sync.Mutex

	// cycleResults memoizes query results for the span of one optimize cycle,
	// keyed by query name and parameters. The queries are namespace-scoped (the
	// EPP flow-control ones cluster-scoped), so their key does not mention the
	// model and every model in a namespace reads the first one's fetch.
	// Nil outside a cycle — see BeginCycle.
	cycleResults map[source.CacheKey]*source.MetricResult
	// cyclePods is namespace -> pod name -> serving state, listed once per
	// namespace per cycle. Nil outside a cycle, like cycleResults.
	cyclePods map[string]namespacePods
	// cycleRecord is whether this cycle issues the queries only a learner
	// recording reads (BeginRecordingCycle). Part of the cycle: false outside
	// one, and cleared by EndCycle, so it can never outlive the recording
	// that asked for it.
	cycleRecord bool
	// cycleTimings is whether this recording cycle issues the timing
	// histograms too (timingReplicaQueries, BeginRecordingCycleWith). Never
	// set without cycleRecord, and cleared by EndCycle like it.
	cycleTimings bool
	// cycleRouterDetail is whether this recording cycle issues the router's
	// per-request token histograms too (RouterDetailQueries,
	// RecordRouterDetail). Never set without cycleRecord, and cleared by
	// BeginRecordingCycleWith and EndCycle.
	cycleRouterDetail bool
	// cycleRouterGate is whether this recording cycle reads the router's
	// gate (RecordRouterGate, CollectRouterGate). Never set without
	// cycleRecord, and cleared by BeginRecordingCycleWith and EndCycle.
	cycleRouterGate bool
	// gateReader is how the router's configuration is read through the
	// Kubernetes API (SetRouterGateReader): uncached, so a read starts no
	// informer and a Forbidden is the API's answer. Nil reads none: the
	// gate is the metrics' alone (a capture has no API).
	gateReader client.Reader
	// gateReads caches each read of the router's configuration for
	// routerGateRefresh, by namespace and pool (or namespace alone for the
	// coordinator). Guarded by cycleMu.
	gateReads map[string]gateRead
	// cycleTTFTNamespaces is the namespaces this cycle reads the TTFT
	// pricing's inputs for (ReadTTFTInputsIn). Part of the cycle, like
	// cycleRecord.
	cycleTTFTNamespaces map[string]bool
	// cyclePredictNamespaces is the namespaces this cycle reads the
	// slo analyzer's v2 models' inputs for (ReadPredictionInputsIn), and
	// cyclePredictRows the rows it read them into, by namespace/model
	// (PredictionRows). Part of the cycle, like cycleRecord.
	cyclePredictNamespaces map[string]bool
	cyclePredictRows       map[string][]domain.ReplicaMetrics
	// cycleKVTransferNamespaces is the namespaces this cycle reads the KV
	// transfer row's inputs for (ReadKVTransferInputsIn). Part of the
	// cycle, like cycleRecord.
	cycleKVTransferNamespaces map[string]bool
	cycleMu                   sync.Mutex
	// warnedLWSGroups is the namespace/group keys warnLWSRanks has warned
	// about, so it says so once per group, not every cycle. Guarded by
	// cycleMu.
	warnedLWSGroups map[string]bool
	// clock is what collectedAt is read from: the instant the rows are
	// stamped with, their freshness is judged at and a Pod's uptime is
	// measured to. Nil reads the wall clock (now).
	clock clock.PassiveClock
}

// RecordsTTFTInputs reports whether the open cycle issues the queries whose
// results only a learner recording reads (docs/proposals/analyzer-learner.md,
// 2.9): the per-pod TTFT inputs (recordOnlyReplicaQueries and
// ttftReadReplicaQueries), the router's TPOT and flow-control wait histograms,
// and the flow-control pools. False outside a cycle and in a cycle opened by
// BeginCycle: none of them is issued, the rows, the router latency and the
// pools carry none of their fields, and only ReadTTFTInputsIn asks for the
// three the TTFT pricing reads.
func (c *ReplicaMetricsCollector) RecordsTTFTInputs() bool {
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	return c.cycleRecord
}

// recordsTimings reports whether the open cycle issues the timing histograms
// (timingReplicaQueries): a recording cycle opened with its timing option.
func (c *ReplicaMetricsCollector) recordsTimings() bool {
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	return c.cycleTimings
}

// RecordRouterDetail turns on, for the open recording cycle, the router's
// per-request token histograms (RouterDetailQueries): the recording's
// router-detail option (learnrec.Options.RouterDetail, the capture's
// RecordRouterDetail). Call it after BeginRecordingCycleWith. It does
// nothing outside a cycle or in a cycle that does not record, and
// BeginRecordingCycleWith and EndCycle turn it off again, so a cycle that
// never calls it issues exactly what it did before the option existed.
func (c *ReplicaMetricsCollector) RecordRouterDetail(on bool) {
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	if c.cycleResults == nil {
		return
	}
	c.cycleRouterDetail = c.cycleRecord && on
}

// recordsRouterDetail reports whether the open cycle issues the router's
// per-request token histograms (RecordRouterDetail).
func (c *ReplicaMetricsCollector) recordsRouterDetail() bool {
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	return c.cycleRouterDetail
}

// ReadTTFTInputsIn names the namespaces whose replica collections this cycle
// issue the queries the TTFT pricing reads (ttftReadReplicaQueries), each once
// per namespace through the cycle's memo, whether or not a recording is on.
// By namespace and not by model: the queries are namespace-scoped, so a
// model's series cost its neighbours nothing to read, and every model of the
// namespace gets the same rows whatever order they are collected in. Outside
// a cycle it does nothing, and EndCycle clears it.
func (c *ReplicaMetricsCollector) ReadTTFTInputsIn(namespaces map[string]bool) {
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	if c.cycleResults == nil {
		return
	}
	c.cycleTTFTNamespaces = namespaces
}

// ReadKVTransferInputsIn names the namespaces whose replica collections
// this cycle issue the queries the KV transfer row reads
// (kvTransferReadReplicaQueries), each once per namespace through the
// cycle's memo: the namespaces holding a variant whose engine arguments
// name a KV connector or an offload, while the row is read. By namespace,
// as ReadTTFTInputsIn is: the queries are namespace-scoped. Outside a
// cycle it does nothing, and EndCycle clears it.
func (c *ReplicaMetricsCollector) ReadKVTransferInputsIn(namespaces map[string]bool) {
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	if c.cycleResults == nil {
		return
	}
	c.cycleKVTransferNamespaces = namespaces
}

// readsKVTransferInputs reports whether this cycle reads the KV transfer
// row's inputs for namespace (ReadKVTransferInputsIn).
func (c *ReplicaMetricsCollector) readsKVTransferInputs(namespace string) bool {
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	return c.cycleKVTransferNamespaces[namespace]
}

// readsTTFTInputs reports whether this cycle reads the TTFT pricing's inputs
// for namespace (ReadTTFTInputsIn).
func (c *ReplicaMetricsCollector) readsTTFTInputs(namespace string) bool {
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	return c.cycleTTFTNamespaces[namespace]
}

// NewReplicaMetricsCollector creates a new replica metrics collector.
func NewReplicaMetricsCollector(metricsSource source.MetricsSource, k8sClient client.Client, apiReader client.Reader, recorder record.EventRecorder, podLocator locator.PodLocator) *ReplicaMetricsCollector {
	return &ReplicaMetricsCollector{
		source:                metricsSource,
		k8sClient:             k8sClient,
		apiReader:             apiReader,
		recorder:              recorder,
		locator:               podLocator,
		metricsAvailableState: make(map[string]bool),
	}
}

// SetClock sets the clock the collector stamps its rows with. A capture of a
// past window (internal/whatifsource) collects as of each step's instant,
// so the rows read fresh and a Pod's uptime is measured at that instant, not
// at the wall clock's. Nil restores the wall clock.
func (c *ReplicaMetricsCollector) SetClock(clk clock.PassiveClock) {
	c.clock = clk
}

// now is the collector's clock reading: the wall clock unless SetClock set
// another.
func (c *ReplicaMetricsCollector) now() time.Time {
	if c.clock == nil {
		return time.Now()
	}
	return c.clock.Now()
}

// SetBridgeResolver names where the warm pool's lending is read from. The
// engine wires the decision store here; a collector without one attributes
// every Pod by its owner walk alone.
func (c *ReplicaMetricsCollector) SetBridgeResolver(r BridgeResolver) {
	c.bridges = r
}

// warmPoolLendingMaxAge is how old the pool's lending map may be before a Pod in
// it stops being treated as a bridge.
//
// The pool republishes every reconcile pass (5s), so anything approaching this
// means its reconciler has stopped. Attributing a Pod to a variant on a lending
// that may since have ended would add demand for load nobody is carrying, and
// keep adding it for as long as the controller ran.
const warmPoolLendingMaxAge = 2 * time.Minute

// bridgeFor asks the resolver, if there is one, whether pod is a lent bridge,
// and when its current lend began.
func (c *ReplicaMetricsCollector) bridgeFor(namespace, pod string) (string, time.Time, bool) {
	if c.bridges == nil {
		return "", time.Time{}, false
	}
	return c.bridges.LendFor(namespace, pod, warmPoolLendingMaxAge, c.now())
}

// BeginCycle opens an optimize cycle, arming the memo that lets every model in a
// namespace share one execution of the namespace-scoped queries (read by
// refreshShared in query.go) and one listing of the namespace's Pods (read by
// servingState in pod_serving_state.go). Pair it with EndCycle.
//
// Sharing is deliberately opt-in per cycle rather than time-based: results are
// reused only within the collection they were fetched for, never carried into
// the next one. A caller that drives the collector without opening a cycle
// leaves the memo nil and refreshes independently every time — correct, just
// without the sharing.
func (c *ReplicaMetricsCollector) BeginCycle() {
	c.BeginRecordingCycle(false)
}

// BeginRecordingCycle is BeginCycle, with the queries only a learner
// recording reads on for this cycle when record is set (RecordsTTFTInputs).
// The engine passes whether its recorder is writing this cycle
// (Engine.beginCollectorCycle); EndCycle turns them off again.
func (c *ReplicaMetricsCollector) BeginRecordingCycle(record bool) {
	c.BeginRecordingCycleWith(record, false)
}

// BeginRecordingCycleWith is BeginRecordingCycle, with the per-request timing
// histograms (timingReplicaQueries) issued too when both record and timings
// are set: the recording's timing option (learnrec.Options.Timings, the
// capture's RecordTimings). Without timings a recording cycle issues exactly
// what BeginRecordingCycle does.
func (c *ReplicaMetricsCollector) BeginRecordingCycleWith(record, timings bool) {
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	c.cycleResults = make(map[source.CacheKey]*source.MetricResult)
	c.cyclePods = make(map[string]namespacePods)
	c.cycleRecord = record
	c.cycleTimings = record && timings
	c.cycleRouterDetail = false
	c.cycleRouterGate = false
	c.cycleTTFTNamespaces = nil
	c.cyclePredictNamespaces = nil
	c.cycleKVTransferNamespaces = nil
	c.cyclePredictRows = nil
}

// EndCycle closes the cycle opened by BeginCycle and releases the memoized
// results.
func (c *ReplicaMetricsCollector) EndCycle() {
	c.cycleMu.Lock()
	defer c.cycleMu.Unlock()
	c.cycleRecord = false
	c.cycleTimings = false
	c.cycleRouterDetail = false
	c.cycleRouterGate = false
	c.cycleTTFTNamespaces = nil
	c.cyclePredictNamespaces = nil
	c.cycleKVTransferNamespaces = nil
	c.cyclePredictRows = nil
	c.cycleResults = nil
	c.cyclePods = nil
}

// recordUnattributedReadyPodsEvent emits a Warning/UnattributedReadyPods K8s event for va.
// Deduplication: at most one event per VA per cycle; vaEventTracker records which VAs have
// already received an event this cycle so repeated calls are no-ops for those VAs.
func (c *ReplicaMetricsCollector) recordUnattributedReadyPodsEvent(
	va *llmdvariant.Variant,
	readyCount int32,
	vaEventTracker map[string]bool,
) {
	if c.recorder == nil {
		return
	}
	key := utils.GetNamespacedKey(va.Namespace, va.Name)
	if vaEventTracker != nil {
		if _, ok := vaEventTracker[key]; ok { // one event per VA per cycle
			return
		}
	}
	c.recorder.Event(llmdvariant.EventTarget(va), corev1.EventTypeWarning, constants.K8SEventUnattributedReadyPods,
		fmt.Sprintf("%s has %d ready pod(s) but none attributed; "+
			"verify the pods' ownerReferences reach the scale target %q drives",
			va.Name, readyCount, va.Name))
	if vaEventTracker != nil {
		vaEventTracker[key] = true
	}
}

func (c *ReplicaMetricsCollector) recordMetricsUnavailableEvent(
	variants map[string]*llmdvariant.Variant,
	vaEventTracker map[string]bool,
	reason string,
) {
	if c.recorder == nil {
		return
	}

	for _, va := range variants {
		key := utils.GetNamespacedKey(va.Namespace, va.Name)
		if vaEventTracker != nil {
			if _, ok := vaEventTracker[key]; ok { // ensures only one event is recorded per VA
				continue
			}
		}
		c.recorder.Event(llmdvariant.EventTarget(va), corev1.EventTypeWarning, constants.K8SEventMetricsUnavailable, reason)
		if vaEventTracker != nil {
			vaEventTracker[key] = true
		}
	}
}

// CollectReplicaMetrics collects per-replica metrics for all replicas of a model and records
// K8S events on failures. This wrapper ensures MetricsUnavailable events are emitted when
// metrics collection fails or returns no data, using edge-triggered emission (only on
// transitions from available → unavailable) to avoid flooding the event stream.
//
// The collected metrics serve the saturation and throughput analyzers:
//   - Saturation metrics: KV cache usage, queue length, token capacity, prefix cache hit rate
//   - Per-request timings: average ITL, average service time
//   - Throughput analyzer: generation token rate, instantaneous KV usage, request rate
//
// Parameters:
//   - ctx: Context for the operation
//   - modelID: The model identifier to collect metrics for
//   - namespace: The namespace where the model is deployed
//   - scaleTargets: Map of Deployment/LWS namespace/name to Deployment/LWS
//   - variants: Map of Variant namespace/name to Variant object
//
// Returns:
//   - []domain.ReplicaMetrics: Per-pod metrics for saturation and queueing model analysis
//   - error: Any error that occurred during collection
func (c *ReplicaMetricsCollector) CollectReplicaMetrics(
	ctx context.Context,
	modelID string,
	namespace string,
	scaleTargets map[string]scaletarget.ScaleTargetAccessor,
	variants map[string]*llmdvariant.Variant,
	vaEventTracker map[string]bool,
) ([]domain.ReplicaMetrics, error) {
	replicaMetrics, err := c.collectReplicaMetrics(ctx, modelID, namespace, scaleTargets)
	if err == nil {
		// The slo analyzer's v2 models keep the rows its queries filled;
		// everything below, and every analyzer, reads them as a collection
		// without it would have built them.
		replicaMetrics = c.splitPredictionRows(namespace, modelID, replicaMetrics)
	}

	// Determine if metrics are available in this cycle
	metricsAvailable := err == nil && len(replicaMetrics) > 0

	// Check previous state and emit events only on available → unavailable transitions
	c.mu.Lock()
	defer c.mu.Unlock()

	for key, va := range variants {
		previouslyAvailable, seen := c.metricsAvailableState[key]

		// Edge-triggered: only emit event on available → unavailable transition
		// Don't emit on first observation (we don't know previous state - VA may have started at zero)
		shouldEmitEvent := seen && previouslyAvailable && !metricsAvailable

		if shouldEmitEvent {
			if err != nil {
				c.recordMetricsUnavailableEvent(map[string]*llmdvariant.Variant{key: va}, vaEventTracker, "Failed to collect metrics for model")
			} else if len(replicaMetrics) == 0 {
				c.recordMetricsUnavailableEvent(map[string]*llmdvariant.Variant{key: va}, vaEventTracker, "No saturation metrics available for model")
			}
		}

		// Update state for next cycle
		c.metricsAvailableState[key] = metricsAvailable
	}

	// Warn when a VA has Ready pods but none are attributed to it this cycle.
	// Only runs when the model produced at least one attributed replica — model-wide
	// emptiness is the availability path above; the scrape-lag gate keeps quiet there.
	if err == nil && len(replicaMetrics) > 0 {
		attributed := make(map[string]int, len(variants))
		for i := range replicaMetrics {
			attributed[replicaMetrics[i].VariantName]++
		}

		// A row that resolved to a variant this model does not own. The engine
		// never looks it up, so it is already ignored rather than mis-charged --
		// but ignored silently, and this is the one place that can see it, since
		// only here are "the variants of this model" and "what each row resolved
		// to" both in hand.
		//
		// An FMA launcher rebound to another model lands here: same pod, same
		// port, pairing now naming the new model's requester, while samples from
		// before the rebind are still inside the query window.
		owned := make(map[string]struct{}, len(variants))
		for _, va := range variants {
			owned[va.Name] = struct{}{}
		}
		foreign := make(map[string]int)
		for i := range replicaMetrics {
			name := replicaMetrics[i].VariantName
			if name == "" {
				continue
			}
			if _, ours := owned[name]; !ours {
				foreign[name]++
			}
		}
		for name, n := range foreign {
			metrics.IncPodMappingMiss(namespace, constants.PodMappingMissOtherModelVariant)
			ctrl.LoggerFrom(ctx).Info(
				"rows resolved to a variant this model does not own; ignoring them",
				"namespace", namespace, "model", modelID, "variant", name, "rows", n,
				"note", "expected briefly after an FMA launcher is rebound to another model; sustained means a pairing points at a variant of a model the pod does not serve")
		}

		for _, va := range variants {
			if attributed[va.Name] > 0 {
				continue
			}
			stKey := utils.GetNamespacedKey(va.Namespace, va.GetScaleTargetName())
			st, ok := scaleTargets[stKey]
			if !ok || st == nil {
				continue
			}
			if ready := st.GetStatusReadyReplicas(); ready > 0 {
				ctrl.LoggerFrom(ctx).V(logging.DEBUG).Info("VA has ready pods but none attributed",
					"va", va.Name, "namespace", va.Namespace, "readyReplicas", ready)
				c.recordUnattributedReadyPodsEvent(va, ready, vaEventTracker)
			}
		}
	}

	if err != nil {
		return nil, err
	}
	return replicaMetrics, nil
}

// collectReplicaMetrics is the internal implementation that collects per-replica metrics.
func (c *ReplicaMetricsCollector) collectReplicaMetrics(
	ctx context.Context,
	modelID string,
	namespace string,
	scaleTargets map[string]scaletarget.ScaleTargetAccessor,
) ([]domain.ReplicaMetrics, error) {
	logger := ctrl.LoggerFrom(ctx)

	results, engines, err := c.queryReplicaSeries(ctx, modelID, namespace, scaleTargets)
	if err != nil {
		return nil, err
	}
	podData, err := c.extractPodMetrics(ctx, modelID, namespace, engines, results)
	if err != nil {
		return nil, err
	}

	// Track metrics freshness status per pod
	vaMetricsFreshnessStatus := make(map[string]map[string]int)

	// Build replica metrics from pod data
	replicaMetrics := make([]domain.ReplicaMetrics, 0, len(podData))
	places := make(map[string]lwsPlace, len(podData))
	collectedAt := c.now()

	// Pods attributed through the FMA pairing rather than their own owner chain,
	// summarised once after the loop.
	pairedAttributions := 0
	pairedExample := ""
	for instanceKey, data := range podData {
		metric, pairedAs, place, ok := c.attributeInstance(ctx, modelID, namespace, instanceKey, data, collectedAt, scaleTargets, vaMetricsFreshnessStatus)
		if pairedAs != "" {
			pairedAttributions++
			if pairedExample == "" {
				pairedExample = pairedAs
			}
		}
		if !ok {
			continue
		}
		replicaMetrics = append(replicaMetrics, metric)
		places[metric.PodName] = place
	}

	// One line per cycle when the FMA pairing hop carried anything, because the
	// alternative is that a working hop and a broken one are both silent. An
	// operator who has just applied the launcher PodMonitor needs to see this
	// appear; one who is debugging a flat variant needs to see that it does not.
	if pairedAttributions > 0 {
		logger.Info("Attributed FMA launcher pods through their dual-pods pairing",
			"count", pairedAttributions,
			"example", pairedExample,
			"model", modelID,
			"namespace", namespace)
	}

	for vaName, statuses := range vaMetricsFreshnessStatus {
		for status, count := range statuses {
			metrics.SetMetricsFreshnessStatus(vaName, status, count)
		}
	}

	// Merge each pod's engine instances into one replica. Everything above works
	// per instance because that is how the engine is scraped ("pod:port", one
	// series per DP rank); everything below the collector counts in scale-target
	// replicas. See collapseToPods.
	instanceCount := len(replicaMetrics)
	replicaMetrics = collapseToPods(replicaMetrics)
	// Then each LWS group's Pods into one replica, where its workers run
	// engines of their own. See collapseToGroups.
	placed := make([]placedRow, len(replicaMetrics))
	for i, m := range replicaMetrics {
		placed[i] = placedRow{row: m, place: places[m.PodName]}
	}
	c.warnLWSRanks(ctx, namespace, placed)
	replicaMetrics = collapseToGroups(placed, func(pod string) bool {
		return c.lwsGroupImpaired(ctx, namespace, pod)
	})

	// Only set this after all pods have been processed, making sure not to include pods without metrics (which attributeInstance skips).
	// This ensures that the discovered pod count reflects only those pods that produced replica metrics.
	metrics.SetMetricsPodsDiscovered(namespace, len(replicaMetrics))
	logger.V(logging.DEBUG).Info("Collected replica metrics",
		"modelID", modelID,
		"namespace", namespace,
		"replicaCount", len(replicaMetrics),
		"engineInstances", instanceCount)

	return replicaMetrics, nil
}
