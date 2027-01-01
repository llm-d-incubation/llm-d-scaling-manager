package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-kit/log"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/util/teststorage"
)

func newNopLogger() log.Logger { return log.NewNopLogger() }

type synthSample struct {
	T int64
	V float64
}

type synthSeries struct {
	Labels  map[string]string // labels other than __name__
	Samples []synthSample
}

type synthMetric struct {
	Name   string
	Series []synthSeries
}

type exportJSONSeries struct {
	Metric     map[string]string `json:"metric"`
	Values     [][2]any          `json:"values"`
	Histograms [][2]any          `json:"histograms,omitempty"`
}

type exportJSONDoc struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
	Data   struct {
		ResultType string             `json:"resultType"`
		Result     []exportJSONSeries `json:"result"`
	} `json:"data"`
}

func formatExportValue(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func synthDoc(metricName string, series []synthSeries) exportJSONDoc {
	doc := exportJSONDoc{Status: "success"}
	doc.Data.ResultType = "matrix"
	doc.Data.Result = []exportJSONSeries{}
	for _, s := range series {
		m := map[string]string{"__name__": metricName}
		for k, v := range s.Labels {
			m[k] = v
		}
		js := exportJSONSeries{Metric: m, Values: make([][2]any, 0, len(s.Samples))}
		for _, smp := range s.Samples {
			js.Values = append(js.Values, [2]any{float64(smp.T) / 1000, formatExportValue(smp.V)})
		}
		doc.Data.Result = append(doc.Data.Result, js)
	}
	return doc
}

func exportFileName(metricName string, chunkStartSec int64) string {
	return fmt.Sprintf("%s.%d.json", strings.ReplaceAll(metricName, ":", "_"), chunkStartSec)
}

func writeExportFile(t testing.TB, dir, metricName string, chunkStartSec int64, series []synthSeries) string {
	t.Helper()
	doc := synthDoc(metricName, series)
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshaling synthetic export: %v", err)
	}
	path := filepath.Join(dir, exportFileName(metricName, chunkStartSec))
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
	return path
}

// writeSynthExport writes metrics split into chunks of chunkLenSec starting at
// each chunk start: a chunk holds the samples with start <= t < start+len.
func writeSynthExport(t testing.TB, metrics []synthMetric, chunkStartsSec []int64, chunkLenSec int64) string {
	t.Helper()
	dir := t.TempDir()
	for _, m := range metrics {
		for _, cs := range chunkStartsSec {
			lo := cs * 1000
			hi := (cs + chunkLenSec) * 1000
			var series []synthSeries
			for _, s := range m.Series {
				var samples []synthSample
				for _, smp := range s.Samples {
					if smp.T >= lo && smp.T < hi {
						samples = append(samples, smp)
					}
				}
				if len(samples) > 0 {
					series = append(series, synthSeries{Labels: s.Labels, Samples: samples})
				}
			}
			writeExportFile(t, dir, m.Name, cs, series)
		}
	}
	return dir
}

const synthChunkLenSec = 900

// synthT0Ms is a fixed epoch-aligned base time (divisible by 5 s).
var synthT0Ms = int64(1700000000000)

func samplesFrom(fn func(i int, sec float64) float64, stepSec int, count int) []synthSample {
	out := make([]synthSample, 0, count)
	for i := 0; i < count; i++ {
		sec := float64(i * stepSec)
		out = append(out, synthSample{T: synthT0Ms + int64(i*stepSec)*1000, V: fn(i, sec)})
	}
	return out
}

func engineLabels(pod, instance string, engine int) map[string]string {
	return map[string]string{
		"namespace":  "ns",
		"pod":        pod,
		"model_name": "m1",
		"engine":     strconv.Itoa(engine),
		"instance":   instance,
		"job":        "job1",
	}
}

// buildMainMetrics builds the synthetic metrics used by the query-parity
// tests: gauges, counters (with resets), histogram buckets, a 60 s
// kube-state-metrics gauge, flow-control gauges and hisparse regex metrics.
func buildMainMetrics() []synthMetric {
	// 1800 s, 5 s samples = 360 samples (i = 0..359, t = 0..1795 s).
	n5 := 360
	var out []synthMetric

	// KV cache gauge, 2 pods x 2 engines.
	var kv []synthSeries
	for pi, pod := range []string{"p1", "p2"} {
		for eng := 0; eng < 2; eng++ {
			inst := fmt.Sprintf("i%d", pi+1)
			base := 0.5 + 0.25*float64(pi)
			kv = append(kv, synthSeries{
				Labels: engineLabels(pod, inst, eng),
				Samples: samplesFrom(func(i int, sec float64) float64 {
					return base + 0.2*math.Sin(float64(pi+eng)+sec/90)
				}, 5, n5),
			})
		}
	}
	out = append(out, synthMetric{Name: "vllm:kv_cache_usage_perc", Series: kv})

	// Waiting gauge (crosses zero for comparison filters).
	var waiting []synthSeries
	for pi, pod := range []string{"p1", "p2"} {
		for eng := 0; eng < 2; eng++ {
			waiting = append(waiting, synthSeries{
				Labels: engineLabels(pod, fmt.Sprintf("i%d", pi+1), eng),
				Samples: samplesFrom(func(i int, sec float64) float64 {
					return math.Max(0, math.Sin(sec/45+float64(eng)))
				}, 5, n5),
			})
		}
	}
	out = append(out, synthMetric{Name: "vllm:num_requests_waiting", Series: waiting})

	// Prompt-token counter by source, with resets inside chunk 0 (i=120)
	// and at the chunk boundary (i=180).
	var ptBySource []synthSeries
	for pi, pod := range []string{"p1", "p2"} {
		for si, src := range []string{"s1", "s2"} {
			ls := engineLabels(pod, fmt.Sprintf("i%d", pi+1), si)
			ls["source"] = src
			ptBySource = append(ptBySource, synthSeries{
				Labels: ls,
				Samples: samplesFrom(func(i int, sec float64) float64 {
					switch {
					case i < 120:
						return float64(i * 3)
					case i < 180:
						return float64((i - 120) * 2)
					default:
						return float64((i - 180) * 4)
					}
				}, 5, n5),
			})
		}
	}
	out = append(out, synthMetric{Name: "vllm:prompt_tokens_by_source_total", Series: ptBySource})

	// Request prompt tokens sum/count counters for the ratio expression.
	var ptSum, ptCount []synthSeries
	for _, pod := range []string{"p1", "p2"} {
		ptSum = append(ptSum, synthSeries{
			Labels:  engineLabels(pod, "i1", 0),
			Samples: samplesFrom(func(i int, sec float64) float64 { return float64(i*10 + 100) }, 5, n5),
		})
		ptCount = append(ptCount, synthSeries{
			Labels:  engineLabels(pod, "i1", 0),
			Samples: samplesFrom(func(i int, sec float64) float64 { return float64(i + 1) }, 5, n5),
		})
	}
	out = append(out, synthMetric{Name: "vllm:request_prompt_tokens_sum", Series: ptSum})
	out = append(out, synthMetric{Name: "vllm:request_prompt_tokens_count", Series: ptCount})

	// Histogram buckets.
	var buckets []synthSeries
	for _, pod := range []string{"p1", "p2"} {
		for bi, le := range []string{"10", "50", "100", "+Inf"} {
			ls := engineLabels(pod, "i1", 0)
			ls["le"] = le
			buckets = append(buckets, synthSeries{
				Labels: ls,
				Samples: samplesFrom(func(i int, sec float64) float64 {
					return float64(i*(bi+1) + (bi+1)*5)
				}, 5, n5),
			})
		}
	}
	out = append(out, synthMetric{Name: "vllm:request_prompt_tokens_bucket", Series: buckets})

	// Flow-control queue gauges with target_model_name.
	var fc, fcFallback []synthSeries
	ls := map[string]string{"namespace": "ns", "job": "job2", "pod": "p1", "model_name": "m1", "target_model_name": "targetA"}
	fc = append(fc, synthSeries{
		Labels:  ls,
		Samples: samplesFrom(func(i int, sec float64) float64 { return float64(i % 7) }, 5, n5),
	})
	fcFallback = append(fcFallback, synthSeries{
		Labels:  map[string]string{"namespace": "ns", "job": "job2", "pod": "p2", "model_name": "m1"},
		Samples: samplesFrom(func(i int, sec float64) float64 { return float64(i % 5) }, 5, n5),
	})
	out = append(out, synthMetric{Name: "vllm:flow_control_queue_size", Series: fc})
	out = append(out, synthMetric{Name: "inference_extension_flow_control_queue_size", Series: fcFallback})

	// __name__ regex metrics.
	for _, name := range []string{"vllm:hisparse_alpha", "vllm:hisparse_beta"} {
		out = append(out, synthMetric{
			Name: name,
			Series: []synthSeries{{
				Labels:  map[string]string{"namespace": "ns", "pod": "p1", "job": "job1", "model_name": "m1"},
				Samples: samplesFrom(func(i int, sec float64) float64 { return float64(i) }, 5, n5),
			}},
		})
	}

	// kube-state-metrics gauge, 60 s scrape.
	var ksm []synthSeries
	for _, pod := range []string{"p1", "p2"} {
		var samples []synthSample
		for i := 0; i < 30; i++ {
			samples = append(samples, synthSample{T: synthT0Ms + int64(i*60)*1000, V: 1})
		}
		ksm = append(ksm, synthSeries{
			Labels:  map[string]string{"namespace": "ns", "pod": pod, "job": "ksm"},
			Samples: samples,
		})
	}
	out = append(out, synthMetric{Name: "kube_pod_info", Series: ksm})
	return out
}

func mainSynthChunks() []int64 {
	return []int64{synthT0Ms / 1000, synthT0Ms/1000 + synthChunkLenSec}
}

func buildMainSynthExport(t testing.TB) (string, []synthMetric) {
	t.Helper()
	metrics := buildMainMetrics()
	dir := writeSynthExport(t, metrics, mainSynthChunks(), synthChunkLenSec)
	return dir, metrics
}

// loadTestStorage loads the synthetic metrics into the upstream in-memory
// test TSDB for reference evaluation.
func loadTestStorage(t testing.TB, metrics []synthMetric) *teststorage.TestStorage {
	t.Helper()
	stor, err := teststorage.NewWithError()
	if err != nil {
		t.Fatalf("teststorage: %v", err)
	}
	t.Cleanup(func() { stor.Close() })
	app := stor.DB.Appender(context.Background())
	for _, m := range metrics {
		for _, s := range m.Series {
			lm := map[string]string{"__name__": m.Name}
			for k, v := range s.Labels {
				lm[k] = v
			}
			lset := labels.FromMap(lm)
			for _, smp := range s.Samples {
				if _, err := app.Append(0, lset, smp.T, smp.V); err != nil {
					t.Fatalf("appending %s %s at %d: %v", m.Name, lset.String(), smp.T, err)
				}
			}
		}
	}
	if err := app.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return stor
}

func newTestQueryState(t testing.TB, dir string, lookback, slice time.Duration) *queryState {
	t.Helper()
	src, err := openSource(dir)
	if err != nil {
		t.Fatalf("openSource: %v", err)
	}
	t.Cleanup(func() { src.Close() })
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatalf("buildIndex: %v", err)
	}
	store := newExportStore(src, idx, 64, lookback)
	return newQueryState(store, lookback, slice)
}

func referenceEngine(lookback time.Duration) *promql.Engine {
	return promql.NewEngine(promql.EngineOpts{
		Logger:                   newNopLogger(),
		MaxSamples:               50000000,
		Timeout:                  2 * time.Minute,
		LookbackDelta:            lookback,
		NoStepSubqueryIntervalFn: func(int64) int64 { return int64(time.Minute / time.Millisecond) },
		EnableAtModifier:         true,
		EnableNegativeOffset:     true,
	})
}

// canonicalSeries is a JSON-free comparable form of a query result.
type canonicalSample struct {
	T   int64
	F   float64
	NaN bool
}

type canonicalSeries struct {
	Labels  string
	Samples []canonicalSample
}

func canonicalMatrix(mat promql.Matrix) map[string][]canonicalSample {
	out := map[string][]canonicalSample{}
	for i := range mat {
		key := mat[i].Metric.String()
		cs := make([]canonicalSample, 0, len(mat[i].Floats))
		for _, p := range mat[i].Floats {
			cs = append(cs, canonicalSample{T: p.T, F: p.F, NaN: math.IsNaN(p.F)})
		}
		out[key] = cs
	}
	return out
}

func sameFloat(a, b canonicalSample) bool {
	if a.NaN || b.NaN {
		return a.NaN && b.NaN
	}
	return math.Float64bits(a.F) == math.Float64bits(b.F)
}

func compareMatrices(t *testing.T, expr string, got, want map[string][]canonicalSample) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s: got %d series, want %d", expr, len(got), len(want))
	}
	for k, w := range want {
		g, ok := got[k]
		if !ok {
			t.Errorf("%s: missing series %s", expr, k)
			continue
		}
		if len(g) != len(w) {
			t.Errorf("%s: series %s: got %d samples, want %d", expr, k, len(g), len(w))
			continue
		}
		for i := range w {
			if g[i].T != w[i].T || !sameFloat(g[i], w[i]) {
				t.Errorf("%s: series %s sample %d: got (%d, %v), want (%d, %v)", expr, k, i, g[i].T, g[i].F, w[i].T, w[i].F)
				break
			}
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s: unexpected series %s", expr, k)
		}
	}
}
