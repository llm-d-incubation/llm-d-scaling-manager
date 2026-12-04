package registration

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source/prometheus"
)

// routerLayoutFixture is the promtool unit test that evaluates the router
// queries the registry builds on synthetic series of every router layout
// router_layout.go names (hack/check-collector-queries.sh runs it). The
// fixture is generated from routerLayouts below: set
// UPDATE_ROUTER_LAYOUTS=1 to rewrite it, and TestRouterLayoutFixture fails
// whenever the committed file and the registry's queries disagree.
const routerLayoutFixture = "testdata/router-layouts.test.yaml"

// fixtureSteps is how many 15s samples each input series holds; the
// fixture evaluates at fixtureEval, past every query's window.
const (
	fixtureSteps = 60
	fixtureEval  = "10m"
)

// layoutSeries is one input series: a counter rising at rate a second, or
// a gauge holding value.
type layoutSeries struct {
	series string
	rate   float64
	gauge  bool
	value  float64
}

func (s layoutSeries) values() string {
	if s.gauge {
		return fmt.Sprintf("%gx%d", s.value, fixtureSteps)
	}
	return fmt.Sprintf("0+%gx%d", s.rate*15, fixtureSteps)
}

// layoutExpect is one query's expected samples in one layout: labels to
// value.
type layoutExpect struct {
	query   string
	samples map[string]float64
}

// routerLayout is one namespace laid out as one router layout.
type routerLayout struct {
	ns, about string
	series    []layoutSeries
	expect    []layoutExpect
}

// epp is the series one EPP replica (job, pod) exports for model at rate
// requests a second: its flow-control enqueues and queue, its placements,
// its TTFT (streamed, or not for a prefill-phase call), its output tokens
// (outTokens a request), its request processing and its dispatched waits.
func epp(ns, job, pod, model string, rate, outTokens float64, streamed bool) []layoutSeries {
	l := fmt.Sprintf(`namespace=%q,job=%q,pod=%q`, ns, job, pod)
	m := fmt.Sprintf(`model_name=%q,target_model_name=%q`, model, model)
	streaming := "true"
	if !streamed {
		streaming = "false"
	}
	le1 := 0.0
	if outTokens <= 1 {
		le1 = rate
	}
	duration, le2 := 10.0, 0.0
	if !streamed {
		duration, le2 = 1.5, rate
	}
	return []layoutSeries{
		{series: `llm_d_epp_flow_control_request_enqueue_duration_seconds_count{` + l + `,fairness_id="default",priority="0",outcome="Dispatched"}`, rate: rate},
		{series: `llm_d_epp_flow_control_queue_size{` + l + `,` + m + `,fairness_id="default",priority="0",inference_pool="` + job + `-pool"}`, gauge: true},
		{series: `llm_d_epp_scheduler_attempts_total{` + l + `,status="success",target_model_name="` + model + `",endpoint_name="` + job + `-server-0"}`, rate: rate},
		{series: `llm_d_epp_request_ttft_seconds_count{` + l + `,` + m + `,streaming="` + streaming + `"}`, rate: rate},
		{series: `llm_d_epp_request_ttft_seconds_sum{` + l + `,` + m + `,streaming="` + streaming + `"}`, rate: rate * 0.5},
		{series: `llm_d_epp_request_output_tokens_sum{` + l + `,` + m + `}`, rate: rate * outTokens},
		{series: `llm_d_epp_request_output_tokens_count{` + l + `,` + m + `}`, rate: rate},
		{series: `llm_d_epp_request_output_tokens_bucket{` + l + `,` + m + `,le="1"}`, rate: le1},
		{series: `llm_d_epp_request_output_tokens_bucket{` + l + `,` + m + `,le="+Inf"}`, rate: rate},
		{series: `llm_d_epp_request_processing_duration_seconds_count{` + l + `}`, rate: rate},
		{series: `llm_d_epp_flow_control_request_queue_duration_seconds_bucket{` + l + `,` + m + `,fairness_id="default",priority="0",inference_pool="` + job + `-pool",outcome="Dispatched",le="+Inf"}`, rate: rate},
		// The request duration: 1.5 s for a prefill-phase call (not
		// streamed), 10 s for a streamed one.
		{series: `llm_d_epp_request_duration_seconds_count{` + l + `,` + m + `}`, rate: rate},
		{series: `llm_d_epp_request_duration_seconds_sum{` + l + `,` + m + `}`, rate: rate * duration},
		{series: `llm_d_epp_request_duration_seconds_bucket{` + l + `,` + m + `,le="2"}`, rate: le2},
		{series: `llm_d_epp_request_duration_seconds_bucket{` + l + `,` + m + `,le="+Inf"}`, rate: rate},
	}
}

// coordinator is one coordinator replica's request counter for model m,
// and its request duration, 12 s a request: 0.5 s outside the 1.5 s
// prefill-phase and 10 s decode-phase calls.
func coordinator(ns, pod string, rate float64) []layoutSeries {
	l := fmt.Sprintf(`namespace=%q,job="coordinator",pod=%q,model_name="m"`, ns, pod)
	return []layoutSeries{
		{series: `llm_d_coordinator_request_total{` + l + `}`, rate: rate},
		{series: `llm_d_coordinator_request_duration_seconds_count{` + l + `}`, rate: rate},
		{series: `llm_d_coordinator_request_duration_seconds_sum{` + l + `}`, rate: rate * 12},
	}
}

// phaseSamples is the expected samples of the coordinator phase queries
// for model m at rate requests a second behind role-scoped EPPs: the
// prefill phase's 1.5 s calls and the 0.5 s outside the EPPs.
func phaseSamples(rate float64) []layoutExpect {
	return []layoutExpect{
		{QuerySLORouterPrefillPhaseBuckets, map[string]float64{
			`{le="2",model_name="m",target_model_name="m"}`: rate, `{le="+Inf",model_name="m",target_model_name="m"}`: rate}},
		{QuerySLORouterPrefillPhaseSum, map[string]float64{`{model_name="m",target_model_name="m"}`: rate * 1.5}},
		{QuerySLORouterPrefillPhaseCount, map[string]float64{`{model_name="m",target_model_name="m"}`: rate}},
		{QuerySLORouterCoordinatorOverhead, map[string]float64{`{model_name="m",target_model_name="m"}`: 0.5}},
	}
}

// noPhases is the expectation of no prefill phase and no coordinator
// overhead: what a layout without a coordinator reads.
func noPhases() []layoutExpect {
	return []layoutExpect{{QuerySLORouterPrefillPhaseCount, nil}, {QuerySLORouterCoordinatorOverhead, nil}}
}

// fromCoordinator is e with the TTFT queries' samples carrying the
// coordinator's source label, as the coordinator's arm of the TTFT reads.
func fromCoordinator(e []layoutExpect) []layoutExpect {
	for i := range e {
		if e[i].query != QuerySLORouterTTFTCount && e[i].query != QuerySLORouterTTFTSum {
			continue
		}
		s := map[string]float64{}
		for k, v := range e[i].samples {
			s[strings.TrimSuffix(k, "}")+`,ttft_source="coordinator"}`] = v
		}
		e[i].samples = s
	}
	return e
}

// modelSamples is the expected samples of the per-model queries for one
// model, at a true request rate of rate and TTFT sum rate ttftSum: none of
// the model's requests read as a one-token output.
func modelSamples(ns, model string, rate, ttftSum float64) []layoutExpect {
	m := fmt.Sprintf(`{model_name=%q,target_model_name=%q}`, model, model)
	b := func(le string) string {
		return fmt.Sprintf(`{le=%q,model_name=%q,target_model_name=%q}`, le, model, model)
	}
	return []layoutExpect{
		{QueryModelArrivalRate, map[string]float64{fmt.Sprintf(`{namespace=%q,target_model_name=%q}`, ns, model): rate}},
		{QuerySLORouterTTFTCount, map[string]float64{m: rate}},
		{QuerySLORouterTTFTSum, map[string]float64{m: ttftSum}},
		{QuerySLORouterOutputTokenBuckets, map[string]float64{b("1"): 0, b("+Inf"): rate}},
		{QueryFlowControlWaitBuckets, map[string]float64{b("+Inf"): rate}},
	}
}

// mergeSamples joins the expectations of several models' queries: a query
// of a namespace serving two models returns both.
func mergeSamples(groups ...[]layoutExpect) []layoutExpect {
	var out []layoutExpect
	at := map[string]int{}
	for _, g := range groups {
		for _, e := range g {
			i, ok := at[e.query]
			if !ok {
				at[e.query] = len(out)
				out = append(out, layoutExpect{e.query, map[string]float64{}})
				i = len(out) - 1
			}
			for k, v := range e.samples {
				out[i].samples[k] = v
			}
		}
	}
	return out
}

func processing(rate float64) layoutExpect {
	return layoutExpect{QuerySLORouterProcessingCount, map[string]float64{`{}`: rate}}
}

// routerLayouts are the layouts and what each query must read in them.
// Each model serves 4 requests a second unless it says otherwise.
var routerLayouts = []routerLayout{{
	ns:     "single",
	about:  "one EPP, one replica: the baseline, read as before",
	series: epp("single", "epp", "epp-0", "m", 4, 100, true),
	expect: slices.Concat(modelSamples("single", "m", 4, 2), []layoutExpect{processing(4)}, noPhases()),
}, {
	ns:    "ha",
	about: "one EPP, three replicas: two active-active, one standby exporting zeros",
	series: slices.Concat(epp("ha", "epp", "epp-0", "m", 2, 100, true), epp("ha", "epp", "epp-1", "m", 2, 100, true),
		epp("ha", "epp", "epp-2", "m", 0, 100, true)),
	expect: append(modelSamples("ha", "m", 4, 2), processing(4)),
}, {
	ns:     "pools",
	about:  "two InferencePools, each its own EPP and model: never summed across models",
	series: slices.Concat(epp("pools", "epp-a", "epp-a-0", "a", 3, 100, true), epp("pools", "epp-b", "epp-b-0", "b", 1, 100, true)),
	expect: append(mergeSamples(modelSamples("pools", "a", 3, 1.5), modelSamples("pools", "b", 1, 0.5)),
		// The processing series carry no model: the namespace's, as before.
		processing(4)),
}, {
	ns: "split",
	about: "a coordinator (two replicas) in front of a prefill EPP and a decode EPP (two replicas each), " +
		"and a stale EPP of an earlier generation: each request counted once",
	series: slices.Concat(
		coordinator("split", "coordinator-0", 2), coordinator("split", "coordinator-1", 2),
		epp("split", "epp-prefill", "epp-prefill-0", "m", 2, 1, false), epp("split", "epp-prefill", "epp-prefill-1", "m", 2, 1, false),
		epp("split", "epp-decode", "epp-decode-0", "m", 2, 100, true), epp("split", "epp-decode", "epp-decode-1", "m", 2, 100, true),
		epp("split", "epp-old", "epp-old-0", "m", 0, 100, true)),
	expect: slices.Concat(modelSamples("split", "m", 4, 2), []layoutExpect{processing(4)}, phaseSamples(4)),
}, {
	ns:    "coordttft",
	about: "the split layout with a coordinator that exports the client's TTFT: the TTFT is the coordinator's",
	series: slices.Concat(
		coordinator("coordttft", "coordinator-0", 4),
		[]layoutSeries{
			{series: `llm_d_coordinator_request_ttft_seconds_count{namespace="coordttft",job="coordinator",pod="coordinator-0",model_name="m"}`, rate: 4},
			{series: `llm_d_coordinator_request_ttft_seconds_sum{namespace="coordttft",job="coordinator",pod="coordinator-0",model_name="m"}`, rate: 10}},
		epp("coordttft", "epp-prefill", "epp-prefill-0", "m", 4, 1, false),
		epp("coordttft", "epp-decode", "epp-decode-0", "m", 4, 100, true)),
	expect: slices.Concat(fromCoordinator(modelSamples("coordttft", "m", 4, 10)), []layoutExpect{processing(4)},
		phaseSamples(4)[2:]),
}, {
	ns:    "coordidle",
	about: "a coordinator that serves nothing beside an EPP that serves the model: the EPP's",
	series: slices.Concat(coordinator("coordidle", "coordinator-0", 0),
		epp("coordidle", "epp", "epp-0", "m", 4, 100, true)),
	expect: slices.Concat(modelSamples("coordidle", "m", 4, 2), []layoutExpect{processing(4)}, noPhases()[1:]),
}, {
	ns: "oneepp",
	about: "a coordinator in front of one EPP that runs both phases' profiles: the request rate is the coordinator's; " +
		"the EPP's per-request series cannot be split by phase and keep one observation per phase",
	series: slices.Concat(coordinator("oneepp", "coordinator-0", 4),
		epp("oneepp", "epp", "epp-0", "m", 4, 1, false), epp("oneepp", "epp", "epp-1", "m", 4, 100, true)),
	expect: []layoutExpect{
		{QueryModelArrivalRate, map[string]float64{`{namespace="oneepp",target_model_name="m"}`: 4}},
		processing(8),
		// No prefill phase of its own; the time outside the EPPs is read
		// over both phases' calls all the same.
		{QuerySLORouterPrefillPhaseCount, nil},
		{QuerySLORouterCoordinatorOverhead, map[string]float64{`{model_name="m",target_model_name="m"}`: 0.5}},
	},
}}

// buildRouterQuery is the registry's query name for namespace ns.
func buildRouterQuery(t *testing.T, reg *source.SourceRegistry, name, ns string) string {
	t.Helper()
	q, err := reg.Get("prometheus").QueryList().Build(name, map[string]string{source.ParamNamespace: ns})
	if err != nil {
		t.Fatalf("building %s: %v", name, err)
	}
	return q
}

// renderRouterLayoutFixture renders the promtool fixture from
// routerLayouts with the queries reg builds.
func renderRouterLayoutFixture(t *testing.T, reg *source.SourceRegistry) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("# promtool unit test of the router queries in every router layout\n" +
		"# (internal/collector/registration/router_layout.go; hack/check-collector-queries.sh\n" +
		"# runs it). GENERATED by TestRouterLayoutFixture from routerLayouts: edit the\n" +
		"# Go test and rerun it with UPDATE_ROUTER_LAYOUTS=1, never this file.\n" +
		"tests:\n")
	for _, l := range routerLayouts {
		fmt.Fprintf(&b, "  # %s: %s\n", l.ns, l.about)
		b.WriteString("  - interval: 15s\n    input_series:\n")
		for _, s := range l.series {
			fmt.Fprintf(&b, "      - series: '%s'\n        values: '%s'\n", s.series, s.values())
		}
		b.WriteString("    promql_expr_test:\n")
		for _, e := range l.expect {
			fmt.Fprintf(&b, "      - expr: '%s'\n        eval_time: %s\n        exp_samples:\n", buildRouterQuery(t, reg, e.query, l.ns), fixtureEval)
			labels := make([]string, 0, len(e.samples))
			for k := range e.samples {
				labels = append(labels, k)
			}
			sort.Strings(labels)
			for _, k := range labels {
				fmt.Fprintf(&b, "          - labels: '%s'\n            value: %g\n", k, e.samples[k])
			}
		}
	}
	return b.String()
}

// TestRouterLayoutFixture holds the committed fixture to the queries the
// registry builds and the layouts above: a query changed without the
// fixture, or the fixture edited by hand, fails here, and promtool then
// evaluates what the registry builds.
func TestRouterLayoutFixture(t *testing.T) {
	reg := source.NewSourceRegistry()
	if err := reg.Register("prometheus", prometheus.NewPrometheusSource(
		context.Background(), &mockPrometheusAPI{},
		prometheus.DefaultPrometheusSourceConfig())); err != nil {
		t.Fatalf("registering the prometheus source: %v", err)
	}
	RegisterAlwaysOnQueries(reg)
	RegisterSLOQueries(reg)
	RegisterFlowControlPoolQueries(reg)

	want := renderRouterLayoutFixture(t, reg)
	if strings.Contains(want, "{{") {
		t.Fatalf("a built query still holds a template action")
	}
	path := filepath.FromSlash(routerLayoutFixture)
	if os.Getenv("UPDATE_ROUTER_LAYOUTS") == "1" {
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatalf("writing %s: %v", path, err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	if strings.ReplaceAll(string(got), "\r\n", "\n") != want {
		t.Fatalf("%s is not what routerLayouts and the registry's queries render; rerun with UPDATE_ROUTER_LAYOUTS=1", routerLayoutFixture)
	}
	cases := strings.Count(want, "      - expr: ")
	if cases != 49 {
		t.Fatalf("the fixture holds %d query cases, not 49: update the count here and in hack/check-collector-queries.sh deliberately", cases)
	}
	t.Logf("%d layouts, %d query cases", len(routerLayouts), cases)
}
