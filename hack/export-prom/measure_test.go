package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMeasuringPassDrainsMembers(t *testing.T) {
	startSec := synthT0Ms / 1000
	series := []synthSeries{{Labels: map[string]string{"pod": "p1"}, Samples: []synthSample{{T: synthT0Ms, V: 1}}}}

	t.Run("trailing whitespace accepted", func(t *testing.T) {
		dir := t.TempDir()
		doc, _ := jsonMarshalSynth(t, "drain_gauge", series)
		writeRawMember(t, dir, exportFileName("drain_gauge", startSec), append(doc, []byte("\n \t\r\n")...))
		src, err := openSource(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		if _, err := buildIndex(src, dir, false, io.Discard); err != nil {
			t.Fatalf("buildIndex with trailing whitespace: %v", err)
		}
	})

	t.Run("trailing garbage refused at startup naming the file", func(t *testing.T) {
		dir := t.TempDir()
		doc, _ := jsonMarshalSynth(t, "drain_gauge", series)
		bad := exportFileName("drain_gauge", startSec)
		writeRawMember(t, dir, bad, append(doc, []byte("}}}garbage")...))
		src, err := openSource(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		_, err = buildIndex(src, dir, false, io.Discard)
		if err == nil || !strings.Contains(err.Error(), bad) || !strings.Contains(err.Error(), "trailing data") {
			t.Errorf("buildIndex error = %v, want trailing-data error naming %s", err, bad)
		}
	})

	t.Run("truncated member refused at startup naming the file", func(t *testing.T) {
		dir := t.TempDir()
		doc, _ := jsonMarshalSynth(t, "drain_gauge", series)
		bad := exportFileName("drain_gauge", startSec)
		writeRawMember(t, dir, bad, doc[:len(doc)-10])
		src, err := openSource(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		_, err = buildIndex(src, dir, false, io.Discard)
		if err == nil || !strings.Contains(err.Error(), bad) {
			t.Errorf("buildIndex error = %v, want error naming %s", err, bad)
		}
	})

	t.Run("zip member CRC verified by draining to EOF", func(t *testing.T) {
		doc, _ := jsonMarshalSynth(t, "drain_gauge", series)
		content := append(append([]byte(nil), doc...), []byte("   ")...) // valid JSON + whitespace
		member := "planner-export/" + exportFileName("drain_gauge", startSec)
		zipPath := filepath.Join(t.TempDir(), "crc.zip")
		f, err := os.Create(zipPath)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		w, err := zw.CreateHeader(&zip.FileHeader{Name: member, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		// Flip the final space to a tab: still valid JSON whitespace, but the
		// stored CRC no longer matches, so only draining to EOF detects it.
		raw, err := os.ReadFile(zipPath)
		if err != nil {
			t.Fatal(err)
		}
		idx := bytes.Index(raw, content)
		if idx < 0 {
			t.Fatal("stored member bytes not found in zip")
		}
		raw[idx+len(content)-1] = '\t'
		if err := os.WriteFile(zipPath, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		src, err := openSource(zipPath)
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		_, err = buildIndex(src, zipPath, false, io.Discard)
		if err == nil || !strings.Contains(err.Error(), member) || !strings.Contains(err.Error(), "checksum") {
			t.Errorf("buildIndex error = %v, want checksum error naming %s", err, member)
		}
	})
}

func jsonMarshalSynth(t *testing.T, metric string, series []synthSeries) ([]byte, error) {
	t.Helper()
	doc := synthDoc(metric, series)
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return b, nil
}

func TestIgnoredMembersReportedAndChunkLikeRefused(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	writeExportFile(t, dir, "live_gauge", startSec, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms, V: 1}},
	}})
	writeRawMember(t, dir, "README.txt", []byte("hello"))
	writeRawMember(t, dir, "._live_gauge.1700000000.json", []byte("appledouble"))
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	idx, err := buildIndex(src, dir, false, io.Discard)
	if err != nil {
		t.Fatalf("buildIndex: %v", err)
	}
	var report bytes.Buffer
	idx.report(&report)
	out := report.String()
	for _, want := range []string{
		"ignored members (2)",
		"README.txt (5 bytes): not a .json file",
		"._live_gauge.1700000000.json (11 bytes): macOS AppleDouble file",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report missing %q:\n%s", want, out)
		}
	}

	for _, name := range []string{"live_gauge.1700000900.JSON", "live_gauge.1700000900.json.bak", "live_gauge.1700000900.json.gz"} {
		t.Run(name, func(t *testing.T) {
			d := t.TempDir()
			writeExportFile(t, d, "live_gauge", startSec, []synthSeries{{
				Labels:  map[string]string{"pod": "p1"},
				Samples: []synthSample{{T: synthT0Ms, V: 1}},
			}})
			writeRawMember(t, d, name, []byte("{}"))
			s, err := openSource(d)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			_, err = buildIndex(s, d, false, io.Discard)
			if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "looks like a metric chunk file") {
				t.Errorf("buildIndex error = %v, want chunk-like refusal naming %s", err, name)
			}
		})
	}
}

func TestZeroSampleGroupsReported(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	writeExportFile(t, dir, "empty_gauge", startSec, nil)
	writeExportFile(t, dir, "live_gauge", startSec, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms, V: 1}},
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
	if !strings.Contains(out, "metric groups with zero samples (1): empty_gauge") {
		t.Errorf("report = %q, want empty_gauge listed as zero-sample group", out)
	}
	if strings.Contains(out, "zero samples (1): empty_gauge, live_gauge") {
		t.Errorf("report incorrectly includes live_gauge: %q", out)
	}
}

func TestAllowMissingChunkPrintsTimeRange(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	// starts 0, 120, 240: hole_gauge lacks the 120 chunk; full_gauge has all.
	writeExportFile(t, dir, "hole_gauge", startSec, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms, V: 1}},
	}})
	writeExportFile(t, dir, "hole_gauge", startSec+240, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms + 240_000, V: 1}},
	}})
	for _, off := range []int64{0, 120, 240} {
		writeExportFile(t, dir, "full_gauge", startSec+off, []synthSeries{{
			Labels:  map[string]string{"pod": "p1"},
			Samples: []synthSample{{T: synthT0Ms + off*1000, V: 1}},
		}})
	}
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := buildIndex(src, dir, false, io.Discard); err == nil || !strings.Contains(err.Error(), "hole_gauge.1700000120") {
		t.Fatalf("buildIndex without allow-missing error = %v, want missing chunk named", err)
	}
	var log bytes.Buffer
	if _, err := buildIndex(src, dir, true, &log); err != nil {
		t.Fatalf("buildIndex allow-missing: %v", err)
	}
	out := log.String()
	if !strings.Contains(out, "missing chunk hole_gauge.1700000120 (allowed): uncovered time 1700000000..1700000240") {
		t.Errorf("allow-missing log = %q, want the missing chunk time range", out)
	}
}

func TestSubMillisecondTimestampsReported(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	raw := fmt.Sprintf(`{"status":"success","data":{"resultType":"matrix","result":[` +
		`{"metric":{"__name__":"subms_gauge","pod":"p1"},"values":[[1700000000.0005,"1"],[1700000002,"2"]]}]}}`)
	writeRawMember(t, dir, exportFileName("subms_gauge", startSec), []byte(raw))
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
	if !strings.Contains(report.String(), "sub-millisecond sample timestamps: 1") {
		t.Errorf("report = %q, want one sub-millisecond timestamp", report.String())
	}
}

func TestPooledGapsBoundaryAndChunkDeviation(t *testing.T) {
	startSec := synthT0Ms / 1000
	t.Run("boundary gap changes the pooled median", func(t *testing.T) {
		dir := t.TempDir()
		writeExportFile(t, dir, "boundary_gauge", startSec, []synthSeries{{
			Labels:  map[string]string{"pod": "p1"},
			Samples: []synthSample{{T: synthT0Ms, V: 1}, {T: synthT0Ms + 50_000, V: 1}},
		}})
		writeExportFile(t, dir, "boundary_gauge", startSec+110, []synthSeries{{
			Labels:  map[string]string{"pod": "p1"},
			Samples: []synthSample{{T: synthT0Ms + 110_000, V: 1}, {T: synthT0Ms + 210_000, V: 1}},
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
		// Converter merged timestamps 0,50,110,210 -> gaps 50,60,100 -> median 60.
		if res.SlowestInterval != 60 || res.Delta != 240*time.Second {
			t.Errorf("pooled interval/delta = %v s / %s, want 60 s / 240s (boundary gap included)",
				res.SlowestInterval, res.Delta)
		}
	})

	t.Run("chunk own median deviating more than 2x is reported", func(t *testing.T) {
		dir := t.TempDir()
		var dense []synthSample
		for i := 0; i < 100; i++ {
			dense = append(dense, synthSample{T: synthT0Ms + int64(i*5)*1000, V: 1})
		}
		writeExportFile(t, dir, "dev_gauge", startSec, []synthSeries{{Labels: map[string]string{"pod": "p1"}, Samples: dense}})
		writeExportFile(t, dir, "dev_gauge", startSec+900, []synthSeries{{
			Labels: map[string]string{"pod": "p1"},
			Samples: []synthSample{
				{T: synthT0Ms + 900_000, V: 1},
				{T: synthT0Ms + 960_000, V: 1},
				{T: synthT0Ms + 1_020_000, V: 1},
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
		var report bytes.Buffer
		idx.report(&report)
		out := report.String()
		for _, want := range []string{
			"measured scrape intervals: dev_gauge=5s",
			"chunks whose median scrape interval differs from the pooled one by >2x (1)",
			"dev_gauge.1700000900.json: own median 60s vs pooled 5s for family dev_gauge (>2x)",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("report missing %q:\n%s", want, out)
			}
		}
	})
}

func TestLookbackWarningBelow2x(t *testing.T) {
	idx := &exportIndex{familyIntervals: map[string]float64{"slow_family": 60}}
	var buf bytes.Buffer
	warnLookback(&buf, idx, 30*time.Second)
	if !strings.Contains(buf.String(), "warning: lookback 30s is below 2x the slowest measured family interval 60s (slow_family)") {
		t.Errorf("warnLookback(30s) = %q, want warning", buf.String())
	}
	buf.Reset()
	warnLookback(&buf, idx, 120*time.Second)
	if buf.Len() != 0 {
		t.Errorf("warnLookback(120s) = %q, want no warning at exactly 2x", buf.String())
	}
	buf.Reset()
	warnLookback(&buf, &exportIndex{}, 1*time.Second)
	if buf.Len() != 0 {
		t.Errorf("warnLookback with no intervals = %q, want no warning", buf.String())
	}
}

func TestEarlySampleFileReported(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	writeExportFile(t, dir, "early_gauge", startSec+900, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms + 800_000, V: 5}},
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
	if !strings.Contains(out, "files with samples before their file-name start: 1") ||
		!strings.Contains(out, "early_gauge.1700000900.json: first sample 1700000800000 is 100000 ms before the file-name start 1700000900000") {
		t.Errorf("report = %q, want early-sample file reported as information", out)
	}
}

func TestMultiNameFileRefusedAtStartupNamingFile(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	raw := `{"status":"success","data":{"resultType":"matrix","result":[` +
		`{"metric":{"__name__":"first_gauge","pod":"p1"},"values":[[1700000000,"1"]]},` +
		`{"metric":{"__name__":"second_gauge","pod":"p1"},"values":[[1700000000,"2"]]}]}}`
	bad := exportFileName("first_gauge", startSec)
	writeRawMember(t, dir, bad, []byte(raw))
	src, err := openSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	_, err = buildIndex(src, dir, false, io.Discard)
	if err == nil || !strings.Contains(err.Error(), bad) ||
		!strings.Contains(err.Error(), "first_gauge") || !strings.Contains(err.Error(), "second_gauge") {
		t.Errorf("buildIndex error = %v, want multi-name refusal naming %s and both names", err, bad)
	}
}
