package whatifsource

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/common/model"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// The engine configuration a capture reads from the cluster's own metrics
// (Options.RecordEngineDetail, learnreplay.CaptureEngineConfig). A
// kubeconfig sees only today's workloads and kube-state-metrics exports no
// container arguments, so a past window's launch flags are read where a
// metric states them: the scaling manager's llmsm_engine_config, which a
// controller publishes from the flags it parsed, and vLLM's
// vllm:cache_config_info, which every vLLM Pod publishes. Neither is
// required; a window without them records no entry.

// engineConfigQuery is the controller's engine configuration series of a
// namespace: the variant's namespace is the series' own namespace label, kept
// as namespace where Prometheus honors it and as exported_namespace where the
// scrape writes the controller's own (engineConfigNamespace).
func engineConfigQuery(namespace string) string {
	ns := source.EscapePromQLValue(namespace)
	return fmt.Sprintf(`%[1]s{namespace="%[2]s"} or %[1]s{exported_namespace="%[2]s"}`, constants.LLMSMEngineConfig, ns)
}

// cacheConfigQuery is the namespace's vLLM cache configuration series.
func cacheConfigQuery(namespace string) string {
	return fmt.Sprintf(`%s{namespace="%s"}`, constants.VLLMCacheConfigInfo, source.EscapePromQLValue(namespace))
}

// engineConfigNamespace is the variant namespace a controller series names:
// exported_namespace where the scrape renamed the series' own, namespace
// otherwise.
func engineConfigNamespace(m model.Metric) string {
	if ns := string(m["exported_namespace"]); ns != "" {
		return ns
	}
	return string(m["namespace"])
}

// scrapeLabels are the labels a scrape, or the series' place in the fleet,
// adds: dropped from a configuration's labels, so two Pods or two scrapes of
// one configuration state one entry.
var scrapeLabels = map[string]bool{
	model.MetricNameLabel: true, "namespace": true, "exported_namespace": true, "pod": true, "pod_name": true,
	"instance": true, "job": true, "container": true, "endpoint": true, "service": true, "node": true,
	"uid": true, "prometheus": true, "prometheus_replica": true,
	constants.LabelModelName: true, constants.LabelVariantName: true, constants.LabelControllerInstance: true,
}

// cacheEngineLabel is vllm:cache_config_info's engine label: the engine
// index of a data-parallel rank, a place in the fleet like the Pod. On
// llmsm_engine_config the same name is a setting (vllm or sglang,
// constants.EngineConfigFlagLabels), and is kept.
const cacheEngineLabel = "engine"

// configLabels is m's labels less scrapeLabels, and less the cache series'
// engine index for src EngineConfigFromCache.
func configLabels(m model.Metric, src string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		if scrapeLabels[string(k)] || (src == learnreplay.EngineConfigFromCache && string(k) == cacheEngineLabel) {
			continue
		}
		out[string(k)] = string(v)
	}
	return out
}

// labelsKey is a stable key of labels.
func labelsKey(labels map[string]string) string {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(labels[k])
		b.WriteByte(0)
	}
	return b.String()
}

// engineConfigCarry is how long a configuration is carried across steps
// that do not state it: Prometheus' default lookback. A controller that
// restarts, or a scrape that fails, leaves a variant's series absent for a
// few steps; the configuration did not change, so the entry does not either.
// A longer gap ends the entry where the series was last read.
const engineConfigCarry = 5 * time.Minute

// engineConfigRuns collects the configurations a window states: one entry
// per configuration of a variant and source, for as long as it is read,
// carried across gaps of up to carry. A new entry starts only when a field
// changes, or after a longer gap.
type engineConfigRuns struct {
	carry time.Duration
	// open is, by variant, source and configuration, each entry still read
	// or within carry of its last reading; closed is every entry that
	// ended.
	open   map[string]*learnreplay.CaptureEngineConfig
	closed []learnreplay.CaptureEngineConfig
}

func newEngineConfigRuns() *engineConfigRuns {
	return &engineConfigRuns{carry: engineConfigCarry, open: map[string]*learnreplay.CaptureEngineConfig{}}
}

// engineConfigGroup is the model, variant and source a configuration is
// stated for: the configurations a change replaces one another within.
func engineConfigGroup(c learnreplay.CaptureEngineConfig) string {
	return c.ModelID + "\x00" + c.Variant + "\x00" + c.Source
}

// observe records the configurations stated at step at: seen, by run key.
// An open entry seen again is extended to at. An open entry not seen is
// carried: it ends when its last reading is more than carry before at, or
// when its variant and source state a configuration not open before (a
// field changed). A configuration seen and not open starts an entry.
func (r *engineConfigRuns) observe(at time.Time, seen map[string]learnreplay.CaptureEngineConfig) {
	changed := map[string]bool{}
	for k, c := range seen {
		if r.open[k] == nil {
			changed[engineConfigGroup(c)] = true
		}
	}
	for k, run := range r.open {
		if _, ok := seen[k]; ok {
			run.To = at
			continue
		}
		if at.Sub(run.To) > r.carry || changed[engineConfigGroup(*run)] {
			r.closed = append(r.closed, *run)
			delete(r.open, k)
		}
	}
	for k, c := range seen {
		if r.open[k] == nil {
			c.From, c.To = at, at
			r.open[k] = &c
		}
	}
}

// runs is every run, by model, variant, source and start.
func (r *engineConfigRuns) runs() []learnreplay.CaptureEngineConfig {
	out := slices.Clone(r.closed)
	for _, run := range r.open {
		out = append(out, *run)
	}
	slices.SortFunc(out, func(a, b learnreplay.CaptureEngineConfig) int {
		for _, c := range []int{strings.Compare(a.ModelID, b.ModelID), strings.Compare(a.Variant, b.Variant),
			strings.Compare(a.Source, b.Source), a.From.Compare(b.From)} {
			if c != 0 {
				return c
			}
		}
		return strings.Compare(labelsKey(a.Labels), labelsKey(b.Labels))
	})
	return out
}

// engineConfigsAt is the configurations stated at the step api is set to:
// each controller series of a variant the scan found, and each cache series
// of a Pod f attributes, keyed by run (variant, source, configuration). A
// variant the scan first finds at a later step is not in variants before it,
// so its entry starts where its Pods do, not where its configuration series
// does.
func engineConfigsAt(ctx context.Context, api *windowAPI, f *fleet, opts Options,
	variants map[string]*variantInfo, at time.Time) (map[string]learnreplay.CaptureEngineConfig, error) {
	seen := map[string]learnreplay.CaptureEngineConfig{}
	add := func(variant, src string, labels map[string]string) {
		v := variants[variant]
		if v == nil {
			return
		}
		seen[variant+"\x00"+src+"\x00"+labelsKey(labels)] = learnreplay.CaptureEngineConfig{
			ModelID: v.model, Variant: variant, Source: src, Labels: labels}
	}
	val, _, _, err := api.Query(ctx, engineConfigQuery(opts.Namespace), at)
	if err != nil {
		return nil, err
	}
	vec, _ := val.(model.Vector)
	for _, s := range vec {
		if engineConfigNamespace(s.Metric) != opts.Namespace {
			continue
		}
		v := variants[string(s.Metric[constants.LabelVariantName])]
		if v == nil || v.model != string(s.Metric[constants.LabelModelName]) {
			continue
		}
		add(string(s.Metric[constants.LabelVariantName]), learnreplay.EngineConfigFromController,
			configLabels(s.Metric, learnreplay.EngineConfigFromController))
	}
	if opts.Engine != inferenceengine.EngineSGLang {
		val, _, _, err = api.Query(ctx, cacheConfigQuery(opts.Namespace), at)
		if err != nil {
			return nil, err
		}
		vec, _ = val.(model.Vector)
		for _, s := range vec {
			name := string(s.Metric["pod"])
			if name == "" {
				name = string(s.Metric["pod_name"])
			}
			if p := f.lookup(name); p != nil && p.variant != "" {
				add(p.variant, learnreplay.EngineConfigFromCache, configLabels(s.Metric, learnreplay.EngineConfigFromCache))
			}
		}
	}
	return seen, nil
}

// engineConfigCompared are the llmsm_engine_config labels a TTFT built from
// its parts, or the step budget, reads, which a capture's variants otherwise
// take from flags (CaptureVariant.Params): each is compared, by
// FlagEngineConfigDiffers. speculative_config sets the draft slots a step
// holds and the accepted-count bound on an ITL reading; block_size the KV
// a block holds.
var engineConfigCompared = []string{
	"effective_max_batched_tokens", "max_num_seqs", "tensor_parallel_size", "pipeline_parallel_size",
	"data_parallel_size", "expert_parallel", "kv_cache_dtype", "kv_connector", "speculative_config", "block_size",
}

// cacheConfigCompared are the vllm:cache_config_info labels compared against
// capture parameters, even where no controller published llmsm_engine_config.
var cacheConfigCompared = []string{"block_size", "enable_prefix_caching", "gpu_memory_utilization"}

// engineConfigFlags is a FlagEngineConfigDiffers line for each variant whose
// controller entries state an engineConfigCompared field other than its
// Params do, and a FlagCacheConfigDiffers line for each whose cache entries
// state a cacheConfigCompared field other than its Params do, in variant
// order. Generate files Params; the line says the recording's own statement
// disagreed.
func engineConfigFlags(configs []learnreplay.CaptureEngineConfig, variants []learnreplay.CaptureVariant) []string {
	var flags []string
	for _, v := range variants {
		fromFlags := map[string]string{}
		values := v.Params.FingerprintValues()
		for i, name := range capacity.FingerprintFields() {
			fromFlags[name] = values[i]
		}
		differsFromFlags := func(name, observed string) bool {
			switch name {
			case "enable_prefix_caching":
				enabled, err := strconv.ParseBool(observed)
				wantEnabled := !v.Params.PrefixCachingDisabled
				return err == nil && enabled != wantEnabled
			case "gpu_memory_utilization":
				utilization, err := strconv.ParseFloat(observed, 64)
				return err == nil && utilization > 0 && utilization <= 1 && utilization != v.Params.GpuMemoryUtilization
			default:
				return observed != fromFlags[name]
			}
		}
		differing := func(src string, compared []string) []string {
			differs := map[string]bool{}
			for _, c := range configs {
				if c.Source != src || c.ModelID != v.ModelID || c.Variant != v.Name {
					continue
				}
				for _, name := range compared {
					if got, ok := c.Labels[name]; ok && differsFromFlags(name, got) {
						differs[name] = true
					}
				}
			}
			var names []string
			for _, name := range compared {
				if differs[name] {
					names = append(names, name)
				}
			}
			return names
		}
		if names := differing(learnreplay.EngineConfigFromController, engineConfigCompared); len(names) > 0 {
			flags = append(flags, fmt.Sprintf(FlagEngineConfigDiffers, v.Name, strings.Join(names, ", ")))
		}
		if names := differing(learnreplay.EngineConfigFromCache, cacheConfigCompared); len(names) > 0 {
			flags = append(flags, fmt.Sprintf(FlagCacheConfigDiffers, v.Name, strings.Join(names, ", ")))
		}
	}
	return flags
}
