package registration

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
)

// The per-pod series that say what a cached prompt token from outside the
// GPU costs to load: the bytes a pod moved a second, and the seconds it
// spent moving them a second, for each way KV reaches its GPU. Beside the
// cached tokens by tier (cache_tiers.go), they price a host, disk or peer
// hit in the capacity planner (slo.SwitchTTFTTierLoad): the seconds a
// second over the tokens a second is the load time per token. Recorded
// only, issued only while recording, vLLM only, as the cache tiers are; an
// engine that does not publish one returns no series, and the row reads it
// as unknown.
const (
	// QueryKVOffloadLoadByteRate and QueryKVOffloadLoadSecondsRate are the
	// bytes, and the seconds of transfer, the OffloadingConnector loaded
	// from its offload medium into the GPU per pod, over [1m]
	// (vllm:kv_offload_load_bytes and _load_time, v0.24.0 and later).
	QueryKVOffloadLoadByteRate    = "kv_offload_load_byte_rate"
	QueryKVOffloadLoadSecondsRate = "kv_offload_load_seconds_rate"

	// QueryKVOffloadStoreByteRate and QueryKVOffloadStoreSecondsRate are the
	// bytes, and the seconds of transfer, the OffloadingConnector stored
	// from the GPU into its offload medium per pod, over [1m]
	// (vllm:kv_offload_store_bytes and _store_time): the rate the CPU tier
	// is written at, whose stated bytes over it are the tier's horizon.
	QueryKVOffloadStoreByteRate    = "kv_offload_store_byte_rate"
	QueryKVOffloadStoreSecondsRate = "kv_offload_store_seconds_rate"

	// QueryKVTierReadByteRate and QueryKVTierReadSecondsRate are the bytes,
	// and the seconds, a tiering offload spec read from its secondary tiers
	// (a peer, a file system) into its primary CPU tier per pod, over [1m]
	// (vllm:kv_offload_tiering_read_bytes and _read_time, v0.28.0 and
	// later): the step before the load into the GPU.
	QueryKVTierReadByteRate    = "kv_tier_read_byte_rate"
	QueryKVTierReadSecondsRate = "kv_tier_read_seconds_rate"

	// QueryNIXLByteRate and QueryNIXLSecondsRate are the bytes, and the
	// seconds of transfer, a pod's NixlConnector moved per second, over
	// [1m] (vllm:nixl_bytes_transferred and nixl_xfer_time_seconds, the
	// histograms' sums).
	QueryNIXLByteRate    = "nixl_byte_rate"
	QueryNIXLSecondsRate = "nixl_seconds_rate"

	// QueryExternalKVTransferTokenRate is the prompt tokens a second a pod
	// took over its KV connector, over [1m]
	// (vllm:prompt_tokens_by_source{source="external_kv_transfer"}): on a
	// P/D decode pod, the tokens it pulled, which the NIXL bytes are read
	// over for the bytes a pulled token takes.
	QueryExternalKVTransferTokenRate = "external_kv_transfer_token_rate"
	// QueryKVFetchInProgress is the KV loads a pod had in flight, the mean
	// over [1m] summed over its ranks
	// (vllm:num_requests_kv_fetch_by_stage{stage="in_progress"}, v0.32.0 and
	// later, KV consumers only): the stage that waits on the link. Beside
	// QueryLandedQueueLength, which reads the completed_waiting stage.
	QueryKVFetchInProgress = "kv_fetch_in_progress"
)

// registerKVTransferQueries registers the queries above.
func registerKVTransferQueries(registry *source.QueryList) {
	for _, q := range []struct{ name, counter, what string }{
		{QueryKVOffloadLoadByteRate, "vllm:kv_offload_load_bytes_total", "Bytes the KV offloading connector loaded into the GPU per pod (bytes/s, 1m)"},
		{QueryKVOffloadLoadSecondsRate, "vllm:kv_offload_load_time_total", "Seconds of KV offload loads into the GPU per pod (s/s, 1m)"},
		{QueryKVOffloadStoreByteRate, "vllm:kv_offload_store_bytes_total", "Bytes the KV offloading connector stored from the GPU per pod (bytes/s, 1m)"},
		{QueryKVOffloadStoreSecondsRate, "vllm:kv_offload_store_time_total", "Seconds of KV offload stores from the GPU per pod (s/s, 1m)"},
		{QueryKVTierReadByteRate, "vllm:kv_offload_tiering_read_bytes_total", "Bytes a tiering offload read from its secondary tiers per pod (bytes/s, 1m)"},
		{QueryKVTierReadSecondsRate, "vllm:kv_offload_tiering_read_time_total", "Seconds of tiering offload reads from secondary tiers per pod (s/s, 1m)"},
		{QueryNIXLByteRate, "vllm:nixl_bytes_transferred_sum", "Bytes NIXL transferred per pod (bytes/s, 1m)"},
		{QueryNIXLSecondsRate, "vllm:nixl_xfer_time_seconds_sum", "Seconds of NIXL transfers per pod (s/s, 1m)"},
	} {
		registry.MustRegister(source.QueryTemplate{
			Name:        q.name,
			Type:        source.QueryTypePromQL,
			Template:    perPodRate(q.counter, TTFTInputWindow),
			Params:      []string{source.ParamNamespace},
			Description: q.what + " (vLLM only)",
		})
	}
	registry.MustRegister(source.QueryTemplate{
		Name: QueryExternalKVTransferTokenRate,
		Type: source.QueryTypePromQL,
		Template: `sum by (model_name, instance, pod) (max by (model_name, instance, pod, engine) (rate(` +
			`vllm:prompt_tokens_by_source_total{namespace="{{.namespace}}",source="external_kv_transfer"}[` + TTFTInputWindow + `])))`,
		Params:      []string{source.ParamNamespace},
		Description: "Prompt tokens a pod took over its KV connector (tokens/s, 1m) (vLLM only)",
	})
	registry.MustRegister(source.QueryTemplate{
		Name: QueryKVFetchInProgress,
		Type: source.QueryTypePromQL,
		Template: `sum by (model_name, instance, pod) (max by (model_name, instance, pod, engine) (avg_over_time(` +
			`vllm:num_requests_kv_fetch_by_stage{namespace="{{.namespace}}",stage="in_progress"}[` + TTFTInputWindow + `])))`,
		Params:      []string{source.ParamNamespace},
		Description: "Mean KV loads in flight per pod over the last minute (KV consumers, v0.32.0 and later) (vLLM only)",
	})
}
