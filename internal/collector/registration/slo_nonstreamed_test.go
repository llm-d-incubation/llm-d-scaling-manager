package registration

import (
	"strings"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
)

// The non-streamed series are the same EPP histogram's streaming="false"
// ones, per model, from the decode-phase EPPs, and never the streamed TTFT's
// own: the TTFT queries keep streaming="true" alone.
func TestSLORouterQueries_TheNonStreamedSeriesAreApart(t *testing.T) {
	reg := source.NewSourceRegistry()
	if err := reg.Register("prometheus", source.NewNoOpSource()); err != nil {
		t.Fatal(err)
	}
	RegisterSLOQueries(reg)
	ql := reg.Get("prometheus").QueryList()
	build := func(name string) string {
		q, err := ql.Build(name, map[string]string{source.ParamNamespace: "ns"})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return strings.Join(strings.Fields(q), " ")
	}
	for name, c := range map[string]struct{ metric, by string }{
		QuerySLORouterNonStreamedTTFTBuckets: {"llm_d_epp_request_ttft_seconds_bucket", "sum by (model_name, target_model_name, le)"},
		QuerySLORouterNonStreamedTTFTSum:     {"llm_d_epp_request_ttft_seconds_sum", "sum by (model_name, target_model_name)"},
		QuerySLORouterNonStreamedTTFTCount:   {"llm_d_epp_request_ttft_seconds_count", "sum by (model_name, target_model_name)"},
	} {
		q := build(name)
		for _, want := range []string{c.metric, `streaming="false"`, `namespace="ns"`, c.by, "[" + SLORouterWindow + "]",
			"unless on (namespace, job)"} {
			if !strings.Contains(q, want) {
				t.Errorf("%s lacks %q: %s", name, want, q)
			}
		}
		if strings.Contains(q, c.metric+`{namespace="ns",streaming="true"}`) || strings.Contains(q, "llm_d_coordinator_request_ttft") {
			t.Errorf("%s reads the streamed or the coordinator's TTFT: %s", name, q)
		}
	}
	for _, name := range []string{QuerySLORouterTTFTBuckets, QuerySLORouterTTFTSum, QuerySLORouterTTFTCount} {
		if q := build(name); strings.Contains(q, `streaming="false"`) {
			t.Errorf("%s mixes the non-streamed series into the TTFT: %s", name, q)
		}
	}
}
