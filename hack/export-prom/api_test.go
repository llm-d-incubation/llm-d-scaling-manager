package main

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
)

func newTestAPI(t testing.TB, dir, logPath string) (*apiServer, *bytes.Buffer) {
	t.Helper()
	qs := newTestQueryState(t, dir, 240*time.Second, 10*time.Minute)
	var qlog *queryRequestLogger
	if logPath != "" {
		l, err := openQueryLogger(logPath)
		if err != nil {
			t.Fatalf("openQueryLogger: %v", err)
		}
		t.Cleanup(func() { l.Close() })
		qlog = l
	}
	srv := newAPIServer(qs, qlog, newMissingTracker())
	var stderr bytes.Buffer
	srv.stderr = &stderr
	srv.now = func() time.Time { return time.UnixMilli(synthT0Ms + 615_000) }
	return srv, &stderr
}

func doRequest(srv *apiServer, method, path string, form url.Values) *httptest.ResponseRecorder {
	var req *http.Request
	if method == http.MethodPost {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
		req.URL.RawQuery = form.Encode()
	}
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	return rr
}

func decodeResponse(t testing.TB, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("response not JSON: %v\nbody: %s", err, rr.Body.String())
	}
	return out
}

func TestHTTPQueryRangeAndQuery(t *testing.T) {
	dir, _ := buildMainSynthExport(t)
	srv, _ := newTestAPI(t, dir, "")

	rangeForm := url.Values{
		"query": {"sum by (pod) (rate(vllm:prompt_tokens_by_source_total[5m]))"},
		"start": {"1700000300"},
		"end":   {"1700000600"},
		"step":  {"15"},
	}
	post := doRequest(srv, http.MethodPost, "/api/v1/query_range", rangeForm)
	if post.Code != 200 {
		t.Fatalf("POST query_range status = %d, body %s", post.Code, post.Body.String())
	}
	if ct := post.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	resp := decodeResponse(t, post)
	if resp["status"] != "success" {
		t.Fatalf("status = %v", resp["status"])
	}
	data := resp["data"].(map[string]any)
	if data["resultType"] != "matrix" {
		t.Errorf("resultType = %v, want matrix", data["resultType"])
	}
	result := data["result"].([]any)
	if len(result) == 0 {
		t.Fatal("empty result for known metric")
	}
	first := result[0].(map[string]any)
	if _, ok := first["metric"].(map[string]any); !ok {
		t.Errorf("series has no metric object: %v", first)
	}
	vals, ok := first["values"].([]any)
	if !ok || len(vals) == 0 {
		t.Errorf("series has no values: %v", first)
	} else {
		smp := vals[0].([]any)
		if len(smp) != 2 {
			t.Errorf("sample = %v, want [ts, value]", smp)
		}
		if _, ok := smp[1].(string); !ok {
			t.Errorf("value = %v, want a string", smp[1])
		}
	}

	get := doRequest(srv, http.MethodGet, "/api/v1/query_range", rangeForm)
	if get.Code != 200 {
		t.Fatalf("GET query_range status = %d", get.Code)
	}
	if !bytes.Equal(get.Body.Bytes(), post.Body.Bytes()) {
		t.Errorf("GET and POST query_range bodies differ")
	}

	instForm := url.Values{"query": {"vllm:kv_cache_usage_perc"}, "time": {"1700000615"}}
	inst := doRequest(srv, http.MethodPost, "/api/v1/query", instForm)
	if inst.Code != 200 {
		t.Fatalf("instant query status = %d, body %s", inst.Code, inst.Body.String())
	}
	iresp := decodeResponse(t, inst)
	idata := iresp["data"].(map[string]any)
	if idata["resultType"] != "vector" {
		t.Errorf("instant resultType = %v, want vector", idata["resultType"])
	}
	iv := idata["result"].([]any)
	if len(iv) == 0 {
		t.Fatal("instant query returned no series")
	}
	iv0 := iv[0].(map[string]any)
	smp, ok := iv0["value"].([]any)
	if !ok || len(smp) != 2 {
		t.Errorf("instant sample = %v, want [ts, value]", iv0["value"])
	}

	// A query without time is evaluated at the server's now (fixed in test).
	noTimeForm := url.Values{"query": {"vllm:kv_cache_usage_perc"}}
	noTime := doRequest(srv, http.MethodGet, "/api/v1/query", noTimeForm)
	withTime := doRequest(srv, http.MethodGet, "/api/v1/query", instForm)
	if !bytes.Equal(noTime.Body.Bytes(), withTime.Body.Bytes()) {
		t.Errorf("instant query without time does not equal query at server now")
	}
}

func TestHTTPParameterErrors(t *testing.T) {
	dir, _ := buildMainSynthExport(t)
	srv, _ := newTestAPI(t, dir, "")
	base := func() url.Values {
		return url.Values{"query": {"up"}, "start": {"1700000300"}, "end": {"1700000600"}, "step": {"15"}}
	}
	cases := []struct {
		name     string
		path     string
		form     url.Values
		wantCode int
		wantType string
		wantSub  string
	}{
		{"missing start", "/api/v1/query_range", func() url.Values { f := base(); f.Del("start"); return f }(), 400, "bad_data", `invalid parameter "start"`},
		{"missing end", "/api/v1/query_range", func() url.Values { f := base(); f.Del("end"); return f }(), 400, "bad_data", `invalid parameter "end"`},
		{"missing step", "/api/v1/query_range", func() url.Values { f := base(); f.Del("step"); return f }(), 400, "bad_data", `invalid parameter "step"`},
		{"end before start", "/api/v1/query_range", func() url.Values {
			f := base()
			f.Set("start", "1700000600")
			f.Set("end", "1700000300")
			return f
		}(), 400, "bad_data", "end timestamp must not be before start time"},
		{"zero step", "/api/v1/query_range", func() url.Values { f := base(); f.Set("step", "0"); return f }(), 400, "bad_data", "zero or negative query resolution step widths"},
		{"negative step", "/api/v1/query_range", func() url.Values { f := base(); f.Set("step", "-15"); return f }(), 400, "bad_data", "zero or negative query resolution step widths"},
		{"unparseable step", "/api/v1/query_range", func() url.Values { f := base(); f.Set("step", "-15s"); return f }(), 400, "bad_data", `invalid parameter "step"`},
		{"too many points", "/api/v1/query_range", func() url.Values {
			f := base()
			f.Set("start", "0")
			f.Set("end", "20000")
			f.Set("step", "1")
			return f
		}(), 400, "bad_data", "11,000"},
		{"bad query", "/api/v1/query_range", func() url.Values { f := base(); f.Set("query", "sum("); return f }(), 400, "bad_data", `invalid parameter "query"`},
		{"bad timeout", "/api/v1/query_range", func() url.Values { f := base(); f.Set("timeout", "abc"); return f }(), 400, "bad_data", `invalid parameter "timeout"`},
		{"bad lookback delta", "/api/v1/query_range", func() url.Values { f := base(); f.Set("lookback_delta", "abc"); return f }(), 400, "bad_data", "lookback delta"},
		{"bad instant time", "/api/v1/query", url.Values{"query": {"up"}, "time": {"not-a-time"}}, 400, "bad_data", `invalid parameter "time"`},
		{"bad instant query", "/api/v1/query", url.Values{"query": {"sum("}}, 400, "bad_data", `invalid parameter "query"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := doRequest(srv, http.MethodPost, tc.path, tc.form)
			if rr.Code != tc.wantCode {
				t.Errorf("status = %d, want %d (body %s)", rr.Code, tc.wantCode, rr.Body.String())
			}
			resp := decodeResponse(t, rr)
			if resp["status"] != "error" {
				t.Errorf("status = %v, want error", resp["status"])
			}
			if resp["errorType"] != tc.wantType {
				t.Errorf("errorType = %v, want %v", resp["errorType"], tc.wantType)
			}
			msg, _ := resp["error"].(string)
			if !strings.Contains(msg, tc.wantSub) {
				t.Errorf("error = %q, want substring %q", msg, tc.wantSub)
			}
			if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
		})
	}
}

func TestHTTPNotFoundAndMethod(t *testing.T) {
	dir, _ := buildMainSynthExport(t)
	srv, stderr := newTestAPI(t, dir, "")
	rr := doRequest(srv, http.MethodGet, "/some/other/path", nil)
	if rr.Code != 404 {
		t.Errorf("404 path status = %d, want 404", rr.Code)
	}
	resp := decodeResponse(t, rr)
	if resp["status"] != "error" || resp["errorType"] != "not_found" {
		t.Errorf("404 body = %v, want error/not_found", resp)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("404 Content-Type = %q, want application/json", ct)
	}
	if !strings.Contains(stderr.String(), "404 GET /some/other/path") {
		t.Errorf("stderr = %q, want the path logged", stderr.String())
	}

	rr = doRequest(srv, http.MethodPut, "/api/v1/query", url.Values{"query": {"up"}})
	if rr.Code != 405 {
		t.Errorf("PUT status = %d, want 405", rr.Code)
	}
}

func TestStartupRefusesMalformedFile(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	writeExportFile(t, dir, "bad_metric", startSec, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms, V: 1}},
	}})
	badFile := exportFileName("bad_metric", startSec+900)
	writeRawMember(t, dir, badFile,
		[]byte(`{"status":"error","error":"boom","data":{"resultType":"matrix","result":[]}}`))

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStderr := os.Stderr
	os.Stderr = w
	rc := runServer([]string{"--dir", dir, "--listen", "127.0.0.1:0"})
	os.Stderr = oldStderr
	w.Close()
	out, readErr := io.ReadAll(r)
	r.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if rc != 1 {
		t.Fatalf("exit = %d, want 1 (stderr: %s)", rc, out)
	}
	if !strings.Contains(string(out), badFile) {
		t.Errorf("startup stderr does not name %s: %s", badFile, out)
	}
	if !strings.Contains(string(out), "the query did not succeed: boom") {
		t.Errorf("startup stderr missing the malformed file error: %s", out)
	}
}

func TestQueryLog(t *testing.T) {
	dir, _ := buildMainSynthExport(t)
	logPath := filepath.Join(t.TempDir(), "queries.jsonl")
	srv, _ := newTestAPI(t, dir, logPath)

	rangeForm := url.Values{
		"query": {"sum by (pod) (rate(vllm:prompt_tokens_by_source_total[5m]))"},
		"start": {"1700000300"},
		"end":   {"1700000600"},
		"step":  {"15"},
	}
	doRequest(srv, http.MethodPost, "/api/v1/query_range", rangeForm)
	doRequest(srv, http.MethodGet, "/api/v1/query", url.Values{"query": {"vllm:kv_cache_usage_perc"}, "time": {"1700000615"}})
	// A request that fails validation is logged too.
	doRequest(srv, http.MethodPost, "/api/v1/query_range", url.Values{"query": {"up"}})
	// Close the logger via the cleanup's file handle? Read it now (writes are unbuffered).
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 {
		t.Fatalf("log lines = %d, want 3:\n%s", len(lines), data)
	}
	var l0 map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &l0); err != nil {
		t.Fatal(err)
	}
	if l0["endpoint"] != "/api/v1/query_range" || l0["start"] != "1700000300" || l0["end"] != "1700000600" || l0["step"] != "15" {
		t.Errorf("first log line = %v", l0)
	}
	if l0["query"] != rangeForm.Get("query") {
		t.Errorf("logged query = %v", l0["query"])
	}
	var l1 map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &l1); err != nil {
		t.Fatal(err)
	}
	if l1["endpoint"] != "/api/v1/query" || l1["time"] != "1700000615" {
		t.Errorf("second log line = %v", l1)
	}
}

func TestMissingMetricReport(t *testing.T) {
	dir, _ := buildMainSynthExport(t)
	srv, _ := newTestAPI(t, dir, "")
	doRequest(srv, http.MethodGet, "/api/v1/query", url.Values{"query": {"no_such_metric_xyz"}, "time": {"1700000615"}})
	doRequest(srv, http.MethodGet, "/api/v1/query", url.Values{"query": {`{__name__=~"hisparse_missing_.+"}`}, "time": {"1700000615"}})
	doRequest(srv, http.MethodGet, "/api/v1/query", url.Values{"query": {"vllm:kv_cache_usage_perc"}, "time": {"1700000615"}})
	var buf bytes.Buffer
	srv.missing.report(&buf)
	got := buf.String()
	if !strings.Contains(got, "no_such_metric_xyz") {
		t.Errorf("report missing equality metric:\n%s", got)
	}
	if !strings.Contains(got, `__name__=~"hisparse_missing_.+"`) {
		t.Errorf("report missing regex matcher:\n%s", got)
	}
	if strings.Contains(got, "vllm:kv_cache_usage_perc") {
		t.Errorf("report lists a present metric:\n%s", got)
	}
	var empty bytes.Buffer
	newMissingTracker().report(&empty)
	if !strings.Contains(empty.String(), "no queried metric was absent") {
		t.Errorf("empty report = %q", empty.String())
	}
}

func TestSpecialFloatEncoding(t *testing.T) {
	mat := promql.Matrix{{
		Metric: labels.FromStrings("__name__", "m", "pod", "p1"),
		Floats: []promql.FPoint{
			{T: 1700000000123, F: math.NaN()},
			{T: 1700000000000, F: math.Inf(1)},
			{T: 1700000001000, F: math.Inf(-1)},
			{T: 1700000002000, F: 1e-7},
			{T: 1700000003000, F: 1e22},
			{T: 1700000004000, F: 1.5},
		},
	}}
	var buf bytes.Buffer
	if err := encodeSuccess(&buf, mat, nil, ""); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	if !strings.HasPrefix(got, `{"status":"success","data":{"resultType":"matrix","result":[`) {
		t.Errorf("envelope = %.80s", got)
	}
	for _, want := range []string{
		`"metric":{"__name__":"m","pod":"p1"}`,
		`[1700000000.123,"NaN"]`,
		`[1700000000,"+Inf"]`,
		`[1700000001,"-Inf"]`,
		`[1700000002,"1e-07"]`,
		`[1700000003,"1e+22"]`,
		`[1700000004,"1.5"]`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("encoded JSON missing %s:\n%s", want, got)
		}
	}
}

func TestPreflight(t *testing.T) {
	dir, _ := buildMainSynthExport(t)
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := runPreflight(src, idx, &buf); err != nil {
		t.Fatalf("runPreflight: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"metrics (", "vllm:kv_cache_usage_perc", "kube_pod_info", "chunks: 2", "series: ", "samples: present"} {
		if !strings.Contains(out, want) {
			t.Errorf("preflight output missing %q:\n%s", want, out)
		}
	}

	emptyDir := t.TempDir()
	writeExportFile(t, emptyDir, "empty_gauge", synthT0Ms/1000, nil)
	esrc, err := openSource(emptyDir)
	if err != nil {
		t.Fatal(err)
	}
	defer esrc.Close()
	eidx, err := buildIndex(esrc, emptyDir, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	var ebuf bytes.Buffer
	if err := runPreflight(esrc, eidx, &ebuf); err == nil || !strings.Contains(err.Error(), "no sample") {
		t.Errorf("runPreflight error = %v, want no-sample", err)
	}
	if !strings.Contains(ebuf.String(), "samples: none") {
		t.Errorf("empty preflight output = %q", ebuf.String())
	}
}

func TestLoopbackGuard(t *testing.T) {
	cases := []struct {
		addr     string
		allowAny bool
		wantErr  bool
	}{
		{"127.0.0.1:9092", false, false},
		{"[::1]:9092", false, false},
		{"localhost:9092", false, false},
		{"0.0.0.0:9092", false, true},
		{"192.168.1.1:9092", false, true},
		{":9092", false, true},
		{"0.0.0.0:9092", true, false},
	}
	for _, tc := range cases {
		err := checkLoopback(tc.addr, tc.allowAny)
		if (err != nil) != tc.wantErr {
			t.Errorf("checkLoopback(%q, %v) = %v, wantErr %v", tc.addr, tc.allowAny, err, tc.wantErr)
		}
	}
}

func TestParseHelpers(t *testing.T) {
	ts, err := parseTime("1700000000.123")
	if err != nil || ts.UnixMilli() != 1700000000123 {
		t.Errorf("parseTime float = %v, %v", ts, err)
	}
	if _, err := parseTime("not-a-time"); err == nil {
		t.Errorf("parseTime accepted garbage")
	}
	for _, in := range []string{"15s", "15", "1h", "15m"} {
		if _, err := parseDuration(in); err != nil {
			t.Errorf("parseDuration(%q) = %v", in, err)
		}
	}
	if _, err := parseDuration("bogus"); err == nil {
		t.Errorf("parseDuration accepted garbage")
	}
	if d, err := parseLookbackFlag("240"); err != nil || d != 240*time.Second {
		t.Errorf("parseLookbackFlag(240) = %v, %v", d, err)
	}
	if d, err := parseLookbackFlag("4m"); err != nil || d != 240*time.Second {
		t.Errorf("parseLookbackFlag(4m) = %v, %v", d, err)
	}
	if _, err := parseLookbackFlag("-5s"); err == nil {
		t.Errorf("parseLookbackFlag accepted negative")
	}
	if _, err := parseLookbackFlag("nope"); err == nil {
		t.Errorf("parseLookbackFlag accepted garbage")
	}
}
