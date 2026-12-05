package saturation

import (
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The shared knee's pod
// resources (docs/proposals/shared-knee.md, step 6 and the resources the
// proposal's review added): each engine pod's and each request-path pod's
// CPU and memory against its limits (domain.ContainerResource), read as
// whatif.ResourceModel rows: the use now, the full capacity (the limit), the
// onset (CPU: where the throttled share starts rising with the use,
// whatif.OnsetOf; memory: the limit less whatif.MemoryCliffMargin, a hard
// cap), the utilization and the headroom to the onset. The use is fitted
// against the request rate a pod carries (whatif.FitUse), so the planner
// projects every row at any replica count, and the onset is converted to a
// request rate: the row's knee.
//
// The rows are always read, in the controller as in the planner: the
// analyzer keeps a window of each row's readings (resourceWindow) and names
// on each replica the resource whose firm knee (measured, stated or
// derived; an onset never reached is a lower bound and never counts,
// whatif.KneeOfResources) is under its saturated completion rate
// (ReplicaCapacity.BoundBy, the bound_by label of
// llmsm_service_rate_per_replica). Reporting changes no count. A
// request-path pod's knee is the rate its component carries over all its
// pods, split evenly over the model's replicas of the variant. Every row is
// "not seen" where the series are absent; nothing is a default.
//
// The rate is capped at that knee only where the resource's own switch is
// on (capAtResourceKnee):
//
//   - SwitchCapAtMemory: memory, an engine pod's or a request-path pod's,
//     against its limit. The limit is stated and exact, and past it the pod
//     is killed: on from the constructor and in the planner.
//   - SwitchCapAtCPU: CPU against its limit, from the onset of throttling.
//     Reported only in the controller until a fleet measures an onset: off
//     from the constructor, on in the planner.
//   - SwitchCapAtKVTransfer: the KV transfer row (SwitchPlannerKVTransfer
//     reads it). Off from the constructor until its lab run passes, on in
//     the planner.
//
// The router's flow-control row never caps (resourceModelOf).
const (
	SwitchCapAtMemory     = "cap-at-memory"
	SwitchCapAtCPU        = "cap-at-cpu"
	SwitchCapAtKVTransfer = "cap-at-kv-transfer"
)

// ResourceWindow is how long a resource row's readings are kept, and
// ResourceWindowMax the most readings kept per row: three hours, at most
// 720 readings (one a 15 s cycle). Stated, not measured.
const (
	ResourceWindow    = 3 * time.Hour
	ResourceWindowMax = 720
)

// The resources a pod row reads, as resourceWindow keys them.
const (
	resourceCPU         = "cpu"
	resourceMemory      = "memory"
	resourceFlowControl = "flow control"
)

// resourceReading is one cycle's reading of one row: the use and the rate a
// pod carried (whatif.UsePoint), and when.
type resourceReading struct {
	at    time.Time
	point whatif.UsePoint
}

// resourceWindow is one row's readings and what was last stated of its
// capacity.
type resourceWindow struct {
	readings []resourceReading
	// limit is the last limit read, limitKnown whether one was; pods the
	// component's pods read at the last cycle.
	limit      float64
	limitKnown bool
	pods       int
	// tier is, on an engine's memory row, what the pod read last states of
	// its KV offload tier and /dev/shm (whatif.KVTierMemory): the row's use
	// is at least the tier's bytes, and its flags the check's.
	tier whatif.KVTierMemory
}

// resourceKey is the window key of a row: an engine pod's rows by variant,
// a request-path component's by model.
func resourceKey(namespace, modelID, variant, component, resource string) string {
	return namespace + "|" + modelID + "|" + variant + "|" + component + "|" + resource
}

// ReadsContainerResources reports whether the analyzer reads the
// containers' resources: always, so the engine asks the collector for them
// every cycle.
func (a *SaturationAnalyzer) ReadsContainerResources() bool { return true }

// noteResources files this cycle's container readings into their rows'
// windows. An engine container is filed under its
// pod's variant at the pod's request rate; a request-path container under
// the model, at the model's arrival rate over the component's pods that
// read any CPU (an active-passive standby carries no load, and is left out
// of the split). An engine pod that states a KV offload tier
// (domain.ReplicaMetrics.KVTierBytes) files its tier and /dev/shm on its
// memory row (whatif.KVTierMemory), and files a memory reading with no use
// where no working set was read, so the row is at least the tier's stated
// bytes; a variant with no engine container read at all gets the row from
// its pods' tiers alone, its limit not seen.
func (a *SaturationAnalyzer) noteResources(input domain.AnalyzerInput, now time.Time) {
	if len(input.ContainerResources) == 0 && len(input.FlowControlPools) == 0 &&
		!slices.ContainsFunc(input.ReplicaMetrics, func(rm domain.ReplicaMetrics) bool { return rm.KVTierBytes > 0 }) {
		return
	}
	byPod := make(map[string]domain.ReplicaMetrics, len(input.ReplicaMetrics))
	for _, rm := range input.ReplicaMetrics {
		byPod[rm.PodName] = rm
	}
	active := map[string]int{}
	for _, cr := range input.ContainerResources {
		if cr.Component != domain.ComponentEngine && cr.CPUCoresKnown && cr.CPUCores > 0 {
			active[cr.Component]++
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.resourceWindows == nil {
		a.resourceWindows = map[string]*resourceWindow{}
	}
	note := func(key string, p whatif.UsePoint, limit float64, limitKnown bool, pods int) {
		w := a.resourceWindows[key]
		if w == nil {
			w = &resourceWindow{}
			a.resourceWindows[key] = w
		}
		w.readings = append(w.readings, resourceReading{at: now, point: p})
		cut := 0
		for cut < len(w.readings) && (now.Sub(w.readings[cut].at) > ResourceWindow || len(w.readings)-cut > ResourceWindowMax) {
			cut++
		}
		w.readings = w.readings[cut:]
		w.limit, w.limitKnown, w.pods = limit, limitKnown, pods
	}
	// noteTier files an engine memory reading with no working set read, a
	// pod that states a KV tier: no use (the row's use is the tier's bytes
	// at least, whatif.ResourceModel.UseFloor), and a limit that replaces
	// the window's only where one was read, so a pod with no container
	// series never unsets another's limit.
	noteTier := func(key string, rate float64, tier whatif.KVTierMemory, limit float64, limitKnown bool) {
		w := a.resourceWindows[key]
		if w != nil && !limitKnown {
			limit, limitKnown = w.limit, w.limitKnown
		}
		note(key, whatif.UsePoint{Use: math.NaN(), Rate: rate, Cost: math.NaN()}, limit, limitKnown, 1)
		a.resourceWindows[key].tier = tier
	}
	engineVariants := map[string]bool{}
	// The router's flow-control pools: the highest effective saturation
	// over the model's pools, a request-path row of the EPP. The gate stops
	// dispatching at 1, its stated full; the row is reported, and sets no
	// knee (resourceModelOf).
	sat, satKnown := 0.0, false
	for _, p := range input.FlowControlPools {
		if p.EffectiveSaturationKnown && p.EffectiveSaturation >= 0 {
			sat, satKnown = max(sat, p.EffectiveSaturation), true
		}
	}
	if satKnown && input.ArrivalRate > 0 {
		pods := max(active[domain.ComponentEPP], 1)
		note(resourceKey(input.Namespace, input.ModelID, "", domain.ComponentEPP, resourceFlowControl),
			whatif.UsePoint{Use: sat, Rate: input.ArrivalRate / float64(pods), Cost: math.NaN()}, 1, true, pods)
	}
	for _, cr := range input.ContainerResources {
		var variant string
		var rate float64
		pods := 1
		switch cr.Component {
		case domain.ComponentEngine:
			rm, ok := byPod[cr.Pod]
			if !ok || !rm.RequestRateKnown || rm.FromWarmPool {
				continue
			}
			variant, rate = rm.VariantName, rm.RequestRate
		default:
			pods = active[cr.Component]
			if pods == 0 || !(input.ArrivalRate > 0) {
				continue
			}
			rate = input.ArrivalRate / float64(pods)
		}
		if cr.CPUCoresKnown {
			cost := math.NaN()
			if cr.ThrottledKnown {
				cost = cr.ThrottledShare
			}
			note(resourceKey(input.Namespace, input.ModelID, variant, cr.Component, resourceCPU),
				whatif.UsePoint{Use: cr.CPUCores, Rate: rate, Cost: cost}, cr.CPULimit, cr.CPULimitKnown, pods)
		}
		var tier whatif.KVTierMemory
		if cr.Component == domain.ComponentEngine {
			tier = whatif.KVTierMemoryOf(byPod[cr.Pod])
			engineVariants[variant] = true
		}
		key := resourceKey(input.Namespace, input.ModelID, variant, cr.Component, resourceMemory)
		switch {
		case cr.MemoryKnown:
			note(key, whatif.UsePoint{Use: cr.MemoryBytes, Rate: rate, Cost: math.NaN()}, cr.MemoryLimit, cr.MemoryLimitKnown, pods)
			a.resourceWindows[key].tier = tier
		case tier.TierBytes > 0:
			noteTier(key, rate, tier, cr.MemoryLimit, cr.MemoryLimitKnown)
		}
	}
	// An engine pod that states a KV tier on a variant no engine container
	// was read for: its memory row is the tier's bytes at least, its limit
	// not seen.
	for _, rm := range input.ReplicaMetrics {
		if engineVariants[rm.VariantName] || !rm.RequestRateKnown || rm.FromWarmPool {
			continue
		}
		if tier := whatif.KVTierMemoryOf(rm); tier.TierBytes > 0 {
			noteTier(resourceKey(input.Namespace, input.ModelID, rm.VariantName, domain.ComponentEngine, resourceMemory),
				rm.RequestRate, tier, 0, false)
		}
	}
}

// ResourceModels is every pod-resource row of a variant, as the analyzer
// read them up to its last cycle: the variant's
// engine rows, then the model's request-path rows, sorted by component and
// resource, with the variant's KV transfer row among the engine's where
// SwitchPlannerKVTransfer read one. Nil with nothing read. The controller reads
// them at its cycle's rate, the planner at a what-if's (RowAt); both read
// the same windows.
func (a *SaturationAnalyzer) ResourceModels(namespace, modelID, variant string) []whatif.ResourceModel {
	var out []whatif.ResourceModel
	// The KV transfer's row (SwitchPlannerKVTransfer, kv_transfer.go), read
	// before the lock it takes itself. Its byte prior is not passed yet: the
	// counters' own bytes a token, or the model's formula, price it.
	if variant != "" {
		if t, ok := a.KVTransfer(namespace, modelID, variant, nil); ok {
			out = append(out, t.Model())
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	prefixEngine := namespace + "|" + modelID + "|" + variant + "|"
	prefixPath := namespace + "|" + modelID + "||"
	for key, w := range a.resourceWindows {
		var component, resource string
		switch {
		case variant != "" && len(key) > len(prefixEngine) && key[:len(prefixEngine)] == prefixEngine:
			component, resource = splitResourceKey(key[len(prefixEngine):])
		case len(key) > len(prefixPath) && key[:len(prefixPath)] == prefixPath:
			component, resource = splitResourceKey(key[len(prefixPath):])
		default:
			continue
		}
		if component == "" || len(w.readings) == 0 {
			continue
		}
		out = append(out, resourceModelOf(component, resource, w))
	}
	slices.SortFunc(out, func(x, y whatif.ResourceModel) int {
		if x.Component != y.Component {
			if x.Component == domain.ComponentEngine {
				return -1
			}
			if y.Component == domain.ComponentEngine {
				return 1
			}
			if x.Component < y.Component {
				return -1
			}
			return 1
		}
		switch {
		case x.Resource < y.Resource:
			return -1
		case x.Resource > y.Resource:
			return 1
		}
		return 0
	})
	return out
}

// splitResourceKey is the component and resource at the end of a key.
func splitResourceKey(rest string) (component, resource string) {
	for i := 0; i < len(rest); i++ {
		if rest[i] == '|' {
			return rest[:i], rest[i+1:]
		}
	}
	return "", ""
}

// resourceModelOf is a row's model from its window: the CPU's onset where
// the throttled share starts rising (a lower bound at the most use read
// where it never did), the memory's at the limit less the cliff margin; the
// full capacity the limit, not seen without one ("unbounded": a request-path
// pod with no CPU limit is bounded by its node, which the collector does
// not read); the use fitted against the rate.
func resourceModelOf(component, resource string, w *resourceWindow) whatif.ResourceModel {
	points := make([]whatif.UsePoint, len(w.readings))
	for i, r := range w.readings {
		points[i] = r.point
	}
	last := w.readings[len(w.readings)-1].point
	m := whatif.ResourceModel{Component: component, Fit: whatif.FitUse(points), Now: last.Use, NowRate: last.Rate}
	switch resource {
	case resourceCPU:
		m.Resource, m.Unit = whatif.BoundCPU, "cores"
		m.Full = whatif.NotSeen(whatif.BoundCPU)
		if w.limitKnown {
			m.Full = whatif.Limit{By: whatif.BoundCPU, Value: w.limit, Source: whatif.LimitStated}
		}
		m.Onset = whatif.OnsetOf(points).Limit(whatif.BoundCPU)
		m.Basis = fmt.Sprintf("CPU of %d readings; onset where the throttled share rises", len(points))
	case resourceMemory:
		m.Resource, m.Unit = whatif.BoundMemory, "bytes"
		m.Full = whatif.NotSeen(whatif.BoundMemory)
		if w.limitKnown {
			m.Full = whatif.Limit{By: whatif.BoundMemory, Value: w.limit, Source: whatif.LimitStated}
		}
		m.Onset = whatif.MemoryOnset(w.limit, w.limitKnown)
		m.Basis = fmt.Sprintf("working set of %d readings; onset the limit less %.0f%%", len(points), 100*whatif.MemoryCliffMargin)
		// A stated KV tier: the use is at least its bytes, and the row
		// carries the tier's check against the limit and /dev/shm. The
		// knee is the fit's and does not move.
		if w.tier.TierBytes > 0 {
			m.UseFloor, m.Flags = w.tier.TierBytes, w.tier.Flags(w.limit, w.limitKnown)
			m.Basis += "; " + w.tier.Basis()
		}
	}
	if resource == resourceFlowControl {
		// The router's own gate: full at 1, stated. Its onset is the
		// existing flow-control onset the TTFT pricing reads (the router-held
		// queue caps the fleet rate there, docs/proposals/shared-knee.md,
		// "Which resource a saturation event names"), so the row is reported
		// and hands the shared minimum no knee.
		m.Resource, m.Unit = whatif.BoundFlowControl, "saturation"
		m.Full = whatif.Limit{By: whatif.BoundFlowControl, Value: 1, Source: whatif.LimitStated}
		m.Onset = whatif.NotSeen(whatif.BoundFlowControl)
		m.Basis = fmt.Sprintf("the router's flow-control pool saturation, %d readings; its onset is the flow-control onset the TTFT prices", len(points))
	}
	if component != domain.ComponentEngine {
		m.Basis += fmt.Sprintf("; load split over %d pods", w.pods)
		m.Pods = w.pods
	}
	return m
}

// capAtResourceKnee caps a replica's saturated completion rate at its
// variant's shared resource knee where that is lower and the resource's
// cap switch is on (SwitchCapAtMemory, SwitchCapAtCPU,
// SwitchCapAtKVTransfer): whatif.FleetKneeOf over the variant's rows at the
// fleet's rate now, over its serving replicas, a replica's share. Only a
// measured, stated or derived knee counts (an onset never reached never
// does). Whatever the switches, the resource whose knee is under the rate is
// named on the row (BoundBy) and in one log line with every row; the rate
// moves only where its cap is on. A warm-pool bridge and a replica with no
// rate are left as they are.
func (c *cycle) capAtResourceKnee(rc *capacity.ReplicaCapacity) {
	if rc.FromWarmPool || !(rc.SaturatedThroughput > 0) || math.IsInf(rc.SaturatedThroughput, 0) {
		return
	}
	models := c.a.ResourceModels(c.input.Namespace, c.input.ModelID, rc.VariantName)
	if len(models) == 0 {
		return
	}
	replicas, fleetRate := 0, 0.0
	for _, rm := range c.input.ReplicaMetrics {
		if rm.VariantName == rc.VariantName && !rm.FromWarmPool {
			replicas++
			if rm.RequestRateKnown && rm.RequestRate > 0 {
				fleetRate += rm.RequestRate
			}
		}
	}
	if replicas == 0 {
		return
	}
	rows := whatif.RowsAt(models, fleetRate, replicas)
	k := whatif.FleetKneeOf(models, rows, replicas)
	if !k.OK {
		return
	}
	per := k.Value / float64(replicas)
	if !(per < rc.SaturatedThroughput) {
		return
	}
	// Named whatever the switches; capped only at the lowest knee whose
	// resource's cap is on.
	rc.BoundBy = string(k.By)
	capped := make([]whatif.ResourceRow, len(rows))
	for i, r := range rows {
		capped[i] = r
		if !c.a.capsAt(r.Resource) {
			capped[i].Knee = whatif.NotSeen(r.Resource)
		}
	}
	before := rc.SaturatedThroughput
	if ck := whatif.FleetKneeOf(models, capped, replicas); ck.OK && ck.Value/float64(replicas) < before {
		rc.RateBeforeBound, rc.SaturatedThroughput, rc.BoundBy = before, ck.Value/float64(replicas), string(ck.By)
	}
	kv := []any{"model", c.input.ModelID, "namespace", c.input.Namespace, "variant", rc.VariantName,
		"pod", rc.PodName, "boundBy", rc.BoundBy, "rate", rc.SaturatedThroughput, "rateBefore", before,
		"knee", per, "capped", rc.RateBeforeBound > 0, "replicas", replicas}
	for _, r := range rows {
		kv = append(kv, r.Component+"/"+string(r.Resource), fmt.Sprintf("use %.4g onset %.4g (%s) full %.4g knee %.4g (%s)",
			r.Use, r.Onset.Value, r.Onset.Source, r.Full.Value, r.Knee.Value, r.Knee.Source))
	}
	c.logger.Info("resource-knee", kv...)
}

// capsAt reports whether a resource's knee caps a replica's rate
// (SwitchCapAtMemory, SwitchCapAtCPU, SwitchCapAtKVTransfer); the
// flow-control row and any other never does.
func (a *SaturationAnalyzer) capsAt(by whatif.Bound) bool {
	switch by {
	case whatif.BoundMemory:
		return a.capAtMemory
	case whatif.BoundCPU:
		return a.capAtCPU
	case whatif.BoundKVTransfer:
		return a.capAtKVTransfer
	}
	return false
}

// variantBoundBy is the resource that capped a variant's published rate,
// the lower-median replica's as variantServiceRate names its source, ""
// where no replica was capped or the variant has no rate.
func variantBoundBy(variant string, rate float64, caps []capacity.ReplicaCapacity) string {
	type reading struct {
		rate    float64
		boundBy string
	}
	var readings []reading
	for _, rc := range caps {
		if rc.VariantName != variant || rc.FromWarmPool || !(rc.SaturatedThroughput > 0) || math.IsInf(rc.SaturatedThroughput, 1) {
			continue
		}
		readings = append(readings, reading{rc.SaturatedThroughput, rc.BoundBy})
	}
	if len(readings) == 0 || !(rate > 0) {
		return ""
	}
	slices.SortFunc(readings, func(x, y reading) int {
		switch {
		case x.rate < y.rate:
			return -1
		case x.rate > y.rate:
			return 1
		case x.boundBy < y.boundBy:
			return -1
		case x.boundBy > y.boundBy:
			return 1
		}
		return 0
	})
	return readings[(len(readings)-1)/2].boundBy
}
