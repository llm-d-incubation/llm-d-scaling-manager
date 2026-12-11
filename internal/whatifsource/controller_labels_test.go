package whatifsource

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/metrics"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
)

// The controller's series as Prometheus stores them: published by the
// controller's own code (internal/metrics), gathered from its registry, and
// scraped, so that every name, label and value is the one a real controller
// exports. The capture's queries are then evaluated on them.

const (
	labelsNS         = "models-a"
	labelsController = "scaling-manager-system"
	labelsVariant    = "m-dec"
)

// scrapedSample is one sample as Prometheus stores it.
type scrapedSample struct {
	labels map[string]string
	value  float64
}

// publishedControllerSeries publishes, through the controller's metrics
// package, one decode variant's X and Y (and the v2 TTFT model's would-be
// X beside them), two quota entries' shortfalls and the slo analyzer's
// predictions (and the v2 models' beside them), and returns every sample
// of ControllerSeries as Prometheus scrapes the controller from
// controllerNS: the series' own namespace moved to exported_namespace, the
// target's in namespace. honor keeps the series' labels as they are, as a
// scrape with honorLabels does.
func publishedControllerSeries(t *testing.T, controllerNS string, honor bool) map[string][]scrapedSample {
	t.Helper()
	t.Setenv(metrics.ControllerInstanceEnvVar, "")
	reg := prometheus.NewRegistry()
	require.NoError(t, metrics.InitMetrics(reg))
	t.Cleanup(func() { metrics.PublishReplicaGaps(nil, nil) })
	gap := metrics.ReplicaGap{Namespace: labelsNS, ModelName: "org/model", VariantName: labelsVariant, Role: "decode",
		Mode: constants.ReplicasModePassive, Suggested: 7, Provided: 4,
		Short: []metrics.ReplicaShort{
			{Reason: constants.ReplicasShortReasonQuota, LimiterName: "pool-a", Replicas: 1},
			{Reason: constants.ReplicasShortReasonQuota, LimiterName: "pool-b", Replicas: 2},
		}}
	wouldBe := gap
	wouldBe.Learner, wouldBe.Suggested, wouldBe.Provided, wouldBe.Short = learn.TTFTMixture, 11, 0, nil
	metrics.PublishReplicaGaps([]metrics.ReplicaGap{gap, wouldBe}, nil)
	metrics.PublishSLO(metrics.SLOModelSnapshot{Namespace: labelsNS, ModelName: "org/model", Predicted: []metrics.SLOPrediction{
		{Objective: constants.SLOObjectiveTTFT, Variant: labelsVariant, Statistic: "p90", Learner: learn.SLO, Seconds: 0.8},
		{Objective: constants.SLOObjectiveTTFT, Variant: labelsVariant, Statistic: "p90", Learner: learn.TTFTMixture, Seconds: 1.9},
		{Objective: constants.SLOObjectiveTPOT, Variant: labelsVariant, Statistic: "mean", Learner: learn.SLO, Seconds: 0.03},
		{Objective: constants.SLOObjectiveTPOT, Variant: labelsVariant, Statistic: "mean", Learner: "tpot-distribution", Seconds: 0.05},
	}}, time.Now())
	t.Cleanup(func() { metrics.DeleteSLOModel(labelsNS, "org/model") })
	families, err := reg.Gather()
	require.NoError(t, err)
	want := map[string]bool{}
	for _, s := range ControllerSeries {
		want[s] = true
	}
	out := map[string][]scrapedSample{}
	for _, f := range families {
		if !want[f.GetName()] {
			continue
		}
		for _, m := range f.GetMetric() {
			l := map[string]string{}
			for _, p := range m.GetLabel() {
				if p.GetValue() != "" {
					l[p.GetName()] = p.GetValue()
				}
			}
			if !honor {
				if ns, ok := l[constants.LabelNamespace]; ok {
					l["exported_namespace"] = ns
				}
				l[constants.LabelNamespace] = controllerNS
				l["job"], l["pod"] = "scaling-manager-controller-manager-metrics-service", "scaling-manager-controller-manager-0"
			}
			out[f.GetName()] = append(out[f.GetName()], scrapedSample{labels: l, value: m.GetGauge().GetValue()})
		}
	}
	for _, s := range ControllerSeries {
		require.NotEmpty(t, out[s], "premise: the controller published no %s", s)
	}
	return out
}

var (
	// promSelector is one series selector of a query, promMatcher one
	// matcher in it, promAgg one aggregation's grouping.
	promSelector = regexp.MustCompile(`([a-z_:]+)\{([^{}]*)\}`)
	promMatcher  = regexp.MustCompile(`^\s*([a-z_]+)\s*(=~|!~|!=|=)\s*"((?:[^"\\]|\\.)*)"\s*$`)
	promAgg      = regexp.MustCompile(`(max|sum) by \(([^)]*)\)`)
)

// evalControllerQuery evaluates q, a ControllerQuery, on samples: the
// selectors joined by or, then each aggregation from the innermost out. It
// accepts only the query shapes ControllerQuery writes (equality matchers,
// max by and sum by) and fails on anything else, rather than guess. It
// returns each output sample's value by its labels, k=v joined by commas.
func evalControllerQuery(t *testing.T, q string, samples []scrapedSample) map[string]float64 {
	t.Helper()
	var selected []scrapedSample
	seen := map[int]bool{}
	sels := promSelector.FindAllStringSubmatch(q, -1)
	require.NotEmpty(t, sels, "no selector in %s", q)
	for _, sel := range sels {
		matchers := strings.Split(sel[2], ",")
		ms := make([][3]string, 0, len(matchers))
		for _, part := range matchers {
			m := promMatcher.FindStringSubmatch(part)
			require.NotNil(t, m, "matcher %q of %s", part, q)
			require.Equal(t, "=", m[2], "only equality matchers are evaluated: %s", q)
			v, err := strconv.Unquote(`"` + m[3] + `"`)
			require.NoError(t, err)
			ms = append(ms, [3]string{m[1], m[2], v})
		}
		for i, s := range samples {
			ok := true
			for _, m := range ms {
				ok = ok && s.labels[m[0]] == m[2]
			}
			if ok && !seen[i] {
				seen[i] = true
				selected = append(selected, s)
			}
		}
	}
	aggs := promAgg.FindAllStringSubmatch(q, -1)
	require.NotEmpty(t, aggs, "no aggregation in %s", q)
	vec := selected
	for i := len(aggs) - 1; i >= 0; i-- {
		labels := strings.Split(aggs[i][2], ",")
		by := make([]string, 0, len(labels))
		for _, l := range labels {
			by = append(by, strings.TrimSpace(l))
		}
		groups := map[string]*scrapedSample{}
		var keys []string
		for _, s := range vec {
			l := map[string]string{}
			var parts []string
			for _, b := range by {
				if v := s.labels[b]; v != "" {
					l[b] = v
					parts = append(parts, b+"="+v)
				}
			}
			k := strings.Join(parts, ",")
			g := groups[k]
			switch {
			case g == nil:
				groups[k] = &scrapedSample{labels: l, value: s.value}
				keys = append(keys, k)
			case aggs[i][1] == "sum":
				g.value += s.value
			case s.value > g.value:
				g.value = s.value
			}
		}
		vec = nil
		sort.Strings(keys)
		for _, k := range keys {
			vec = append(vec, *groups[k])
		}
	}
	out := map[string]float64{}
	for _, s := range vec {
		parts := make([]string, 0, len(s.labels))
		for k, v := range s.labels {
			parts = append(parts, k+"="+v)
		}
		sort.Strings(parts)
		out[strings.Join(parts, ",")] = s.value
	}
	return out
}

// What the capture reads of a real controller's series, as Prometheus
// scrapes it from another namespace than the model's (the model's in
// exported_namespace), and as one that honors its labels (the model's in
// namespace): X is the analyzers' own, not the v2 TTFT model's would-be
// figure; the shortfall of a reason is the sum over the quota entries
// short; the predicted latency is the slo learner's, by statistic; every
// label the queries group by is one the controller publishes the series
// with. The names and labels are the metrics package's, not retyped.
func TestControllerQuery_ReadsTheSeriesTheControllerExports(t *testing.T) {
	v := constants.LabelVariantName + "=" + labelsVariant
	want := map[string]map[string]float64{
		constants.LLMSMReplicasSuggested:       {v: 7},
		constants.LLMSMReplicasProvided:        {constants.LabelMode + "=" + constants.ReplicasModePassive + "," + v: 4},
		constants.LLMSMReplicasShort:           {constants.LabelReason + "=" + constants.ReplicasShortReasonQuota + "," + v: 3},
		constants.LLMSMSLOPredictedTTFTSeconds: {constants.LabelStatistic + "=p90," + v: 0.8},
		constants.LLMSMSLOPredictedTPOTSeconds: {constants.LabelStatistic + "=mean," + v: 0.03},
	}
	for _, tc := range []struct {
		name  string
		ns    string
		honor bool
	}{
		{"scraped from the controller's own namespace", labelsController, false},
		{"scraped from the model's namespace", labelsNS, false},
		{"scraped with honorLabels", labelsController, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scraped := publishedControllerSeries(t, tc.ns, tc.honor)
			for _, s := range ControllerSeries {
				q := ControllerQuery(labelsNS, s)
				assert.Equal(t, want[s], evalControllerQuery(t, q, scraped[s]), "%s\n%s", s, q)
				// Another namespace's capture reads none of it.
				assert.Empty(t, evalControllerQuery(t, ControllerQuery("models-b", s), scraped[s]), "%s read from models-b", s)
				for _, agg := range promAgg.FindAllStringSubmatch(q, -1) {
					for _, l := range strings.Split(agg[2], ",") {
						l = strings.TrimSpace(l)
						found := false
						for _, smp := range scraped[s] {
							_, ok := smp.labels[l]
							found = found || ok
						}
						assert.True(t, found, "%s is grouped by %s, a label the controller does not publish it with", s, l)
					}
				}
			}
		})
	}
}
