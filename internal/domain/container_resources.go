package domain

import "strings"

// ContainerResource is one container's CPU and memory against its limits,
// as cAdvisor and kube-state-metrics publish them, for the shared knee's
// per-resource rows (docs/proposals/shared-knee.md, "Data and metrics":
// host memory and the pod's limit, CPU limit and throttling). One per
// (pod, container) in the model's namespace: the engine containers and the
// request-path pods beside them (the EPP, the gateway, the coordinator, a
// tokenizer or routing sidecar). Each Known bit says the series was read
// finite; a series absent from the install reads unknown, never zero.
type ContainerResource struct {
	// Pod and Container name the container; Component is what it serves on
	// the request path (ContainerComponent), "" for one the rows do not read.
	Pod       string `learnrec:"omitzero"`
	Container string `learnrec:"omitzero"`
	Component string `learnrec:"omitzero"`

	// CPUCores is the CPU the container used, in cores (a rate of
	// container_cpu_usage_seconds_total), and CPULimit its limit in cores
	// (kube_pod_container_resource_limits{resource="cpu"}): a container
	// with no limit reads CPULimitKnown false. ThrottledShare is the share
	// of its CFS periods throttled.
	CPUCores       float64 `learnrec:"omitzero"`
	CPUCoresKnown  bool    `learnrec:"omitzero"`
	CPULimit       float64 `learnrec:"omitzero"`
	CPULimitKnown  bool    `learnrec:"omitzero"`
	ThrottledShare float64 `learnrec:"omitzero"`
	ThrottledKnown bool    `learnrec:"omitzero"`
	// MemoryBytes is the working set (container_memory_working_set_bytes,
	// what the OOM killer counts, shared memory such as a CPU KV tier
	// included), MemoryRSSBytes the anonymous part, and MemoryLimit the
	// limit (kube_pod_container_resource_limits{resource="memory"}).
	MemoryBytes      float64 `learnrec:"omitzero"`
	MemoryKnown      bool    `learnrec:"omitzero"`
	MemoryRSSBytes   float64 `learnrec:"omitzero"`
	MemoryRSSKnown   bool    `learnrec:"omitzero"`
	MemoryLimit      float64 `learnrec:"omitzero"`
	MemoryLimitKnown bool    `learnrec:"omitzero"`
}

// The components a resource row belongs to (ContainerComponent): the
// engine and the pods on the request path. The keys the shared knee's
// resource rows and the TTFT breakdown share, so a step's latency and its
// resource's headroom join on one key.
const (
	ComponentEngine       = "engine"
	ComponentEPP          = "epp"
	ComponentGateway      = "gateway"
	ComponentCoordinator  = "coordinator"
	ComponentTokenizer    = "tokenizer"
	ComponentRoutingProxy = "routing-proxy"
)

// ContainerComponent is the component a container serves, from its name
// and whether its pod is one of the model's engine pods: a tokenizer, a
// routing sidecar, the coordinator, the EPP and the gateway (an Envoy
// proxy) by name; on an engine pod, its engine container (vllm, sglang,
// main, engine); "" for any other container (an exporter, a cache
// sidecar), which no row reads.
func ContainerComponent(container string, enginePod bool) string {
	c := strings.ToLower(container)
	switch {
	case strings.Contains(c, "tokenizer"):
		return ComponentTokenizer
	case strings.Contains(c, "routing"):
		return ComponentRoutingProxy
	case strings.Contains(c, "coordinator"):
		return ComponentCoordinator
	case c == "epp" || strings.HasPrefix(c, "epp-") || strings.HasSuffix(c, "-epp") || strings.Contains(c, "inference-scheduler"):
		return ComponentEPP
	case strings.Contains(c, "envoy") || strings.Contains(c, "gateway"):
		return ComponentGateway
	case enginePod && (strings.Contains(c, "vllm") || strings.Contains(c, "sglang") || c == "main" || strings.Contains(c, "engine")):
		return ComponentEngine
	}
	return ""
}
