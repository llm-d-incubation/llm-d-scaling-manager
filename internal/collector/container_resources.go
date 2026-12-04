package collector

import (
	"context"
	"sort"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
)

// CollectContainerResources collects the CPU and memory of every container
// in namespace against its limits (registration/container_resources.go),
// each read as the component it serves (domain.ContainerComponent, with
// enginePods the model's engine pods). It issues nothing and returns nil
// unless want is set: the caller sets it while a learner recording is on or
// the saturation analyzer reads them (always: its resource rows), so a controller that
// reads none pays nothing. A container whose component is "" is dropped.
// Absent series and failed queries read as unknown, never zero; nil where
// nothing was read. Sorted by pod, then container.
func (c *ReplicaMetricsCollector) CollectContainerResources(ctx context.Context, modelID, namespace string,
	enginePods map[string]bool, want bool) []domain.ContainerResource {
	if !want {
		return nil
	}
	logger := ctrl.LoggerFrom(ctx)
	queries := registration.ContainerResourceQueries()
	recording := func(string) string { return constants.QueryTypeLearnerRecording }
	results, issued, err := c.refreshSharedIssued(ctx, queries, map[string]string{source.ParamNamespace: namespace})
	if err != nil {
		reason := countRefreshFailure(issued, err, recording)
		logger.V(logging.DEBUG).Info("Container resource series unavailable",
			"modelID", modelID, "namespace", namespace, "reason", reason, "error", err)
		return nil
	}
	countFailedIssued(issued, results, recording)

	type key struct{ pod, container string }
	rows := map[key]*domain.ContainerResource{}
	row := func(v source.MetricValue) *domain.ContainerResource {
		k := key{v.Labels["pod"], v.Labels["container"]}
		if k.pod == "" || k.container == "" {
			return nil
		}
		comp := domain.ContainerComponent(k.container, enginePods[k.pod])
		if comp == "" {
			return nil
		}
		r := rows[k]
		if r == nil {
			r = &domain.ContainerResource{Pod: k.pod, Container: k.container, Component: comp}
			rows[k] = r
		}
		return r
	}
	read := func(query string, set func(r *domain.ContainerResource, v float64)) {
		for _, v := range finiteValues(results[query]) {
			if v.Value < 0 {
				continue
			}
			if r := row(v); r != nil {
				set(r, v.Value)
			}
		}
	}
	read(registration.QueryContainerCPUCores, func(r *domain.ContainerResource, v float64) { r.CPUCores, r.CPUCoresKnown = v, true })
	read(registration.QueryContainerCPULimit, func(r *domain.ContainerResource, v float64) {
		if v > 0 {
			r.CPULimit, r.CPULimitKnown = v, true
		}
	})
	read(registration.QueryContainerThrottledShare, func(r *domain.ContainerResource, v float64) {
		r.ThrottledShare, r.ThrottledKnown = min(v, 1), true
	})
	read(registration.QueryContainerMemoryBytes, func(r *domain.ContainerResource, v float64) { r.MemoryBytes, r.MemoryKnown = v, true })
	read(registration.QueryContainerMemoryRSS, func(r *domain.ContainerResource, v float64) { r.MemoryRSSBytes, r.MemoryRSSKnown = v, true })
	read(registration.QueryContainerMemoryLimit, func(r *domain.ContainerResource, v float64) {
		if v > 0 {
			r.MemoryLimit, r.MemoryLimitKnown = v, true
		}
	})
	if len(rows) == 0 {
		return nil
	}
	out := make([]domain.ContainerResource, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pod != out[j].Pod {
			return out[i].Pod < out[j].Pod
		}
		return out[i].Container < out[j].Container
	})
	return out
}
