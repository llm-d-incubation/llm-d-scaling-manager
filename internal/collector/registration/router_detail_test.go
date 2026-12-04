package registration

import (
	"strings"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
)

// The router-detail histograms are read per model as the router's TTFT
// histogram is, fairness_id and priority summed, over the router's own
// window and in the one namespace; the prefix producer's is kept apart per
// router Pod and producer, as its _sum is. The names are the families of the
// llm-d router the repo pins (v1.0.0). The per-model ones are read from
// the decode-phase EPPs (router_layout.go; TestRouterLayoutFixture
// evaluates them in every router layout).
func TestRouterDetailQueries(t *testing.T) {
	perModel := func(metric string) string {
		return `sum by (model_name, target_model_name, le) ((rate(` + metric + `{namespace="ns"}[5m])` +
			` unless on (namespace, job) ` + strings.ReplaceAll(prefillPhaseEPPs(), "{{.namespace}}", "ns") + `))`
	}
	want := map[string]string{
		QuerySLORouterInputTokenBuckets:  perModel("llm_d_epp_request_input_tokens_bucket"),
		QuerySLORouterCachedTokenBuckets: perModel("llm_d_epp_request_cached_tokens_bucket"),
		QuerySLORouterOutputTokenBuckets: perModel("llm_d_epp_request_output_tokens_bucket"),
		QuerySLORouterPrefixPredictedBuckets: `sum by (pod, plugin_name, endpoint_role, le) (` +
			`rate(llm_d_epp_prefix_predicted_cached_tokens_bucket{namespace="ns"}[5m]))`,
	}
	names := make([]string, 0, len(want))
	for name := range want {
		names = append(names, name)
	}
	got := builtQueries(t, inferenceengine.EngineVLLM, names...)
	if len(got) != len(want) {
		t.Fatalf("built %d queries, want %d", len(got), len(want))
	}
	for name, q := range want {
		if got[name] != q {
			t.Errorf("%s:\n got %s\nwant %s", name, got[name], q)
		}
	}
}
