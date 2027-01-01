package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func readZipWithZstd(t testing.TB, path string) (*zip.Reader, *os.File) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		t.Fatal(err)
	}
	zr, err := zip.NewReader(f, st.Size())
	if err != nil {
		f.Close()
		t.Fatalf("zip.NewReader(%s): %v", path, err)
	}
	zr.RegisterDecompressor(zstd.ZipMethodWinZip, zstd.ZipDecompressor())
	zr.RegisterDecompressor(zstd.ZipMethodPKWare, zstd.ZipDecompressor())
	return zr, f
}

func TestZipZstdAndDeflateMatchDirectory(t *testing.T) {
	dir, _ := buildMainSynthExport(t)
	dirQS := newTestQueryState(t, dir, 240*time.Second, 10*time.Minute)
	ctx := queryTestCtx()
	start := time.UnixMilli(synthT0Ms + 300_000)
	end := time.UnixMilli(synthT0Ms + 1740_000)
	step := 15 * time.Second
	queries := []string{
		`sum by (pod) (rate(vllm:prompt_tokens_by_source_total[5m]))`,
		`histogram_quantile(0.95, sum by (le, pod) (rate(vllm:request_prompt_tokens_bucket[5m])))`,
		`count by (pod) (kube_pod_info)`,
		`{__name__=~"vllm:hisparse_.+"}`,
		`max_over_time(vllm:kv_cache_usage_perc[1m])`,
	}
	encodeQuery := func(qs *queryState, query string) []byte {
		mat, warnings, closeMat, err := qs.evalRange(ctx, query, start, end, step, nil)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		var buf bytes.Buffer
		if err := encodeSuccess(&buf, mat, warnings, query); err != nil {
			t.Fatalf("encode: %v", err)
		}
		if closeMat != nil {
			closeMat()
		}
		return buf.Bytes()
	}
	dirAnswers := map[string][]byte{}
	for _, q := range queries {
		dirAnswers[q] = encodeQuery(dirQS, q)
	}

	tmp := t.TempDir()
	zstdZip := filepath.Join(tmp, "zstd.zip")
	if rc := runPack([]string{"--in", dir, "--out", zstdZip, "--method", "zstd", "--workers", "2"}); rc != 0 {
		t.Fatalf("pack zstd exit %d", rc)
	}
	deflateZip := filepath.Join(tmp, "deflate.zip")
	if rc := runPack([]string{"--in", dir, "--out", deflateZip, "--method", "deflate", "--level", "6", "--workers", "2"}); rc != 0 {
		t.Fatalf("pack deflate exit %d", rc)
	}
	for _, z := range []struct {
		name   string
		path   string
		method uint16
	}{
		{"zstd", zstdZip, zstd.ZipMethodWinZip},
		{"deflate", deflateZip, zip.Deflate},
	} {
		zr, f := readZipWithZstd(t, z.path)
		for _, zf := range zr.File {
			if zf.Method != z.method {
				t.Errorf("%s: member %s method = %d, want %d", z.name, zf.Name, zf.Method, z.method)
			}
		}
		f.Close()
		zipQS := newTestQueryState(t, z.path, 240*time.Second, 10*time.Minute)
		for _, q := range queries {
			got := encodeQuery(zipQS, q)
			if !bytes.Equal(got, dirAnswers[q]) {
				t.Errorf("%s zip: query %s answer differs from directory (%d vs %d bytes)", z.name, q, len(got), len(dirAnswers[q]))
			}
		}
	}
}

func queryTestCtx() context.Context {
	return context.Background()
}

func makeManualZip(t testing.TB, path string, entries map[string][]byte, method uint16) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		data := entries[name]
		if method == zip.Deflate {
			fh := &zip.FileHeader{Name: name, Method: zip.Deflate}
			fh.Modified = fixedZipTime
			fh.ModifiedDate = 33
			w, err := zw.CreateHeader(fh)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(data); err != nil {
				t.Fatal(err)
			}
			continue
		}
		enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
		if err != nil {
			t.Fatal(err)
		}
		comp := enc.EncodeAll(data, nil)
		enc.Close()
		fh := &zip.FileHeader{Name: name, Method: method}
		fh.CRC32 = crc32.ChecksumIEEE(data)
		fh.CompressedSize64 = uint64(len(comp))
		fh.UncompressedSize64 = uint64(len(data))
		fh.ReaderVersion = 20
		fh.CreatorVersion = 20
		fh.Modified = fixedZipTime
		fh.ModifiedDate = 33
		w, err := zw.CreateRaw(fh)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(comp); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestZipPKWareMethod(t *testing.T) {
	startSec := synthT0Ms / 1000
	doc := synthDoc("kube_pod_info", []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms, V: 1}, {T: synthT0Ms + 60_000, V: 1}},
	}})
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "pkware.zip")
	makeManualZip(t, path, map[string][]byte{
		"planner-export/" + exportFileName("kube_pod_info", startSec): data,
	}, zstd.ZipMethodPKWare)
	qs := newTestQueryState(t, path, 240*time.Second, time.Hour)
	res, _, closeRes, err := qs.evalInstant(context.Background(), "kube_pod_info", time.UnixMilli(synthT0Ms+30_000), nil)
	if err != nil {
		t.Fatalf("query over PKWare-method zip: %v", err)
	}
	if res.String() == "" {
		t.Errorf("empty result")
	}
	if closeRes != nil {
		closeRes()
	}
}

func TestZipMemberRules(t *testing.T) {
	startSec := synthT0Ms / 1000
	goodDoc := func(name string) []byte {
		b, _ := json.Marshal(synthDoc(name, []synthSeries{{
			Labels:  map[string]string{"pod": "p1"},
			Samples: []synthSample{{T: synthT0Ms, V: 1}},
		}}))
		return b
	}
	validName := exportFileName("m_a", startSec)

	t.Run("root level and top-level folder", func(t *testing.T) {
		for _, prefix := range []string{"", "planner-export/"} {
			path := filepath.Join(t.TempDir(), "ok.zip")
			makeManualZip(t, path, map[string][]byte{
				prefix + validName:               goodDoc("m_a"),
				prefix + "window.txt":            []byte("NAMESPACE=x\n"),
				prefix + "._" + validName:        []byte("junk"),
				"__MACOSX/._something_else.json": []byte("junk"),
			}, zip.Deflate)
			src, err := openSource(path)
			if err != nil {
				t.Fatalf("prefix %q: %v", prefix, err)
			}
			idx, err := buildIndex(src, path, false, io.Discard)
			src.Close()
			if err != nil {
				t.Fatalf("prefix %q: buildIndex: %v", prefix, err)
			}
			if len(idx.names) != 1 || idx.names[0] != "m_a" {
				t.Errorf("prefix %q: metrics = %v, want [m_a]", prefix, idx.names)
			}
		}
	})

	t.Run("two directories refused", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "two.zip")
		makeManualZip(t, path, map[string][]byte{
			"a/" + validName:                       goodDoc("m_a"),
			"b/" + exportFileName("m_b", startSec): goodDoc("m_b"),
		}, zip.Deflate)
		src, err := openSource(path)
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		if _, err := buildIndex(src, path, false, io.Discard); err == nil || !strings.Contains(err.Error(), "more than one directory") {
			t.Errorf("buildIndex error = %v, want multiple-directory refusal", err)
		}
	})

	t.Run("nested too deep refused", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "deep.zip")
		makeManualZip(t, path, map[string][]byte{
			"a/b/" + validName: goodDoc("m_a"),
		}, zip.Deflate)
		src, err := openSource(path)
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		if _, err := buildIndex(src, path, false, io.Discard); err == nil || !strings.Contains(err.Error(), "nested too deep") {
			t.Errorf("buildIndex error = %v, want nested-too-deep refusal", err)
		}
	})
}

func TestArchiveRefusals(t *testing.T) {
	tmp := t.TempDir()
	for _, name := range []string{"x.tgz", "x.tar.gz", "x.tar"} {
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, []byte("not really an archive"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := openSource(p)
		if err == nil {
			t.Errorf("%s: openSource succeeded, want refusal", name)
			continue
		}
		for _, sub := range []string{"not seekable", "pack"} {
			if !strings.Contains(err.Error(), sub) {
				t.Errorf("%s: error %q missing %q", name, err, sub)
			}
		}
	}
	badZip := filepath.Join(tmp, "bad.zip")
	if err := os.WriteFile(badZip, []byte("not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openSource(badZip); err == nil || !strings.Contains(err.Error(), "not a readable zip archive") {
		t.Errorf("bad zip error = %v", err)
	}
	if _, err := openSource(filepath.Join(tmp, "missing")); err == nil {
		t.Errorf("missing path accepted")
	}
}

// packFixture builds a small source directory with kept metric and kit files
// plus files the packer must skip.
func packFixture(t testing.TB) (string, map[string][]byte) {
	t.Helper()
	dir := t.TempDir()
	startSec := synthT0Ms / 1000
	writeExportFile(t, dir, "m:counter_total", startSec, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms, V: 1}, {T: synthT0Ms + 5000, V: 2}},
	}})
	writeExportFile(t, dir, "m:gauge", startSec, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms, V: 3}},
	}})
	// The guide's controller metrics write a "<metric>-own" chunk file beside
	// "<metric>"; pack keeps both.
	writeExportFile(t, dir, "m:gauge-own", startSec, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms, V: 4}},
	}})
	kit := map[string]string{
		"window.txt":        "NAMESPACE=ns\nFROM=1\n",
		"window.export.txt": "export facts\n",
		"epp-config.yaml":   "kind: ConfigMap\n",
		"restarts.txt":      "restarts\n",
		"policy.yaml":       "slo:\n  ttft: {target: 2s, percentile: 90}\n",
	}
	for name, content := range kit {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	skipped := map[string]string{
		"epp-config.sim.yaml":               "sim\n",
		"._m_counter_total.1700000000.json": "junk",
		"._policy.yaml":                     "junk",
		"README.txt":                        "readme\n",
	}
	for name, content := range skipped {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	expected := map[string][]byte{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !packKeep(e.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		expected[e.Name()] = b
	}
	return dir, expected
}

func verifyPackedZip(t testing.TB, zipPath string, expected map[string][]byte, wantMethod uint16) {
	t.Helper()
	zr, f := readZipWithZstd(t, zipPath)
	defer f.Close()
	if len(zr.File) != len(expected) {
		t.Errorf("zip has %d members, want %d", len(zr.File), len(expected))
	}
	for _, zf := range zr.File {
		if !strings.HasPrefix(zf.Name, "planner-export/") {
			t.Errorf("member %q not under planner-export/", zf.Name)
		}
		base := strings.TrimPrefix(zf.Name, "planner-export/")
		want, ok := expected[base]
		if !ok {
			t.Errorf("unexpected member %q", base)
			continue
		}
		if zf.Method != wantMethod {
			t.Errorf("member %s method = %d, want %d", base, zf.Method, wantMethod)
		}
		rc, err := zf.Open()
		if err != nil {
			t.Errorf("open %s: %v", base, err)
			continue
		}
		got, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Errorf("read %s: %v", base, err)
			continue
		}
		if !bytes.Equal(got, want) {
			t.Errorf("member %s bytes differ (%d vs %d)", base, len(got), len(want))
		}
		if zf.CRC32 != crc32.ChecksumIEEE(want) {
			t.Errorf("member %s CRC32 = %d, want %d", base, zf.CRC32, crc32.ChecksumIEEE(want))
		}
	}
}

func makeTarArchive(t testing.TB, path string, gz bool, prefix string, files map[string][]byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	var w io.Writer = f
	var gzw *gzip.Writer
	if gz {
		gzw = gzip.NewWriter(f)
		w = gzw
	}
	tw := tar.NewWriter(w)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		data := files[name]
		hdr := &tar.Header{Name: prefix + name, Mode: 0o644, Size: int64(len(data)), ModTime: time.Unix(0, 0)}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if gzw != nil {
		if err := gzw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPack(t *testing.T) {
	srcDir, expected := packFixture(t)
	// Every file the guide's load step reads from an export must be kept: the
	// metric chunk answers (including the controller's -own variants), the
	// window description and the scaling policy.
	for _, name := range []string{
		"m_counter_total.1700000000.json", "m_gauge.1700000000.json",
		"m_gauge-own.1700000000.json", "window.txt", "policy.yaml",
		"window.export.txt", "epp-config.yaml", "restarts.txt",
	} {
		if _, ok := expected[name]; !ok {
			t.Errorf("pack does not keep %s, which an export needs", name)
		}
	}
	for _, name := range []string{
		"epp-config.sim.yaml",
		"._m_counter_total.1700000000.json", "._policy.yaml", "README.txt",
	} {
		if _, ok := expected[name]; ok {
			t.Errorf("pack keeps %s, which is not an export file", name)
		}
	}
	tmp := t.TempDir()

	// Default: zstd at the best level.
	zstdOut := filepath.Join(tmp, "out-zstd.zip")
	if rc := runPack([]string{"--in", srcDir, "--out", zstdOut, "--workers", "2"}); rc != 0 {
		t.Fatalf("pack zstd exit %d", rc)
	}
	verifyPackedZip(t, zstdOut, expected, zstd.ZipMethodWinZip)

	// Existing --out is refused without --force, overwritten with --force.
	if rc := runPack([]string{"--in", srcDir, "--out", zstdOut, "--workers", "1"}); rc == 0 {
		t.Errorf("pack overwrote existing --out without --force")
	}
	if rc := runPack([]string{"--in", srcDir, "--out", zstdOut, "--force", "--workers", "1"}); rc != 0 {
		t.Errorf("pack --force exit %d", rc)
	}
	verifyPackedZip(t, zstdOut, expected, zstd.ZipMethodWinZip)

	// Deflate with a level.
	defOut := filepath.Join(tmp, "out-deflate.zip")
	if rc := runPack([]string{"--in", srcDir, "--out", defOut, "--method", "deflate", "--level", "6", "--workers", "3"}); rc != 0 {
		t.Fatalf("pack deflate exit %d", rc)
	}
	verifyPackedZip(t, defOut, expected, zip.Deflate)

	// Pack from a .tgz with planner-export/ members and skipped files.
	tgzFiles := map[string][]byte{}
	for k, v := range expected {
		tgzFiles[k] = v
	}
	tgzFiles["epp-config.sim.yaml"] = []byte("sim\n")
	tgz := filepath.Join(tmp, "in.tgz")
	makeTarArchive(t, tgz, true, "planner-export/", tgzFiles)
	tgzOut := filepath.Join(tmp, "from-tgz.zip")
	if rc := runPack([]string{"--in", tgz, "--out", tgzOut, "--method", "deflate", "--workers", "2"}); rc != 0 {
		t.Fatalf("pack from tgz exit %d", rc)
	}
	verifyPackedZip(t, tgzOut, expected, zip.Deflate)

	// Pack from a .tar (no gzip, no directory prefix).
	tarPath := filepath.Join(tmp, "in.tar")
	makeTarArchive(t, tarPath, false, "", tgzFiles)
	tarOut := filepath.Join(tmp, "from-tar.zip")
	if rc := runPack([]string{"--in", tarPath, "--out", tarOut, "--method", "zstd", "--workers", "2"}); rc != 0 {
		t.Fatalf("pack from tar exit %d", rc)
	}
	verifyPackedZip(t, tarOut, expected, zstd.ZipMethodWinZip)

	// Verify helper checks bytes and CRCs against the source, and catches a
	// missing member.
	if n, err := verifyPackedArchive(zstdOut, srcDir); err != nil || n != len(expected) {
		t.Errorf("verifyPackedArchive(dir) = %d, %v; want %d, nil", n, err, len(expected))
	}
	if n, err := verifyPackedArchive(tgzOut, tgz); err != nil || n != len(expected) {
		t.Errorf("verifyPackedArchive(tgz) = %d, %v; want %d, nil", n, err, len(expected))
	}
	// Removing a source file makes verification fail.
	partial := t.TempDir()
	for k, v := range expected {
		if err := os.WriteFile(filepath.Join(partial, k), v, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(partial, "m_gauge.1700000000.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyPackedArchive(zstdOut, partial); err == nil {
		t.Errorf("verifyPackedArchive accepted a zip with extra members")
	}
}

// runPackCaptureStderr runs runPack with stderr captured.
func runPackCaptureStderr(t *testing.T, args []string) (int, string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	rc := runPack(args)
	os.Stderr = old
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	return rc, string(out)
}

func TestPackNothingKeptRefused(t *testing.T) {
	tmp := t.TempDir()
	empty := filepath.Join(tmp, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	// The parent of a planner-export folder: directory input is not recursive.
	parent := filepath.Join(tmp, "parent")
	if err := os.MkdirAll(filepath.Join(parent, "planner-export"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "planner-export", "m_gauge.1700000000.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		in   string
	}{
		{"empty directory", empty},
		{"parent folder", parent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(tmp, tc.name+".zip")
			rc, stderr := runPackCaptureStderr(t, []string{"--in", tc.in, "--out", out, "--workers", "1"})
			if rc == 0 {
				t.Errorf("pack of %s exited 0, want non-zero", tc.in)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("pack of %s left output %s behind (stat err %v)", tc.in, out, err)
			}
			if !strings.Contains(stderr, tc.in) || !strings.Contains(stderr, "no export files found") {
				t.Errorf("pack of %s stderr = %q, want input path and \"no export files found\"", tc.in, stderr)
			}
		})
	}
}

func TestPackSkippedFilesNamedAndJSONRefused(t *testing.T) {
	startSec := synthT0Ms / 1000
	mkDir := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		writeExportFile(t, dir, "m_gauge", startSec, []synthSeries{{
			Labels:  map[string]string{"pod": "p1"},
			Samples: []synthSample{{T: synthT0Ms, V: 1}},
		}})
		return dir
	}
	t.Run("skipped files are named", func(t *testing.T) {
		dir := mkDir(t)
		writeRawMember(t, dir, "README.txt", []byte("hello"))
		writeRawMember(t, dir, "epp-config.sim.yaml", []byte("sim\n"))
		writeRawMember(t, dir, "._m_gauge.1700000000.json", []byte("junk"))
		out := filepath.Join(t.TempDir(), "out.zip")
		rc, stderr := runPackCaptureStderr(t, []string{"--in", dir, "--out", out, "--workers", "1"})
		if rc != 0 {
			t.Fatalf("pack exit %d, stderr %s", rc, stderr)
		}
		for _, want := range []string{
			"skipped README.txt (5 bytes): not an export file",
			"skipped epp-config.sim.yaml (4 bytes): not an export file",
			"skipped ._m_gauge.1700000000.json (4 bytes): macOS AppleDouble file",
		} {
			if !strings.Contains(stderr, want) {
				t.Errorf("pack stderr missing %q:\n%s", want, stderr)
			}
		}
	})
	for _, name := range []string{"notes.json", "m.gauge.1700000000.json", "m_gauge.1700000900.JSON", "m_gauge.1700000900.json.gz"} {
		t.Run("refuses "+name, func(t *testing.T) {
			dir := mkDir(t)
			writeRawMember(t, dir, name, []byte("{}"))
			out := filepath.Join(t.TempDir(), "out.zip")
			rc, stderr := runPackCaptureStderr(t, []string{"--in", dir, "--out", out, "--workers", "1"})
			if rc == 0 {
				t.Fatalf("pack succeeded while skipping %s", name)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("pack left output zip %s behind (stat err %v)", out, err)
			}
			if !strings.Contains(stderr, name) || !strings.Contains(stderr, "refusing to drop") {
				t.Errorf("pack stderr = %q, want %s named and refused", stderr, name)
			}
		})
	}
}

func TestPackVerificationFailureRemovesZip(t *testing.T) {
	startSec := synthT0Ms / 1000
	dir := t.TempDir()
	writeExportFile(t, dir, "m_gauge", startSec, []synthSeries{{
		Labels:  map[string]string{"pod": "p1"},
		Samples: []synthSample{{T: synthT0Ms, V: 1}},
	}})
	out := filepath.Join(t.TempDir(), "out.zip")
	orig := packVerify
	packVerify = func(string, packStats) error { return errors.New("simulated verification mismatch") }
	defer func() { packVerify = orig }()
	rc, stderr := runPackCaptureStderr(t, []string{"--in", dir, "--out", out, "--workers", "1"})
	if rc == 0 {
		t.Fatalf("pack succeeded despite verification failure")
	}
	if !strings.Contains(stderr, "simulated verification mismatch") {
		t.Errorf("stderr = %q, want verification error", stderr)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("pack left output zip %s behind after verification failure", out)
	}
}

func TestPackVerificationDetectsMismatch(t *testing.T) {
	dir, _ := packFixture(t)
	out := filepath.Join(t.TempDir(), "out.zip")
	if rc := runPack([]string{"--in", dir, "--out", out, "--workers", "1"}); rc != 0 {
		t.Fatalf("pack exit %d", rc)
	}
	// Re-run verification with tampered source measurements.
	stats, err := packMeasureSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyPackOutput(out, stats); err != nil {
		t.Fatalf("verifyPackOutput on matching stats: %v", err)
	}
	bad := stats
	bad.keptFiles = append([]keptFile(nil), stats.keptFiles...)
	for i := range bad.keptFiles {
		if bad.keptFiles[i].metric && bad.keptFiles[i].hasSamples {
			bad.keptFiles[i].maxT++
			break
		}
	}
	if err := verifyPackOutput(out, bad); err == nil || !strings.Contains(err.Error(), "differ from source") {
		t.Errorf("verifyPackOutput with tampered extents = %v, want mismatch error", err)
	}
	bad2 := stats
	bad2.keptFiles = append([]keptFile(nil), stats.keptFiles...)
	bad2.keptFiles[0].size++
	if err := verifyPackOutput(out, bad2); err == nil || !strings.Contains(err.Error(), "size") {
		t.Errorf("verifyPackOutput with tampered size = %v, want size mismatch error", err)
	}
}

// packMeasureSource runs the same source measurements feedPack performs,
// for verification tests.
func packMeasureSource(dir string) (packStats, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return packStats{}, err
	}
	var st packStats
	for _, e := range entries {
		if e.IsDir() || !packKeep(e.Name()) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return packStats{}, err
		}
		kf := keptFile{base: e.Name(), size: int64(len(data)), metric: packMetricRe.MatchString(e.Name())}
		if kf.metric {
			res, err := parseMemberStream(bytes.NewReader(data), streamOptions{wantLabels: true, wantExtent: true})
			if err != nil {
				return packStats{}, err
			}
			kf.metricName = res.Metric
			kf.series = res.SeriesCount
			kf.samples = res.SampleCount
			kf.minT, kf.maxT = res.MinT, res.MaxT
			kf.hasSamples = res.HasSamples
		}
		st.keptFiles = append(st.keptFiles, kf)
	}
	return st, nil
}

func TestPackConfigLevels(t *testing.T) {
	cfg, err := resolvePackConfig("zstd", "", 4)
	if err != nil || cfg.method != zstd.ZipMethodWinZip || cfg.zstdLevel != zstd.SpeedBestCompression {
		t.Errorf("zstd default = %+v, %v; want best", cfg, err)
	}
	cases := []struct {
		method, level string
		wantErr       bool
		wantLevel     zstd.EncoderLevel
		wantDeflate   int
	}{
		{"zstd", "fastest", false, zstd.SpeedFastest, 0},
		{"zstd", "default", false, zstd.SpeedDefault, 0},
		{"zstd", "better", false, zstd.SpeedBetterCompression, 0},
		{"zstd", "best", false, zstd.SpeedBestCompression, 0},
		{"zstd", "1", false, zstd.SpeedFastest, 0},
		{"zstd", "4", false, zstd.SpeedDefault, 0},
		{"zstd", "9", false, zstd.SpeedBetterCompression, 0},
		{"zstd", "12", false, zstd.SpeedBestCompression, 0},
		{"zstd", "nope", true, 0, 0},
		{"deflate", "", false, 0, -1},
		{"deflate", "6", false, 0, 6},
		{"deflate", "10", true, 0, 0},
		{"brotli", "", true, 0, 0},
	}
	for _, tc := range cases {
		cfg, err := resolvePackConfig(tc.method, tc.level, 2)
		if (err != nil) != tc.wantErr {
			t.Errorf("resolvePackConfig(%s,%s) err = %v, wantErr %v", tc.method, tc.level, err, tc.wantErr)
			continue
		}
		if tc.wantErr {
			continue
		}
		if tc.method == "zstd" && cfg.zstdLevel != tc.wantLevel {
			t.Errorf("resolvePackConfig(%s,%s) level = %s, want %s", tc.method, tc.level, cfg.zstdLevel, tc.wantLevel)
		}
		if tc.method == "deflate" && cfg.deflateLevel != tc.wantDeflate {
			t.Errorf("resolvePackConfig(deflate,%s) level = %d, want %d", tc.level, cfg.deflateLevel, tc.wantDeflate)
		}
	}
}

// verifyPackedArchive checks every member of zipPath against sourcePath
// (a directory, .tgz, .tar.gz or .tar): the same kept file set, equal bytes
// and equal CRC32. It streams member by member so memory stays small.
func verifyPackedArchive(zipPath, sourcePath string) (int, error) {
	zf, err := os.Open(zipPath)
	if err != nil {
		return 0, err
	}
	defer zf.Close()
	st, err := zf.Stat()
	if err != nil {
		return 0, err
	}
	zr, err := zip.NewReader(zf, st.Size())
	if err != nil {
		return 0, err
	}
	zr.RegisterDecompressor(zstd.ZipMethodWinZip, zstd.ZipDecompressor())
	zr.RegisterDecompressor(zstd.ZipMethodPKWare, zstd.ZipDecompressor())
	members := map[string]*zip.File{}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") {
			continue
		}
		if !strings.HasPrefix(f.Name, "planner-export/") {
			return 0, fmt.Errorf("zip member %q is not under planner-export/", f.Name)
		}
		base := strings.TrimPrefix(f.Name, "planner-export/")
		if _, dup := members[base]; dup {
			return 0, fmt.Errorf("duplicate zip member %q", base)
		}
		members[base] = f
	}
	count := 0
	checkOne := func(base string, src io.Reader) error {
		zmember, ok := members[base]
		if !ok {
			return fmt.Errorf("zip is missing member %q", base)
		}
		rc, err := zmember.Open()
		if err != nil {
			return err
		}
		defer rc.Close()
		h := crc32.NewIEEE()
		srcBuf := make([]byte, 64*1024)
		zipBuf := make([]byte, 64*1024)
		var nSrc int64
		for {
			n, errSrc := io.ReadFull(src, srcBuf)
			if n > 0 {
				h.Write(srcBuf[:n])
				nSrc += int64(n)
				zn, errZip := io.ReadFull(rc, zipBuf[:n])
				if errZip != nil && errZip != io.EOF && errZip != io.ErrUnexpectedEOF {
					return errZip
				}
				if zn != n || !bytes.Equal(srcBuf[:n], zipBuf[:zn]) {
					return fmt.Errorf("member %q bytes differ from source at offset %d", base, nSrc-int64(n))
				}
			}
			if errSrc == io.EOF || errSrc == io.ErrUnexpectedEOF {
				if n == 0 || errSrc == io.EOF {
					// Ensure the zip member has no extra bytes.
					var extra [1]byte
					en, _ := rc.Read(extra[:])
					if en != 0 {
						return fmt.Errorf("zip member %q has trailing bytes", base)
					}
					break
				}
				// Short read: check completion on next iteration.
				continue
			}
			if errSrc != nil {
				return errSrc
			}
		}
		if uint64(nSrc) != zmember.UncompressedSize64 {
			return fmt.Errorf("member %q size %d != zip header %d", base, nSrc, zmember.UncompressedSize64)
		}
		if h.Sum32() != zmember.CRC32 {
			return fmt.Errorf("member %q CRC32 %d != zip header %d", base, h.Sum32(), zmember.CRC32)
		}
		delete(members, base)
		count++
		return nil
	}

	info, err := os.Stat(sourcePath)
	if err != nil {
		return 0, err
	}
	if info.IsDir() {
		entries, err := os.ReadDir(sourcePath)
		if err != nil {
			return 0, err
		}
		for _, e := range entries {
			if e.IsDir() || !packKeep(e.Name()) {
				continue
			}
			f, err := os.Open(filepath.Join(sourcePath, e.Name()))
			if err != nil {
				return 0, err
			}
			err = checkOne(e.Name(), f)
			f.Close()
			if err != nil {
				return 0, err
			}
		}
	} else {
		f, err := os.Open(sourcePath)
		if err != nil {
			return 0, err
		}
		defer f.Close()
		var r io.Reader = f
		lower := strings.ToLower(sourcePath)
		var gz *gzip.Reader
		if strings.HasSuffix(lower, ".tgz") || strings.HasSuffix(lower, ".tar.gz") {
			gz, err = gzip.NewReader(f)
			if err != nil {
				return 0, err
			}
			defer gz.Close()
			r = gz
		}
		tr := tar.NewReader(r)
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return 0, err
			}
			if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != 0 {
				continue
			}
			base := filepath.Base(hdr.Name)
			if !packKeep(base) {
				continue
			}
			if err := checkOne(base, tr); err != nil {
				return 0, err
			}
		}
	}
	if len(members) > 0 {
		extra := make([]string, 0, len(members))
		for n := range members {
			extra = append(extra, n)
		}
		sort.Strings(extra)
		return count, fmt.Errorf("zip has %d extra member(s): %s", len(extra), strings.Join(extra, ", "))
	}
	return count, nil
}

// TestVerifyPackedArchive is opt-in: it verifies a real packed archive
// against its source when EXPORT_PROM_VERIFY_ZIP and
// EXPORT_PROM_VERIFY_SOURCE are set.
func TestVerifyPackedArchive(t *testing.T) {
	zipPath := os.Getenv("EXPORT_PROM_VERIFY_ZIP")
	srcPath := os.Getenv("EXPORT_PROM_VERIFY_SOURCE")
	if zipPath == "" || srcPath == "" {
		t.Skip("set EXPORT_PROM_VERIFY_ZIP and EXPORT_PROM_VERIFY_SOURCE to verify a packed archive")
	}
	n, err := verifyPackedArchive(zipPath, srcPath)
	if err != nil {
		t.Fatalf("verifyPackedArchive: %v", err)
	}
	t.Logf("verified %d members of %s against %s (bytes and CRC32 equal)", n, zipPath, srcPath)
}
