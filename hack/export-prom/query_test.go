package main

import (
	"bytes"
	"context"
	"math"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/storage"
)

// TestQueryParityWithTestStorage covers the expression classes CP sends (plus
// the ones the task enumerates): rate/increase over [1m] and [5m],
// histogram_quantile over _bucket, sum/avg/max/count by, max/min/avg_over_time,
// label_replace, and on / or / unless, group_left, or with label_replace,
// __name__=~ regex selectors, comparison filters, ratios, and plain selectors
// read through the lookback. export-prom's answers must equal the upstream
// engine over teststorage loaded with the same samples.
func TestQueryParityWithTestStorage(t *testing.T) {
	dir, metrics := buildMainSynthExport(t)
	stor := loadTestStorage(t, metrics)
	ref := referenceEngine(240 * time.Second)

	ctx := context.Background()
	start := time.UnixMilli(synthT0Ms + 300_000) // 5 min in, so [5m] windows have data
	end := time.UnixMilli(synthT0Ms + 1740_000)
	step := 15 * time.Second

	expressions := []string{
		// rate / increase over [1m] and [5m]
		`sum by (pod) (rate(vllm:prompt_tokens_by_source_total[1m]))`,
		`sum by (pod) (rate(vllm:prompt_tokens_by_source_total[5m]))`,
		`sum by (pod) (increase(vllm:prompt_tokens_by_source_total[1m]))`,
		`sum by (pod) (increase(vllm:prompt_tokens_by_source_total[5m]))`,
		// histogram_quantile over _bucket
		`histogram_quantile(0.95, sum by (le, pod) (rate(vllm:request_prompt_tokens_bucket[5m])))`,
		// aggregations
		`avg by (model_name, instance, pod) (max by (model_name, instance, pod, engine) (max_over_time(vllm:kv_cache_usage_perc[1m])))`,
		`sum by (pod, source) (vllm:prompt_tokens_by_source_total)`,
		`max by (pod) (vllm:kv_cache_usage_perc)`,
		`count by (pod) (vllm:kv_cache_usage_perc)`,
		// over_time functions
		`max_over_time(vllm:kv_cache_usage_perc[1m])`,
		`min_over_time(vllm:kv_cache_usage_perc[1m])`,
		`avg_over_time(vllm:kv_cache_usage_perc[5m])`,
		`max by (pod) (max_over_time(vllm:num_requests_waiting[1m]))`,
		// label_replace
		`label_replace(vllm:kv_cache_usage_perc, "target_model_name", "$1", "model_name", "(.*)")`,
		// and on / or / unless
		`vllm:kv_cache_usage_perc and on (namespace, pod) vllm:num_requests_waiting`,
		`vllm:kv_cache_usage_perc or on (namespace, pod) vllm:num_requests_waiting`,
		`vllm:kv_cache_usage_perc unless on (namespace, pod) vllm:num_requests_waiting`,
		// group_left
		`vllm:num_requests_waiting * on (namespace, pod, engine) group_left(model_name) vllm:kv_cache_usage_perc`,
		// or with label_replace
		`label_replace(vllm:flow_control_queue_size, "target_model_name", "$1", "model_name", "(.*)") or vllm:flow_control_queue_size`,
		`label_replace(vllm:flow_control_queue_size, "target_model_name", "targetX", "model_name", "(.*)") or inference_extension_flow_control_queue_size`,
		// __name__ regex selectors
		`{__name__=~"vllm:hisparse_.+"}`,
		`sum by (pod) ({__name__=~"vllm:hisparse_.+"})`,
		`count({__name__=~"vllm:hisparse_.+", namespace="ns"})`,
		// comparison filters
		`vllm:num_requests_waiting > 0`,
		`vllm:kv_cache_usage_perc <= 0.5`,
		`vllm:kv_cache_usage_perc > 0.25`,
		// arithmetic ratios
		`sum by (pod) (rate(vllm:request_prompt_tokens_sum[5m])) / sum by (pod) (rate(vllm:request_prompt_tokens_count[5m]))`,
		// plain selectors read through the lookback (60 s kube-state-metrics scrape)
		`count by (pod) (kube_pod_info)`,
		`max by (pod) (max_over_time(kube_pod_info[1m]))`,
	}

	for _, slice := range []time.Duration{0, 10 * time.Minute} {
		qs := newTestQueryState(t, dir, 240*time.Second, slice)
		for _, expr := range expressions {
			refQ, err := ref.NewRangeQuery(ctx, stor, nil, expr, start, end, step)
			if err != nil {
				t.Fatalf("reference parse %s: %v", expr, err)
			}
			refRes := refQ.Exec(ctx)
			if refRes.Err != nil {
				t.Fatalf("reference exec %s: %v", expr, refRes.Err)
			}
			refMat, ok := refRes.Value.(promql.Matrix)
			if !ok {
				t.Fatalf("reference %s returned %s", expr, refRes.Value.Type())
			}
			got, _, closeGot, err := qs.evalRange(ctx, expr, start, end, step, promql.NewPrometheusQueryOpts(false, 0))
			if err != nil {
				t.Errorf("slice=%s %s: export-prom error: %v", slice, expr, err)
				continue
			}
			gotCanon := canonicalMatrix(got)
			if closeGot != nil {
				closeGot()
			}
			compareMatrices(t, expr, gotCanon, canonicalMatrix(refMat))
		}
	}
}

// TestInstantQueryParity checks instant queries through export-prom match the
// reference engine over teststorage.
func TestInstantQueryParity(t *testing.T) {
	dir, metrics := buildMainSynthExport(t)
	stor := loadTestStorage(t, metrics)
	ref := referenceEngine(240 * time.Second)
	qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	ctx := context.Background()
	ts := time.UnixMilli(synthT0Ms + 615_000)

	expressions := []string{
		`vllm:kv_cache_usage_perc`,
		`sum by (pod) (rate(vllm:prompt_tokens_by_source_total[5m]))`,
		`histogram_quantile(0.9, sum by (le) (rate(vllm:request_prompt_tokens_bucket[5m])))`,
		`max_over_time(vllm:kv_cache_usage_perc[1m])`,
		`count by (pod) (kube_pod_info)`,
		`{__name__=~"vllm:hisparse_.+"}`,
		`vllm:num_requests_waiting > 0`,
	}
	for _, expr := range expressions {
		refQ, err := ref.NewInstantQuery(ctx, stor, nil, expr, ts)
		if err != nil {
			t.Fatalf("reference parse %s: %v", expr, err)
		}
		refRes := refQ.Exec(ctx)
		if refRes.Err != nil {
			t.Fatalf("reference exec %s: %v", expr, refRes.Err)
		}
		refVec, ok := refRes.Value.(promql.Vector)
		if !ok {
			t.Fatalf("reference %s returned %s", expr, refRes.Value.Type())
		}
		got, _, closeGot, err := qs.evalInstant(ctx, expr, ts, promql.NewPrometheusQueryOpts(false, 0))
		if err != nil {
			t.Errorf("%s: export-prom error: %v", expr, err)
			continue
		}
		gotVec, ok := got.(promql.Vector)
		if !ok {
			if closeGot != nil {
				closeGot()
			}
			t.Errorf("%s: export-prom returned %s", expr, got.Type())
			continue
		}
		gotMap := map[string]canonicalSample{}
		for _, s := range gotVec {
			gotMap[s.Metric.String()] = canonicalSample{T: s.T, F: s.F, NaN: math.IsNaN(s.F)}
		}
		if closeGot != nil {
			closeGot()
		}
		wantMap := map[string]canonicalSample{}
		for _, s := range refVec {
			wantMap[s.Metric.String()] = canonicalSample{T: s.T, F: s.F, NaN: math.IsNaN(s.F)}
		}
		if len(gotMap) != len(wantMap) {
			t.Errorf("%s: got %d samples, want %d", expr, len(gotMap), len(wantMap))
			continue
		}
		for k, w := range wantMap {
			g, ok := gotMap[k]
			if !ok {
				t.Errorf("%s: missing %s", expr, k)
				continue
			}
			if g.T != w.T || !sameFloat(g, w) {
				t.Errorf("%s: %s: got (%d,%v), want (%d,%v)", expr, k, g.T, g.F, w.T, w.F)
			}
		}
	}
}

// TestChunkEdgeDuplicatesDropped checks that a sample present in both
// adjacent chunks is merged once, with the later chunk's value (converter
// dict semantics), and that query results match teststorage over the deduped
// samples.
func TestChunkEdgeDuplicatesDropped(t *testing.T) {
	dir := t.TempDir()
	startSec := synthT0Ms / 1000
	ls := map[string]string{"pod": "p1", "namespace": "ns", "job": "job1"}
	mk := func(fromI, toI int, edgeValue float64) []synthSample {
		var out []synthSample
		for i := fromI; i <= toI; i++ {
			v := float64(i)
			if i == 180 {
				v = edgeValue
			}
			out = append(out, synthSample{T: synthT0Ms + int64(i*5)*1000, V: v})
		}
		return out
	}
	writeExportFile(t, dir, "dup_gauge", startSec, []synthSeries{{Labels: ls, Samples: mk(0, 180, 5)}})
	writeExportFile(t, dir, "dup_gauge", startSec+900, []synthSeries{{Labels: ls, Samples: mk(180, 360, 6)}})

	src, err := openSource(dir)
	if err != nil {
		t.Fatalf("openSource: %v", err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, nil)
	if err != nil {
		t.Fatalf("buildIndex: %v", err)
	}
	store := newExportStore(src, idx, 64, 240*time.Second)
	q, err := store.Querier(synthT0Ms, synthT0Ms+1_800_000)
	if err != nil {
		t.Fatalf("Querier: %v", err)
	}
	m, err := labels.NewMatcher(labels.MatchEqual, "__name__", "dup_gauge")
	if err != nil {
		t.Fatalf("matcher: %v", err)
	}
	ss := q.Select(context.Background(), true, &storage.SelectHints{Start: synthT0Ms, End: synthT0Ms + 1_800_000, Step: 5000}, m)
	seriesCount := 0
	for ss.Next() {
		seriesCount++
		it := ss.At().Iterator(nil)
		var ts []int64
		var edgeVal float64
		edgeCount := 0
		for it.Next() != 0 {
			tv, v := it.At()
			ts = append(ts, tv)
			if tv == synthT0Ms+int64(180*5)*1000 {
				edgeCount++
				edgeVal = v
			}
		}
		if len(ts) != 361 {
			t.Errorf("merged sample count = %d, want 361 (duplicate dropped)", len(ts))
		}
		if edgeCount != 1 {
			t.Errorf("edge timestamp appears %d times, want 1", edgeCount)
		}
		if edgeVal != 6 {
			t.Errorf("edge value = %v, want 6 (later chunk wins)", edgeVal)
		}
		for i := 1; i < len(ts); i++ {
			if ts[i] <= ts[i-1] {
				t.Errorf("timestamps not strictly increasing at %d", i)
				break
			}
		}
	}
	if seriesCount != 1 || ss.Err() != nil {
		t.Errorf("series count = %d, err = %v", seriesCount, ss.Err())
	}

	// Parity with teststorage over the deduped samples.
	deduped := mk(0, 179, 0)
	deduped = append(deduped, mk(180, 360, 6)...)
	stor := loadTestStorage(t, []synthMetric{{Name: "dup_gauge", Series: []synthSeries{{Labels: ls, Samples: deduped}}}})
	qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	ref := referenceEngine(240 * time.Second)
	ctx := context.Background()
	start := time.UnixMilli(synthT0Ms + 300_000)
	end := time.UnixMilli(synthT0Ms + 1740_000)
	for _, expr := range []string{`dup_gauge`, `max_over_time(dup_gauge[1m])`, `rate(dup_gauge[5m])`} {
		refQ, err := ref.NewRangeQuery(ctx, stor, nil, expr, start, end, 15*time.Second)
		if err != nil {
			t.Fatalf("ref parse: %v", err)
		}
		refRes := refQ.Exec(ctx)
		got, _, closeGot, err := qs.evalRange(ctx, expr, start, end, 15*time.Second, nil)
		if err != nil {
			t.Fatalf("%s: %v", expr, err)
		}
		gotCanon := canonicalMatrix(got)
		if closeGot != nil {
			closeGot()
		}
		compareMatrices(t, expr, gotCanon, canonicalMatrix(refRes.Value.(promql.Matrix)))
	}
}

// TestWithinFileDuplicateTimestamp checks that a duplicate timestamp inside
// one file keeps the later occurrence (converter dict semantics).
func TestWithinFileDuplicateTimestamp(t *testing.T) {
	dir := t.TempDir()
	startSec := synthT0Ms / 1000
	ls := map[string]string{"pod": "p1"}
	samples := []synthSample{
		{T: synthT0Ms, V: 1.5},
		{T: synthT0Ms + 5000, V: 2.5}, // duplicate timestamp
		{T: synthT0Ms + 5000, V: 3.5},
		{T: synthT0Ms + 10000, V: 4.5},
	}
	writeExportFile(t, dir, "dupin_gauge", startSec, []synthSeries{{Labels: ls, Samples: samples}})
	src, err := openSource(dir)
	if err != nil {
		t.Fatalf("openSource: %v", err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, nil)
	if err != nil {
		t.Fatalf("buildIndex: %v", err)
	}
	store := newExportStore(src, idx, 64, time.Minute)
	q, _ := store.Querier(synthT0Ms, synthT0Ms+60_000)
	m, _ := labels.NewMatcher(labels.MatchEqual, "__name__", "dupin_gauge")
	ss := q.Select(context.Background(), true, &storage.SelectHints{Start: synthT0Ms, End: synthT0Ms + 60_000, Step: 5000}, m)
	count := 0
	for ss.Next() {
		it := ss.At().Iterator(nil)
		for it.Next() != 0 {
			tv, v := it.At()
			count++
			if tv == synthT0Ms+5000 && v != 3.5 {
				t.Errorf("duplicate timestamp value = %v, want 3.5 (later occurrence)", v)
			}
		}
	}
	if count != 3 {
		t.Errorf("sample count = %d, want 3", count)
	}
}

// TestCounterResetInsideAndAcrossChunks checks rate/increase handle a reset
// inside a chunk and a reset across a chunk boundary exactly as teststorage.
func TestCounterResetInsideAndAcrossChunks(t *testing.T) {
	dir, metrics := buildMainSynthExport(t)
	stor := loadTestStorage(t, metrics)
	qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	ref := referenceEngine(240 * time.Second)
	ctx := context.Background()
	start := time.UnixMilli(synthT0Ms + 60_000)
	end := time.UnixMilli(synthT0Ms + 1740_000)
	for _, expr := range []string{
		`sum(rate(vllm:prompt_tokens_by_source_total[1m]))`,
		`sum(rate(vllm:prompt_tokens_by_source_total[5m]))`,
		`sum(increase(vllm:prompt_tokens_by_source_total[5m]))`,
	} {
		refQ, err := ref.NewRangeQuery(ctx, stor, nil, expr, start, end, 15*time.Second)
		if err != nil {
			t.Fatalf("ref: %v", err)
		}
		refRes := refQ.Exec(ctx)
		if refRes.Err != nil {
			t.Fatalf("ref exec: %v", refRes.Err)
		}
		got, _, closeGot, err := qs.evalRange(ctx, expr, start, end, 15*time.Second, nil)
		if err != nil {
			t.Fatalf("export-prom: %v", err)
		}
		gotCanon := canonicalMatrix(got)
		if closeGot != nil {
			closeGot()
		}
		compareMatrices(t, expr, gotCanon, canonicalMatrix(refRes.Value.(promql.Matrix)))
	}
}

// TestSlicedEqualsUnslicedByteForByte evaluates a range longer than three
// slices with a step that does not divide the slice, including a series
// present only in some slices and a series with a gap, and compares the
// encoded JSON byte for byte.
func TestSlicedEqualsUnslicedByteForByte(t *testing.T) {
	startSec := synthT0Ms / 1000
	chunkLen := int64(900)
	// 3.5 h = 12600 s = 14 chunks.
	var starts []int64
	for cs := startSec; cs < startSec+12600; cs += chunkLen {
		starts = append(starts, cs)
	}
	total5 := 12600 / 5 // 2520 samples (i=0..2519), t=0..12595 s
	var counter []synthSample
	for i := 0; i < total5; i++ {
		counter = append(counter, synthSample{T: synthT0Ms + int64(i*5)*1000, V: float64(i * 3)})
	}
	var gA []synthSample
	for i := 0; i < total5; i++ {
		sec := i * 5
		if sec >= 5000 && sec < 5600 {
			continue // a gap in one series
		}
		gA = append(gA, synthSample{T: synthT0Ms + int64(sec)*1000, V: float64((i % 17) + 1)})
	}
	var gB []synthSample
	for i := 0; i < 12600/5/3; i++ { // only the first ~1.17 h
		gB = append(gB, synthSample{T: synthT0Ms + int64(i*5)*1000, V: float64((i % 11) + 2)})
	}
	var gC []synthSample
	for i := 12600/5 - 720; i < total5; i++ { // only the last 1 h
		gC = append(gC, synthSample{T: synthT0Ms + int64(i*5)*1000, V: float64((i % 13) + 3)})
	}
	metrics := []synthMetric{
		{Name: "slice_counter_total", Series: []synthSeries{{Labels: map[string]string{"pod": "a"}, Samples: counter}}},
		{Name: "slice_gauge", Series: []synthSeries{
			{Labels: map[string]string{"pod": "a"}, Samples: gA},
			{Labels: map[string]string{"pod": "b"}, Samples: gB},
			{Labels: map[string]string{"pod": "c"}, Samples: gC},
		}},
	}
	dir := writeSynthExport(t, metrics, starts, chunkLen)

	ctx := context.Background()
	start := time.UnixMilli(synthT0Ms + 300_000)
	end := time.UnixMilli(synthT0Ms + 12_300_000)
	step := 17 * time.Second
	queries := []string{
		`sum by (pod) (rate(slice_counter_total[5m]))`,
		`max_over_time(slice_gauge[1m])`,
		`slice_gauge`,
		`slice_gauge > 2`,
		`sum by (pod) (increase(slice_counter_total[5m]))`,
	}
	unsliced := newTestQueryState(t, dir, 240*time.Second, 0)
	sliced := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	for _, query := range queries {
		m0, w0, closeM0, err := unsliced.evalRange(ctx, query, start, end, step, nil)
		if err != nil {
			t.Fatalf("unsliced %s: %v", query, err)
		}
		m1, w1, closeM1, err := sliced.evalRange(ctx, query, start, end, step, nil)
		if err != nil {
			t.Fatalf("sliced %s: %v", query, err)
		}
		var b0, b1 bytes.Buffer
		if err := encodeSuccess(&b0, m0, w0, query); err != nil {
			t.Fatalf("encode unsliced: %v", err)
		}
		if err := encodeSuccess(&b1, m1, w1, query); err != nil {
			t.Fatalf("encode sliced: %v", err)
		}
		if closeM0 != nil {
			closeM0()
		}
		if closeM1 != nil {
			closeM1()
		}
		if !bytes.Equal(b0.Bytes(), b1.Bytes()) {
			t.Errorf("%s: sliced and unsliced encoded JSON differ (unsliced %d bytes, sliced %d bytes)", query, b0.Len(), b1.Len())
		}
	}
}
