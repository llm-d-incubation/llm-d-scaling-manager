package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/prometheus/promql/parser"
)

func TestExprUsesStartOrEnd(t *testing.T) {
	cases := []struct {
		q    string
		want bool
	}{
		{"vllm:kv_cache_usage_perc @ start()", true},
		{"vllm:kv_cache_usage_perc @ end()", true},
		{"rate(vllm:prompt_tokens_by_source_total[5m] @ start())", true},
		{"vllm:kv_cache_usage_perc", false},
		{"vllm:kv_cache_usage_perc @ 1700000000", false},
	}
	for _, tc := range cases {
		expr, err := parser.ParseExpr(tc.q)
		if err != nil {
			t.Fatalf("ParseExpr(%q): %v", tc.q, err)
		}
		if got := exprUsesStartOrEnd(expr); got != tc.want {
			t.Errorf("exprUsesStartOrEnd(%q) = %v, want %v", tc.q, got, tc.want)
		}
	}
}

func TestAtStartEndNotSliced(t *testing.T) {
	dir, _ := buildMainSynthExport(t)
	sliced := newTestQueryState(t, dir, 240*time.Second, 600*time.Second)
	unsliced := newTestQueryState(t, dir, 240*time.Second, 0)
	ctx := context.Background()
	start := time.UnixMilli(synthT0Ms + 300_000)
	end := time.UnixMilli(synthT0Ms + 1500_000)
	step := 60 * time.Second
	for _, q := range []string{
		"timestamp(vllm:kv_cache_usage_perc @ start())",
		"timestamp(vllm:kv_cache_usage_perc @ end())",
	} {
		encode := func(qs *queryState) []byte {
			mat, warnings, closeMat, err := qs.evalRange(ctx, q, start, end, step, nil)
			if err != nil {
				t.Fatalf("%s: %v", q, err)
			}
			var buf bytes.Buffer
			if err := encodeSuccess(&buf, mat, warnings, q); err != nil {
				t.Fatalf("encode: %v", err)
			}
			if closeMat != nil {
				closeMat()
			}
			return buf.Bytes()
		}
		gotSliced := encode(sliced)
		want := encode(unsliced)
		if !bytes.Equal(gotSliced, want) {
			t.Errorf("%s: sliced answer differs from unsliced:\nsliced:   %s\nunsliced: %s", q, gotSliced, want)
		}
	}
}

func TestAbsentMetricWarning(t *testing.T) {
	dir, _ := buildMainSynthExport(t)
	srv, _ := newTestAPI(t, dir, "")
	form := url.Values{
		"query": {"nonexistent_metric_total"},
		"time":  {"1700000615"},
	}
	rr := doRequest(srv, http.MethodGet, "/api/v1/query", form)
	if rr.Code != 200 {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	resp := decodeResponse(t, rr)
	warnings, ok := resp["warnings"].([]any)
	if !ok || len(warnings) != 1 {
		t.Fatalf("warnings = %v, want one warning for an absent metric", resp["warnings"])
	}
	if msg, _ := warnings[0].(string); !strings.Contains(msg, "selector matches no indexed metric: nonexistent_metric_total") {
		t.Errorf("warning = %q, want absent-metric message", msg)
	}

	// A regex selector matching nothing gets its own warning.
	form = url.Values{
		"query": {`{__name__=~"hisparse_missing_.+"}`},
		"time":  {"1700000615"},
	}
	rr = doRequest(srv, http.MethodGet, "/api/v1/query", form)
	resp = decodeResponse(t, rr)
	warnings, _ = resp["warnings"].([]any)
	if len(warnings) != 1 {
		t.Fatalf("warnings = %v, want one warning for the absent regex selector", resp["warnings"])
	}
	if msg, _ := warnings[0].(string); !strings.Contains(msg, `__name__=~"hisparse_missing_.+"`) {
		t.Errorf("warning = %q, want the regex selector named", msg)
	}

	// An indexed metric gets no absent-metric warning.
	form = url.Values{
		"query": {"vllm:kv_cache_usage_perc"},
		"time":  {"1700000615"},
	}
	rr = doRequest(srv, http.MethodGet, "/api/v1/query", form)
	resp = decodeResponse(t, rr)
	if w, ok := resp["warnings"]; ok {
		if list, _ := w.([]any); len(list) > 0 {
			t.Errorf("present metric warnings = %v, want none", list)
		}
	}
}

func TestBannerListsEndpointsAndCounts(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	writeExportFile(t, dir, "ban_gauge", startSec, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms, V: 1}, {T: synthT0Ms + 5000, V: 2}},
	}})
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	idx.banner(&buf)
	out := buf.String()
	for _, want := range []string{
		"export-prom: endpoints: /api/v1/query, /api/v1/query_range",
		"export-prom: export: 1 metrics, 1 files, 1 chunks, 1 series, 2 samples; coverage 2023-11-14T22:13:20Z .. 2023-11-14T22:13:25Z",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("banner missing %q:\n%s", want, out)
		}
	}
}

func TestSelfCheckChecksEveryGroupFirstAndLastChunk(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	// Two metric groups, each spanning two chunks with distinct measured
	// extents; no counter/bucket, so stored-value and group checks run.
	writeExportFile(t, dir, "group_a", startSec, []synthSeries{{
		Labels: map[string]string{"pod": "p1"},
		Samples: []synthSample{
			{T: synthT0Ms, V: 1},
			{T: synthT0Ms + 5000, V: 2},
			{T: synthT0Ms + 10_000, V: 3},
		},
	}})
	writeExportFile(t, dir, "group_a", startSec+900, []synthSeries{{
		Labels: map[string]string{"pod": "p1"},
		Samples: []synthSample{
			{T: synthT0Ms + 900_000, V: 4},
			{T: synthT0Ms + 905_000, V: 5},
		},
	}})
	writeExportFile(t, dir, "group_b", startSec, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms + 1000, V: 10}, {T: synthT0Ms + 6000, V: 11}},
	}})
	writeExportFile(t, dir, "group_b", startSec+900, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms + 901_000, V: 12}, {T: synthT0Ms + 906_000, V: 13}},
	}})
	qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	var buf bytes.Buffer
	if err := runSelfCheck(context.Background(), qs, &buf); err != nil {
		t.Fatalf("runSelfCheck: %v\n%s", err, buf.String())
	}
	if !strings.Contains(buf.String(), "stored-value check ok for 2 metric groups (first and last chunks)") {
		t.Errorf("self-check output = %q, want the per-group check line", buf.String())
	}
}

func TestSelfCheckAcceptsLaterWinsConflict(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	writeExportFile(t, dir, "edge_gauge", startSec, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms + 900_000, V: 999}},
	}})
	writeExportFile(t, dir, "edge_gauge", startSec+900, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms + 900_000, V: 7}},
	}})
	qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	var buf bytes.Buffer
	if err := runSelfCheck(context.Background(), qs, &buf); err != nil {
		t.Fatalf("runSelfCheck refused a later-wins conflict export: %v\n%s", err, buf.String())
	}
}
