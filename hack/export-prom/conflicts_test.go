package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"
)

func rawMatrix(metric string, seriesJSON ...string) []byte {
	return []byte(`{"status":"success","data":{"resultType":"matrix","result":[` +
		strings.Join(seriesJSON, ",") + `]}}`)
}

func TestWithinFileDuplicateTimestampReported(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	// e10: the later duplicate at t0 has value 555 (later wins), reported.
	raw := rawMatrix("dup_gauge", `{"metric":{"__name__":"dup_gauge","pod":"p1"},"values":[[1700000000,"7"],[1700000015,"1"],[1700000000,"555"]]}`)
	writeRawMember(t, dir, exportFileName("dup_gauge", startSec), raw)
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	idx.report(&report)
	out := report.String()
	for _, want := range []string{
		"within-file duplicate timestamps (conflicting values): 1",
		"dup_gauge.1700000000.json: series",
		"duplicate timestamp 1700000000000 ms",
		"value 7 (bits",
		"vs 555 (bits",
		"out-of-order samples: 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report missing %q:\n%s", want, out)
		}
	}
	qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	if got := instantScalar(t, qs, "dup_gauge", synthT0Ms); got != 555 {
		t.Errorf("value at duplicate timestamp = %v, want 555 (later wins)", got)
	}
}

func TestWithinFileDuplicateTimestampIdenticalCounted(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	raw := rawMatrix("same_gauge", `{"metric":{"__name__":"same_gauge","pod":"p1"},"values":[[1700000000,"7"],[1700000000,"7"]]}`)
	writeRawMember(t, dir, exportFileName("same_gauge", startSec), raw)
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	idx.report(&report)
	out := report.String()
	if !strings.Contains(out, "within-file duplicate timestamps (identical values): 1") {
		t.Errorf("report = %q, want one identical duplicate", out)
	}
	if !strings.Contains(out, "within-file duplicate timestamps (conflicting values): 0") {
		t.Errorf("report = %q, want no conflicting duplicate", out)
	}
}

func TestDuplicateLabelSetWithinFileReported(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	// e9: the same label set appears twice in one file.
	raw := rawMatrix("dupls_gauge",
		`{"metric":{"__name__":"dupls_gauge","pod":"p1"},"values":[[1700000000,"7"]]}`,
		`{"metric":{"__name__":"dupls_gauge","pod":"p1"},"values":[[1700000015,"8"]]}`)
	writeRawMember(t, dir, exportFileName("dupls_gauge", startSec), raw)
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	idx.report(&report)
	out := report.String()
	if !strings.Contains(out, "duplicate label sets within a file: 1") ||
		!strings.Contains(out, "dupls_gauge.1700000000.json: duplicate label set") {
		t.Errorf("report = %q, want duplicate label set reported", out)
	}
	qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	if got := instantScalar(t, qs, "dupls_gauge", synthT0Ms+15_000); got != 8 {
		t.Errorf("value at 15s = %v, want 8 (both entries merged)", got)
	}
}

func TestCrossChunkConflictReportedAndLaterWins(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	// e2: chunk 1's edge sample at 900 s is 999; chunk 2 starts at 900 s with 7.
	writeExportFile(t, dir, "edge_gauge", startSec, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms + 900_000, V: 999}},
	}})
	writeExportFile(t, dir, "edge_gauge", startSec+900, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms + 900_000, V: 7}},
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
	var report bytes.Buffer
	idx.report(&report)
	out := report.String()
	for _, want := range []string{
		"cross-chunk overlapping samples (conflicting values): 1",
		"edge_gauge.1700000000.json and edge_gauge.1700000900.json",
		"at 1700000900000 ms: value 999 (bits",
		"vs 7 (bits",
		"cross-chunk overlapping samples (identical values): 0",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report missing %q:\n%s", want, out)
		}
	}
	qs := newTestQueryState(t, dir, 240*time.Second, time.Hour)
	if got := instantScalar(t, qs, "edge_gauge", synthT0Ms+900_000); got != 7 {
		t.Errorf("edge value = %v, want 7 (later chunk wins)", got)
	}
}

func TestCrossChunkIdenticalEdgeCountedOnly(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	for _, off := range []int64{0, 900} {
		writeExportFile(t, dir, "edge_same_gauge", startSec+off, []synthSeries{{
			Labels:  map[string]string{"pod": "p1"},
			Samples: []synthSample{{T: synthT0Ms + 900_000, V: 5}, {T: synthT0Ms + 915_000, V: 6}},
		}})
	}
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	idx.report(&report)
	out := report.String()
	if !strings.Contains(out, "cross-chunk overlapping samples (identical values): 2") {
		t.Errorf("report = %q, want 2 identical overlapping samples", out)
	}
	if !strings.Contains(out, "cross-chunk overlapping samples (conflicting values): 0") {
		t.Errorf("report = %q, want no conflicts", out)
	}
}
