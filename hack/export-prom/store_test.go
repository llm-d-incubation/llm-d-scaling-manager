package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql"
	"github.com/prometheus/prometheus/storage"
)

type countingSource struct {
	exportSource
	opens atomic.Int64
}

func (c *countingSource) Open(name string) (io.ReadCloser, error) {
	c.opens.Add(1)
	return c.exportSource.Open(name)
}

type trackingReadSource struct {
	exportSource
	bytes int64
}

func (t *trackingReadSource) Open(name string) (io.ReadCloser, error) {
	rc, err := t.exportSource.Open(name)
	if err != nil {
		return nil, err
	}
	return &trackingReadCloser{ReadCloser: rc, src: t}, nil
}

type trackingReadCloser struct {
	io.ReadCloser
	src *trackingReadSource
}

func (t *trackingReadCloser) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	t.src.bytes += int64(n)
	return n, err
}

func TestIndexReadsEveryFileOnce(t *testing.T) {
	dir := t.TempDir()
	starts := []int64{synthT0Ms/1000 - 900, synthT0Ms / 1000, synthT0Ms/1000 + 900}
	for _, metric := range []string{"a_gauge", "b_gauge", "c_gauge"} {
		for i, cs := range starts {
			writeExportFile(t, dir, metric, cs, []synthSeries{{
				Labels:  map[string]string{"pod": "p1"},
				Samples: []synthSample{{T: cs*1000 + 1000, V: float64(i)}},
			}})
		}
	}
	base, err := openSource(dir)
	if err != nil {
		t.Fatalf("openSource: %v", err)
	}
	defer base.Close()
	cs := &countingSource{exportSource: base}
	idx, err := buildIndex(cs, dir, false, io.Discard)
	if err != nil {
		t.Fatalf("buildIndex: %v", err)
	}
	if len(idx.names) != 3 {
		t.Errorf("metrics = %d, want 3", len(idx.names))
	}
	if got := cs.opens.Load(); got != 9 {
		t.Errorf("index opened %d files, want 9 (every metric file once during indexing)", got)
	}
	if !idx.hasCoverage {
		t.Fatalf("index has no measured coverage")
	}
	if idx.coverageFrom != starts[0]*1000+1000 || idx.coverageTo != starts[2]*1000+1000 {
		t.Errorf("coverage = %d..%d, want %d..%d", idx.coverageFrom, idx.coverageTo,
			starts[0]*1000+1000, starts[2]*1000+1000)
	}
	for i, ref := range idx.groups["a_gauge"].chunks {
		if ref.minT != starts[i]*1000+1000 || ref.maxT != starts[i]*1000+1000 {
			t.Errorf("chunk %d measured extent = %d..%d, want %d", i, ref.minT, ref.maxT, starts[i]*1000+1000)
		}
		if ref.samples != 1 || ref.series != 1 {
			t.Errorf("chunk %d counts = %d samples, %d series; want 1, 1", i, ref.samples, ref.series)
		}
	}
}

func TestHeaderReadBoundedPrefixRetry(t *testing.T) {
	dir := t.TempDir()
	startSec := synthT0Ms / 1000
	mkSamples := func(n int) []synthSample {
		out := make([]synthSample, n)
		for i := range out {
			out[i] = synthSample{T: synthT0Ms + int64(i)*1000, V: float64(i)}
		}
		return out
	}
	// First series ends between the 16 KiB first prefix and the 256 KiB retry
	// prefix; the second series makes the whole member much larger than the
	// retry bound.
	path := writeExportFile(t, dir, "header_retry", startSec, []synthSeries{
		{Labels: map[string]string{"series": "first"}, Samples: mkSamples(2000)},
		{Labels: map[string]string{"series": "second"}, Samples: mkSamples(60000)},
	})
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	base, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	ts := &trackingReadSource{exportSource: base}
	h, err := readHeaderFromSource(ts, filepath.Base(path), info.Size())
	if err != nil {
		t.Fatalf("readHeaderFromSource: %v", err)
	}
	if h.FirstName != "header_retry" {
		t.Errorf("FirstName = %q, want header_retry", h.FirstName)
	}
	const firstPrefix, retryPrefix = 16384, 256 << 10
	if ts.bytes <= firstPrefix {
		t.Errorf("read %d bytes, expected the 16 KiB prefix to be insufficient", ts.bytes)
	}
	if ts.bytes > firstPrefix+retryPrefix {
		t.Errorf("read %d bytes, want at most %d (16 KiB prefix + 256 KiB retry)", ts.bytes, firstPrefix+retryPrefix)
	}
	if ts.bytes >= info.Size() {
		t.Errorf("read %d bytes, whole member is %d: fell back to full read", ts.bytes, info.Size())
	}
}

func TestStrayJSONRefused(t *testing.T) {
	dir := t.TempDir()
	writeExportFile(t, dir, "m_a", synthT0Ms/1000, []synthSeries{{Labels: map[string]string{"pod": "p1"}, Samples: []synthSample{{T: synthT0Ms, V: 1}}}})
	if err := os.WriteFile(filepath.Join(dir, "notes.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	_, err = buildIndex(src, dir, false, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "is not named METRIC.CHUNKSTART.json") {
		t.Errorf("buildIndex error = %v, want converter's name refusal", err)
	}
}

func TestMissingChunkRefusedAtStartup(t *testing.T) {
	dir := t.TempDir()
	starts := []int64{synthT0Ms / 1000, synthT0Ms/1000 + 900}
	for _, metric := range []string{"m_a", "m_b"} {
		for _, cs := range starts {
			writeExportFile(t, dir, metric, cs, []synthSeries{{
				Labels:  map[string]string{"pod": "p1"},
				Samples: []synthSample{{T: cs*1000 + 1000, V: 1}},
			}})
		}
	}
	// Remove one chunk file.
	if err := os.Remove(filepath.Join(dir, exportFileName("m_b", starts[1]))); err != nil {
		t.Fatal(err)
	}
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := buildIndex(src, dir, false, io.Discard); err == nil || !strings.Contains(err.Error(), "chunks have no file") {
		t.Errorf("buildIndex error = %v, want missing-chunk refusal", err)
	}
	var logBuf bytes.Buffer
	idx, err := buildIndex(src, dir, true, &logBuf)
	if err != nil {
		t.Fatalf("allowMissing buildIndex failed: %v", err)
	}
	if !strings.Contains(logBuf.String(), "missing chunk m_b.") {
		t.Errorf("allow-missing log = %q, want the gap named", logBuf.String())
	}
	if len(idx.metrics["m_a"].chunks) != 2 || len(idx.metrics["m_b"].chunks) != 1 {
		t.Errorf("chunk counts: m_a=%d m_b=%d, want 2 and 1", len(idx.metrics["m_a"].chunks), len(idx.metrics["m_b"].chunks))
	}
}

func TestEmptyListingRefused(t *testing.T) {
	dir := t.TempDir()
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := buildIndex(src, dir, false, io.Discard); err == nil || !strings.Contains(err.Error(), "no planner-export JSON files") {
		t.Errorf("buildIndex error = %v, want empty-listing refusal", err)
	}
}

func writeRawMember(t *testing.T, dir, name string, content []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestContentChecksRefusedAtIndex(t *testing.T) {
	startSec := synthT0Ms / 1000
	secondStart := startSec + 900
	goodSeries := []synthSeries{{Labels: map[string]string{"pod": "p1"}, Samples: []synthSample{{T: synthT0Ms, V: 1}}}}
	secondSeries := []synthSeries{{Labels: map[string]string{"pod": "p1"}, Samples: []synthSample{{T: secondStart * 1000, V: 2}}}}

	cases := []struct {
		name    string
		raw     func() []byte
		wantSub string
	}{
		{
			name: "status error",
			raw: func() []byte {
				return []byte(`{"status":"error","error":"boom","data":{"resultType":"matrix","result":[]}}`)
			},
			wantSub: "the query did not succeed: boom",
		},
		{
			name: "vector resultType",
			raw: func() []byte {
				return []byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`)
			},
			wantSub: "resultType is \"vector\", not 'matrix'",
		},
		{
			name: "missing __name__",
			raw: func() []byte {
				d := synthDoc("bad_name_metric", []synthSeries{{Labels: map[string]string{"pod": "p1"}, Samples: secondSeries[0].Samples}})
				delete(d.Data.Result[0].Metric, "__name__")
				b, _ := json.Marshal(d)
				return b
			},
			wantSub: "a series has no __name__",
		},
		{
			name: "naming disagreement",
			raw: func() []byte {
				d := synthDoc("other_metric", secondSeries)
				b, _ := json.Marshal(d)
				return b
			},
			wantSub: "does not match this metric's name",
		},
		{
			name: "native histogram",
			raw: func() []byte {
				d := synthDoc("bad_name_metric", nil)
				d.Data.Result = []exportJSONSeries{{
					Metric:     map[string]string{"__name__": "bad_name_metric", "pod": "p1"},
					Values:     [][2]any{},
					Histograms: [][2]any{{float64(secondStart), map[string]any{"count": "1"}}},
				}}
				b, _ := json.Marshal(d)
				return b
			},
			wantSub: "native histogram",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeExportFile(t, dir, "bad_name_metric", startSec, goodSeries)
			badFile := exportFileName("bad_name_metric", secondStart)
			writeRawMember(t, dir, badFile, tc.raw())
			src, err := openSource(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			_, err = buildIndex(src, dir, false, io.Discard)
			if err == nil {
				t.Fatalf("buildIndex should refuse the malformed file at startup")
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("index error = %v, want substring %q", err, tc.wantSub)
			}
			if !strings.Contains(err.Error(), badFile) {
				t.Errorf("index error = %v, want the offending file %q named", err, badFile)
			}
		})
	}
}

func TestLookbackPooledAllFiles(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	// slow_a: three 60 s gaps in the first chunk and 99 5 s gaps plus one
	// boundary gap in the second; pooled over all files like the converter,
	// the median is 5 s (the first-chunk-only approximation gave 60 s).
	var firstChunk, secondChunk []synthSample
	for i := 0; i < 4; i++ {
		firstChunk = append(firstChunk, synthSample{T: synthT0Ms + int64(i*60)*1000, V: 1})
	}
	for i := 0; i < 100; i++ {
		secondChunk = append(secondChunk, synthSample{T: synthT0Ms + int64(900+i*5)*1000, V: 1})
	}
	writeExportFile(t, dir, "slow_a", startSec, []synthSeries{{Labels: map[string]string{"pod": "p1"}, Samples: firstChunk}})
	writeExportFile(t, dir, "slow_a", startSec+900, []synthSeries{{Labels: map[string]string{"pod": "p1"}, Samples: secondChunk}})
	// fast_b: 5 s gaps in both chunks.
	var fast []synthSample
	for i := 0; i < 100; i++ {
		fast = append(fast, synthSample{T: synthT0Ms + int64(i*5)*1000, V: 1})
	}
	writeExportFile(t, dir, "fast_b", startSec, []synthSeries{{Labels: map[string]string{"pod": "p1"}, Samples: fast}})
	writeExportFile(t, dir, "fast_b", startSec+900, []synthSeries{{Labels: map[string]string{"pod": "p1"}, Samples: fast}})

	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	res, err := computeLookback(src, idx)
	if err != nil {
		t.Fatal(err)
	}
	if res.SlowestName != "slow_a" || res.SlowestInterval != 5 {
		t.Errorf("slowest = %s at %v s, want slow_a at 5 s (pooled all files)", res.SlowestName, res.SlowestInterval)
	}
	if res.FastestName != "fast_b" || res.FastestInterval != 5 {
		t.Errorf("fastest = %s at %v s, want fast_b at 5 s", res.FastestName, res.FastestInterval)
	}
	if res.Delta != 20*time.Second {
		t.Errorf("delta = %s, want 20s", res.Delta)
	}
}

func TestLookbackMedianHalfToEven(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	// slow_half: gaps 4 s and 5 s -> median 4.5 s -> Python round() -> 4 -> 16 s.
	writeExportFile(t, dir, "slow_half", startSec, []synthSeries{{
		Labels: map[string]string{"pod": "p1"},
		Samples: []synthSample{
			{T: synthT0Ms, V: 1},
			{T: synthT0Ms + 4000, V: 1},
			{T: synthT0Ms + 9000, V: 1},
		},
	}})
	// fast_one: gaps 1 s -> median 1 s -> lookback 4 s.
	writeExportFile(t, dir, "fast_one", startSec, []synthSeries{{
		Labels: map[string]string{"pod": "p1"},
		Samples: []synthSample{
			{T: synthT0Ms, V: 1},
			{T: synthT0Ms + 1000, V: 1},
			{T: synthT0Ms + 2000, V: 1},
		},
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
	res, err := computeLookback(src, idx)
	if err != nil {
		t.Fatal(err)
	}
	if res.SlowestInterval != 4.5 {
		t.Fatalf("slowest median = %v, want 4.5", res.SlowestInterval)
	}
	if res.Delta != 16*time.Second {
		t.Errorf("delta = %s, want 16s (round-half-to-even of 4.5 is 4)", res.Delta)
	}
	var buf bytes.Buffer
	printLookback(&buf, res)
	if !strings.Contains(buf.String(), "lookback 16s") {
		t.Errorf("printLookback = %q, want lookback 16s", buf.String())
	}
}

func TestLookbackSlowestFamilyTieBreak(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	// Two families with equal medians: the converter's slowest key is
	// (median, name), so the lexicographically greater name wins (and the
	// lexicographically smaller name wins fastest).
	samples := []synthSample{
		{T: synthT0Ms, V: 1},
		{T: synthT0Ms + 30_000, V: 1},
		{T: synthT0Ms + 60_000, V: 1},
		{T: synthT0Ms + 90_000, V: 1},
	}
	writeExportFile(t, dir, "alpha", startSec, []synthSeries{{Labels: map[string]string{"pod": "p1"}, Samples: samples}})
	writeExportFile(t, dir, "zeta", startSec, []synthSeries{{Labels: map[string]string{"pod": "p1"}, Samples: samples}})
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	res, err := computeLookback(src, idx)
	if err != nil {
		t.Fatal(err)
	}
	if res.SlowestInterval != 30 || res.FastestInterval != 30 {
		t.Fatalf("intervals = slowest %v fastest %v, want 30 and 30", res.SlowestInterval, res.FastestInterval)
	}
	if res.SlowestName != "zeta" {
		t.Errorf("SlowestName = %q, want zeta (name-order tie-break)", res.SlowestName)
	}
	if res.FastestName != "alpha" {
		t.Errorf("FastestName = %q, want alpha (name-order tie-break)", res.FastestName)
	}
	if res.Delta != 120*time.Second {
		t.Errorf("delta = %s, want 120s", res.Delta)
	}
}

func TestSelfCheck(t *testing.T) {
	t.Run("good export passes", func(t *testing.T) {
		dir, _ := buildMainSynthExport(t)
		qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
		var buf bytes.Buffer
		if err := runSelfCheck(context.Background(), qs, &buf); err != nil {
			t.Fatalf("runSelfCheck: %v\n%s", err, buf.String())
		}
		for _, want := range []string{"stored-value check ok", "rate check ok", "histogram check ok"} {
			if !strings.Contains(buf.String(), want) {
				t.Errorf("self-check output missing %q:\n%s", want, buf.String())
			}
		}
	})

	t.Run("rate check fails without sample span", func(t *testing.T) {
		dir := t.TempDir()
		startSec := synthT0Ms / 1000
		writeExportFile(t, dir, "tiny_total", startSec, []synthSeries{{
			Labels:  map[string]string{"pod": "p1"},
			Samples: []synthSample{{T: synthT0Ms, V: 5}},
		}})
		qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
		var buf bytes.Buffer
		err := runSelfCheck(context.Background(), qs, &buf)
		if err == nil || !strings.Contains(err.Error(), "self-check (rate)") {
			t.Errorf("runSelfCheck error = %v, want rate failure", err)
		}
	})

	t.Run("no samples fails", func(t *testing.T) {
		dir := t.TempDir()
		writeExportFile(t, dir, "empty_gauge", synthT0Ms/1000, nil)
		qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
		var buf bytes.Buffer
		err := runSelfCheck(context.Background(), qs, &buf)
		if err == nil || !strings.Contains(err.Error(), "no metric in the export has any sample") {
			t.Errorf("runSelfCheck error = %v, want no-sample failure", err)
		}
	})

	t.Run("histogram check skipped without _bucket", func(t *testing.T) {
		dir := t.TempDir()
		startSec := synthT0Ms / 1000
		var samples []synthSample
		for i := 0; i < 120; i++ {
			samples = append(samples, synthSample{T: synthT0Ms + int64(i*5)*1000, V: float64(i)})
		}
		writeExportFile(t, dir, "only_total", startSec, []synthSeries{{
			Labels:  map[string]string{"pod": "p1"},
			Samples: samples,
		}})
		qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
		var buf bytes.Buffer
		if err := runSelfCheck(context.Background(), qs, &buf); err != nil {
			t.Fatalf("runSelfCheck: %v", err)
		}
		if !strings.Contains(buf.String(), "histogram check skipped") {
			t.Errorf("output = %q, want histogram check skipped", buf.String())
		}
	})

	t.Run("empty histogram result passes with a note", func(t *testing.T) {
		dir := t.TempDir()
		startSec := synthT0Ms / 1000
		// Samples 10 minutes apart: no 5-minute rate window contains two
		// samples, so histogram_quantile returns an empty matrix.
		writeExportFile(t, dir, "sparse_bucket", startSec, []synthSeries{{
			Labels: map[string]string{"le": "1"},
			Samples: []synthSample{
				{T: synthT0Ms, V: 1},
				{T: synthT0Ms + 600_000, V: 2},
			},
		}})
		qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
		var buf bytes.Buffer
		if err := runSelfCheck(context.Background(), qs, &buf); err != nil {
			t.Fatalf("runSelfCheck: %v\n%s", err, buf.String())
		}
		if !strings.Contains(buf.String(), "histogram check returned no values for sparse_bucket; empty result is ok") {
			t.Errorf("output = %q, want empty-histogram note", buf.String())
		}
		if !strings.Contains(buf.String(), "histogram check ok") {
			t.Errorf("output = %q, want histogram check ok", buf.String())
		}
	})

	t.Run("mixed finite and NaN histogram values refused", func(t *testing.T) {
		dir := t.TempDir()
		startSec := synthT0Ms / 1000
		var leOne, leInf []synthSample
		for i := 0; i <= 120; i++ {
			ts := synthT0Ms + int64(i*5)*1000
			leOne = append(leOne, synthSample{T: ts, V: 0})
			v := 0.0
			if i > 60 {
				v = float64(i - 60)
			}
			leInf = append(leInf, synthSample{T: ts, V: v})
		}
		writeExportFile(t, dir, "mixed_bucket", startSec, []synthSeries{
			{Labels: map[string]string{"le": "1"}, Samples: leOne},
			{Labels: map[string]string{"le": "+Inf"}, Samples: leInf},
		})
		qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
		var buf bytes.Buffer
		err := runSelfCheck(context.Background(), qs, &buf)
		if err == nil || !strings.Contains(err.Error(), "self-check (histogram)") || !strings.Contains(err.Error(), "non-finite") {
			t.Errorf("runSelfCheck error = %v, want histogram non-finite failure", err)
		}
	})
}

func TestLabelNamesAndValues(t *testing.T) {
	dir, _ := buildMainSynthExport(t)
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	store := newExportStore(src, idx, 64, 240*time.Second)
	q, err := store.Querier(synthT0Ms, synthT0Ms+1_800_000)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	m, _ := labels.NewMatcher(labels.MatchEqual, "__name__", "vllm:kv_cache_usage_perc")
	names, _, err := q.LabelNames(context.Background(), nil, m)
	if err != nil {
		t.Fatal(err)
	}
	wantNames := []string{"__name__", "engine", "instance", "job", "model_name", "namespace", "pod"}
	if strings.Join(names, ",") != strings.Join(wantNames, ",") {
		t.Errorf("LabelNames = %v, want %v", names, wantNames)
	}
	vals, _, err := q.LabelValues(context.Background(), "pod", nil, m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(vals, ",") != "p1,p2" {
		t.Errorf("LabelValues(pod) = %v, want [p1 p2]", vals)
	}
	// limit hint
	vals, _, err = q.LabelValues(context.Background(), "pod", &storage.LabelHints{Limit: 1}, m)
	if err != nil {
		t.Fatal(err)
	}
	if len(vals) != 1 {
		t.Errorf("limited LabelValues = %v, want 1 value", vals)
	}
	// matcher on another label
	pm, _ := labels.NewMatcher(labels.MatchEqual, "pod", "p2")
	vals, _, err = q.LabelValues(context.Background(), "pod", nil, m, pm)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(vals, ",") != "p2" {
		t.Errorf("LabelValues(pod, pod=p2) = %v, want [p2]", vals)
	}
}

func TestLRUEviction(t *testing.T) {
	c := newChunkCache(1) // 1 MB
	mk := func(size int) *decodedChunk {
		lset := &labelSet{lset: labels.FromStrings("__name__", "m"), key: `{__name__="m"}`}
		return &decodedChunk{size: int64(size), series: []compactSeries{{lset: lset, numSamples: 1, minT: 1, maxT: 1}}}
	}
	a := mk(400 << 10)
	b := mk(400 << 10)
	d := mk(400 << 10)
	c.Put("a", a)
	c.Put("b", b)
	if c.Get("b") == nil || c.Get("a") == nil {
		t.Fatal("both chunks should fit")
	}
	c.Put("d", d) // evicts the least recently used: b is LRU, a was used last
	if c.Get("a") == nil || c.Get("d") == nil {
		t.Errorf("after eviction a and d should be cached")
	}
	if c.Get("b") != nil {
		t.Errorf("b should have been evicted")
	}
	// evicted chunk's data stays valid (plain Go slices, no pooling)
	if len(b.series) != 1 || b.series[0].numSamples != 1 || b.series[0].lset == nil {
		t.Errorf("evicted chunk data corrupted")
	}
	zero := newChunkCache(0)
	zero.Put("a", a)
	if zero.Get("a") != nil {
		t.Errorf("cache-mb 0 should disable caching")
	}
	// oversized entry is not cached
	small := newChunkCache(1)
	big := mk(2 << 20)
	small.Put("big", big)
	if small.Get("big") != nil {
		t.Errorf("oversized chunk should not be cached")
	}
}

func instantScalar(t *testing.T, qs *queryState, expr string, tsMs int64) float64 {
	t.Helper()
	v, _, closeV, err := qs.evalInstant(context.Background(), expr, time.UnixMilli(tsMs), nil)
	if err != nil {
		t.Fatalf("%s at %d: %v", expr, tsMs, err)
	}
	if closeV != nil {
		defer closeV()
	}
	vec, ok := v.(promql.Vector)
	if !ok {
		t.Fatalf("%s returned %s, want a vector", expr, v.Type())
	}
	if len(vec) != 1 {
		t.Fatalf("%s at %d returned %d samples, want 1", expr, tsMs, len(vec))
	}
	return vec[0].F
}

func TestUnevenChunkStartsServeSamples(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	// Starts 0, 120 and 150 s: the smallest gap (30 s) is not the chunk
	// length, so the removed inference would have given the first chunk an
	// end of 30 s and pruned it for a query at 75 s.
	writeExportFile(t, dir, "uneven_gauge", startSec, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms + 75_000, V: 1}},
	}})
	second := []synthSeries{{Labels: map[string]string{"pod": "p1"}, Samples: []synthSample{{T: synthT0Ms + 120_000, V: 2}}}}
	writeExportFile(t, dir, "uneven_gauge", startSec+120, second)
	writeExportFile(t, dir, "uneven_gauge", startSec+150, second)
	qs := newTestQueryState(t, dir, 20*time.Second, time.Hour)
	if got := instantScalar(t, qs, "uneven_gauge", synthT0Ms+75_000); got != 1 {
		t.Errorf("value at 75s = %v, want 1 (chunk at start 0 served)", got)
	}
	if got := instantScalar(t, qs, "uneven_gauge", synthT0Ms+120_000); got != 2 {
		t.Errorf("value at 120s = %v, want 2", got)
	}
}

func TestOverlappingChunkExtentsBothServed(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	writeExportFile(t, dir, "overlap_gauge", startSec, []synthSeries{{
		Labels:  map[string]string{"pod": "a"},
		Samples: []synthSample{{T: synthT0Ms, V: 1}, {T: synthT0Ms + 100_000, V: 2}},
	}})
	// The second chunk starts 900 s later but carries samples at 50 s and
	// 900 s, so its measured range overlaps the first chunk's.
	writeExportFile(t, dir, "overlap_gauge", startSec+900, []synthSeries{{
		Labels:  map[string]string{"pod": "b"},
		Samples: []synthSample{{T: synthT0Ms + 50_000, V: 10}, {T: synthT0Ms + 900_000, V: 20}},
	}})
	qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	if got := instantScalar(t, qs, "sum(overlap_gauge)", synthT0Ms+60_000); got != 11 {
		t.Errorf("sum at 60s = %v, want 11 (a=1 from chunk 0, b=10 from chunk 1)", got)
	}
	if got := instantScalar(t, qs, "sum(overlap_gauge)", synthT0Ms+900_000); got != 20 {
		t.Errorf("sum at 900s = %v, want 20 (chunk 0 out of lookback)", got)
	}
}

func TestSampleBeforeFileNameStartServed(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	// The only file is named for a chunk starting at 900 s but holds a sample
	// at 800 s; the measured minT, not the file name, decides selection.
	writeExportFile(t, dir, "early_gauge", startSec+900, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms + 800_000, V: 5}},
	}})
	qs := newTestQueryState(t, dir, 20*time.Second, time.Hour)
	if got := instantScalar(t, qs, "early_gauge", synthT0Ms+800_000); got != 5 {
		t.Errorf("value at 800s = %v, want 5", got)
	}
}

func TestEmptyFilesNeverSelected(t *testing.T) {
	startSec := synthT0Ms / 1000
	t.Run("empty chunk beside a sample chunk", func(t *testing.T) {
		dir := t.TempDir()
		writeExportFile(t, dir, "mixed_gauge", startSec, nil)
		writeExportFile(t, dir, "mixed_gauge", startSec+900, []synthSeries{{
			Labels:  map[string]string{"pod": "p1"},
			Samples: []synthSample{{T: synthT0Ms + 900_000, V: 7}},
		}})
		base, err := openSource(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer base.Close()
		cs := &countingSource{exportSource: base}
		idx, err := buildIndex(cs, dir, false, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if !idx.hasCoverage || idx.coverageFrom != synthT0Ms+900_000 || idx.coverageTo != synthT0Ms+900_000 {
			t.Errorf("coverage = %d..%d (has=%v), want only the non-empty file's extremum",
				idx.coverageFrom, idx.coverageTo, idx.hasCoverage)
		}
		refs := idx.groups["mixed_gauge"].chunks
		if len(refs) != 2 {
			t.Fatalf("chunks = %d, want 2", len(refs))
		}
		if refs[0].samples != 0 || refs[1].samples != 1 {
			t.Fatalf("samples = %d, %d; want 0, 1", refs[0].samples, refs[1].samples)
		}
		store := newExportStore(cs, idx, 64, 240*time.Second)
		before := cs.opens.Load()
		q, err := store.Querier(synthT0Ms, synthT0Ms+1_000_000)
		if err != nil {
			t.Fatal(err)
		}
		m, err := labels.NewMatcher(labels.MatchEqual, "__name__", "mixed_gauge")
		if err != nil {
			t.Fatal(err)
		}
		ss := q.Select(context.Background(), false, nil, m)
		for ss.Next() {
		}
		if err := ss.Err(); err != nil {
			t.Fatal(err)
		}
		if got := cs.opens.Load() - before; got != 1 {
			t.Errorf("Select opened %d files, want 1 (the empty chunk must not be decoded)", got)
		}
	})
	t.Run("all files empty", func(t *testing.T) {
		dir := t.TempDir()
		writeExportFile(t, dir, "empty_gauge", startSec, nil)
		writeExportFile(t, dir, "empty_gauge", startSec+900, nil)
		base, err := openSource(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer base.Close()
		cs := &countingSource{exportSource: base}
		idx, err := buildIndex(cs, dir, false, io.Discard)
		if err != nil {
			t.Fatalf("buildIndex on empty files: %v", err)
		}
		if idx.hasCoverage {
			t.Errorf("hasCoverage = true on an all-empty export")
		}
		if len(idx.names) != 0 {
			t.Errorf("names = %v, want none", idx.names)
		}
		store := newExportStore(cs, idx, 64, 240*time.Second)
		before := cs.opens.Load()
		q, err := store.Querier(synthT0Ms, synthT0Ms+1_000_000)
		if err != nil {
			t.Fatal(err)
		}
		m, err := labels.NewMatcher(labels.MatchEqual, "__name__", "empty_gauge")
		if err != nil {
			t.Fatal(err)
		}
		ss := q.Select(context.Background(), false, nil, m)
		for ss.Next() {
		}
		if err := ss.Err(); err != nil {
			t.Fatal(err)
		}
		if got := cs.opens.Load() - before; got != 0 {
			t.Errorf("Select on an all-empty export opened %d files, want 0", got)
		}
	})
}
