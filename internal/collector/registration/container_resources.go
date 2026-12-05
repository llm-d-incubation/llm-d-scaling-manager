package registration

import (
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
)

// The CPU and memory of every container in a namespace against its limits,
// for the shared knee's per-resource rows (docs/proposals/shared-knee.md,
// "Data and metrics"; domain.ContainerResource). cAdvisor's series
// (container_cpu_usage_seconds_total, container_cpu_cfs_*,
// container_memory_working_set_bytes, container_memory_rss) and
// kube-state-metrics' limits, joined by namespace, pod and container. Used
// when present, never required: an install without cAdvisor or
// kube-state-metrics returns no series, and every row reads "not seen".
// Issued only while a learner recording is on or the saturation analyzer's
// resource rows read them, every cycle (collector CollectContainerResources).
const (
	QueryContainerCPUCores       = "container_cpu_cores"
	QueryContainerCPULimit       = "container_cpu_limit"
	QueryContainerThrottledShare = "container_cpu_throttled_share"
	QueryContainerMemoryBytes    = "container_memory_working_set"
	QueryContainerMemoryRSS      = "container_memory_rss"
	QueryContainerMemoryLimit    = "container_memory_limit"

	// ContainerResourceWindow is the rate window of the CPU queries.
	ContainerResourceWindow = "1m"
)

// The container filter of cAdvisor's series: a real container, not the
// pod's pause container or the pod-level cgroup.
const cadvisorContainer = `namespace="{{.namespace}}",container!="",container!="POD"`

var containerResourceQueries = []struct{ name, template, description string }{
	{QueryContainerCPUCores,
		`sum by (pod, container) (rate(container_cpu_usage_seconds_total{` + cadvisorContainer + `}[` + ContainerResourceWindow + `]))`,
		"CPU cores each container used (cAdvisor, rate over 1m)"},
	{QueryContainerCPULimit,
		`sum by (pod, container) (kube_pod_container_resource_limits{namespace="{{.namespace}}",resource="cpu"})`,
		"CPU limit of each container in cores (kube-state-metrics); absent for a container with none"},
	{QueryContainerThrottledShare,
		`sum by (pod, container) (rate(container_cpu_cfs_throttled_periods_total{` + cadvisorContainer + `}[` + ContainerResourceWindow + `]))` +
			` / sum by (pod, container) (rate(container_cpu_cfs_periods_total{` + cadvisorContainer + `}[` + ContainerResourceWindow + `]))`,
		"Share of each container's CFS periods throttled (cAdvisor, over 1m)"},
	{QueryContainerMemoryBytes,
		`max by (pod, container) (container_memory_working_set_bytes{` + cadvisorContainer + `})`,
		"Working-set memory of each container in bytes (cAdvisor)"},
	{QueryContainerMemoryRSS,
		`max by (pod, container) (container_memory_rss{` + cadvisorContainer + `})`,
		"Anonymous (RSS) memory of each container in bytes (cAdvisor)"},
	{QueryContainerMemoryLimit,
		`sum by (pod, container) (kube_pod_container_resource_limits{namespace="{{.namespace}}",resource="memory"})`,
		"Memory limit of each container in bytes (kube-state-metrics); absent for a container with none"},
}

// ContainerResourceQueries is the queries above, in the order
// CollectContainerResources reads them.
func ContainerResourceQueries() []string {
	out := make([]string, 0, len(containerResourceQueries))
	for _, q := range containerResourceQueries {
		out = append(out, q.name)
	}
	return out
}

// RegisterContainerResourceQueries registers the queries above.
func RegisterContainerResourceQueries(sourceRegistry *source.SourceRegistry) {
	metricsSource := sourceRegistry.Get("prometheus")
	if metricsSource == nil {
		ctrl.Log.V(logging.DEBUG).Info("Prometheus source not registered, skipping container resource query registration")
		return
	}
	registry := metricsSource.QueryList()
	for _, q := range containerResourceQueries {
		registry.MustRegister(source.QueryTemplate{
			Name:        q.name,
			Type:        source.QueryTypePromQL,
			Template:    q.template,
			Params:      []string{source.ParamNamespace},
			Description: q.description,
		})
	}
}
