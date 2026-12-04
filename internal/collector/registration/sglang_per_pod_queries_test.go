package registration

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source/prometheus"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
)

// sglangPerPodQueryFixture is the promtool unit test that evaluates the SGLang
// queries reading the scheduler's series, which SGLang exports once per
// data-parallel rank (hack/check-collector-queries.sh runs it).
const sglangPerPodQueryFixture = "testdata/sglang-per-pod-queries.test.yaml"

// sglangRankQueries are the SGLang queries over the scheduler's series
// (sglangRankKey), each evaluated by the promtool fixture.
var sglangRankQueries = []string{
	QueryKvCacheUsage,
	QueryKvUsageInstant,
	QueryKvUsageMean,
	QueryQueueLength,
	QueryMaxRankKvCacheUsage,
	QueryMaxRankQueueLength,
	QueryCacheConfigInfo,
	QueryRunningRequests,
	QueryQueueMin,
	QueryAvgQueueTime,
	QueryQueueTimeBuckets,
	QueryAvgServiceTime,
}

// builtSGLangRankQueries returns the query the registry builds for each of
// sglangRankQueries in namespace ns, keyed by query name.
func builtSGLangRankQueries(t *testing.T, ns string) map[string]string {
	t.Helper()
	reg := source.NewSourceRegistry()
	if err := reg.Register("prometheus", prometheus.NewPrometheusSource(
		context.Background(), &mockPrometheusAPI{},
		prometheus.DefaultPrometheusSourceConfig())); err != nil {
		t.Fatalf("registering the prometheus source: %v", err)
	}
	RegisterSaturationQueries(reg)
	RegisterQueueingModelQueries(reg)
	RegisterAlwaysOnQueries(reg)

	built := make(map[string]string, len(sglangRankQueries))
	for _, name := range sglangRankQueries {
		q, err := reg.Get("prometheus").QueryList().Build(EngineQuery(inferenceengine.EngineSGLang, name),
			map[string]string{source.ParamNamespace: ns})
		if err != nil {
			t.Fatalf("building %s: %v", name, err)
		}
		built[name] = q
	}
	return built
}

// The promtool fixture evaluates copies of the SGLang queries: every one must
// appear in it exactly as the registry builds it, and it may hold nothing
// else.
func TestSGLangPerPodQueriesMatchPromtoolFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.FromSlash(sglangPerPodQueryFixture))
	if err != nil {
		t.Fatalf("reading %s: %v", sglangPerPodQueryFixture, err)
	}
	var fixture struct {
		Tests []struct {
			PromQLExprTest []struct {
				Expr       string           `yaml:"expr"`
				ExpSamples []map[string]any `yaml:"exp_samples"`
			} `yaml:"promql_expr_test"`
		} `yaml:"tests"`
	}
	if err := yaml.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("parsing %s: %v", sglangPerPodQueryFixture, err)
	}
	inFixture := map[string]int{}
	for _, tc := range fixture.Tests {
		for _, e := range tc.PromQLExprTest {
			if len(e.ExpSamples) == 0 {
				t.Errorf("fixture case %q expects no samples, which passes against any query", e.Expr)
			}
			inFixture[e.Expr]++
		}
	}
	if len(inFixture) == 0 {
		t.Fatalf("%s holds no promql_expr_test cases", sglangPerPodQueryFixture)
	}

	registered := map[string]bool{}
	for name, q := range builtSGLangRankQueries(t, "llm") {
		registered[q] = true
		if inFixture[q] != 1 {
			t.Errorf("%s: the registry builds\n  %s\nwhich the fixture evaluates %d times, not once", name, q, inFixture[q])
		}
	}
	for expr := range inFixture {
		if !registered[expr] {
			t.Errorf("the fixture evaluates a query the registry does not build:\n  %s", expr)
		}
	}
}

// Each SGLang query over the scheduler's series reads it once per
// data-parallel rank before it folds the ranks. A max over every series of a
// pod, as these queries took before, read one rank's KV, queue and batch
// beside the whole pod's token and request rates. The two busiest-rank
// queries are the exception by name.
func TestSGLangQueriesFoldDataParallelRanks(t *testing.T) {
	const perRank = "max by (model_name, instance, pod, dp_rank) ("
	for name, q := range builtSGLangRankQueries(t, "llm") {
		switch name {
		case QueryMaxRankKvCacheUsage, QueryMaxRankQueueLength:
			if strings.Contains(q, "dp_rank") || !strings.HasPrefix(q, "max by (model_name, instance, pod) (") {
				t.Errorf("%s is the busiest rank, a max over the pod's series:\n  %s", name, q)
			}
			continue
		}
		if !strings.Contains(q, perRank) && !strings.Contains(q, "max by (model_name, instance, pod, dp_rank, le) (") {
			t.Errorf("%s does not read the scheduler's series per data-parallel rank:\n  %s", name, q)
		}
		if strings.Contains(q, "max by (model_name, instance, pod) (max_over_time(sglang:token_usage") ||
			strings.Contains(q, "max by (model_name, instance, pod) (sglang:") {
			t.Errorf("%s takes a max over the pod's ranks:\n  %s", name, q)
		}
	}
}
