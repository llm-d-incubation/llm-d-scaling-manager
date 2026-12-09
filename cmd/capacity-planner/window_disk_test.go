package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// cachedSources is liveSources keeping its windows in dir.
func cachedSources(prom string, now *time.Time, warn io.Writer, dir string) (*servedSources, http.Handler) {
	src := liveSources(prom, now, warn)
	src.cacheDir = dir
	return src, whatifapi.New(whatifapi.Config{Resolver: src}).Handler()
}

// windowFiles is the window files in dir.
func windowFiles(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.json.gz"))
	require.NoError(t, err)
	return files
}

// A second process on the same cache directory reads the cached window and
// asks Prometheus only for the cycles since its end; the recording it
// generates is the full read's. Without the cache it reads the window in
// full.
func TestWindowCache_ARestartReadsOnlyTheGap(t *testing.T) {
	p := newSlowProm(t, 0, "", false)
	dir := t.TempDir()
	now := sweepLiveNow.Add(-10 * time.Minute)
	_, h := cachedSources(p.url(), &now, io.Discard, dir)
	code, body, first := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	require.Len(t, windowFiles(t, dir), 1, "the window is kept on disk")
	n := len(p.data.Requests())

	now = sweepLiveNow
	src, h2 := cachedSources(p.url(), &now, io.Discard, dir)
	code, body, next := askLive(t, h2)
	require.Equal(t, http.StatusOK, code, string(body))
	tail := rangeQueries(p.data, n)
	require.NotEmpty(t, tail)
	for _, r := range tail {
		assert.True(t, r.Start.After(*first.Source.To), "a restart asked %s from %s, at or before the cached end %s", r.Query, r.Start, first.Source.To)
	}
	r := next.Source.Read
	require.NotNil(t, r)
	assert.True(t, r.FromDisk, "the held window came from disk")
	assert.InDelta(t, next.Source.To.Sub(*first.Source.To).Seconds(), r.FetchedSeconds, 0.01, "%+v", r)
	assert.InDelta(t, first.Source.To.Sub(*next.Source.From).Seconds(), r.CachedSeconds, 0.01, "%+v", r)
	assert.Positive(t, r.CacheAgeSeconds)

	// The restart learns from the first read's anchor: the control reads
	// the same span in full.
	require.NotNil(t, next.Source.Learned)
	anchor := next.Source.Learned.From
	require.Equal(t, *first.Source.From, anchor)
	q := newSlowProm(t, 0, "", false)
	full, hf := cachedSources(q.url(), &now, io.Discard, "")
	code, body = apiPost(t, hf, "/v1/inputs", whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{
		Kind: whatifapi.SourcePrometheus, From: anchor.Format(time.RFC3339Nano), To: next.Source.To.Format(time.RFC3339Nano)}})
	require.Equal(t, http.StatusOK, code, string(body))
	a, _ := src.windows.get(sweepNS, anchor, *next.Source.To)
	b, _ := full.windows.get(sweepNS, anchor, *next.Source.To)
	require.NotEmpty(t, a)
	assert.True(t, bytes.Equal(a, b), "the restarted window's recording is the full read's")
	assert.Empty(t, windowFiles(t, filepath.Join(dir, "none")))
	for _, r := range rangeQueries(q.data, 0) {
		if !r.Start.After(*first.Source.To) {
			return
		}
	}
	t.Error("the control without a cache read nothing before the cached end: the check above proves nothing")
}

// A cache file that does not read back is dropped, with a line that says
// so, and the window is read in full and kept again.
func TestWindowCache_ACorruptFileIsAFullRead(t *testing.T) {
	p := newSlowProm(t, 0, "", false)
	dir := t.TempDir()
	now := sweepLiveNow.Add(-10 * time.Minute)
	_, h := cachedSources(p.url(), &now, io.Discard, dir)
	code, body, _ := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	files := windowFiles(t, dir)
	require.Len(t, files, 1)
	for name, content := range map[string][]byte{"not gzip": []byte("not a window"), "truncated": nil} {
		t.Run(name, func(t *testing.T) {
			if content == nil {
				b, err := os.ReadFile(files[0])
				require.NoError(t, err)
				content = b[:len(b)/2]
			}
			require.NoError(t, os.WriteFile(files[0], content, 0o600))
			n := len(p.data.Requests())
			var warn bytes.Buffer
			later := now.Add(2 * time.Minute)
			_, h2 := cachedSources(p.url(), &later, &warn, dir)
			code, body, in := askLive(t, h2)
			require.Equal(t, http.StatusOK, code, string(body))
			assert.Contains(t, warn.String(), "dropped", "the drop is said")
			require.NotNil(t, in.Source.Read)
			assert.Zero(t, in.Source.Read.CachedSeconds, "read in full")
			// In full from the anchor the window learns from.
			require.NotNil(t, in.Source.Learned)
			full := false
			for _, r := range rangeQueries(p.data, n) {
				full = full || r.Start.Equal(in.Source.Learned.From)
			}
			assert.True(t, full, "a range query over the whole window")
			_, err := readWindowFile(files[0], p.url(), sweepNS)
			assert.NoError(t, err, "and the window is kept again, whole")
		})
	}
}

// The cache files hold the metrics and never the Grafana session, the old
// value or the rotated one, nor the data source's path; on Linux they are
// owner-only, in an owner-only directory. What is kept is pruned to the
// window read.
func TestWindowCache_HoldsNoSecretAndIsPrivate(t *testing.T) {
	p := newSlowProm(t, 0, "/api/datasources/proxy/uid/ds-secret-uid", true)
	p.rotateTo, p.rotateAt = testRotatedSession, 3
	work := t.TempDir()
	cookie := filepath.Join(work, "cookie")
	require.NoError(t, os.WriteFile(cookie, []byte(testFirstSession), 0o600))
	dir := filepath.Join(work, "cache", "windows")
	now := sweepLiveNow.Add(-10 * time.Minute)
	var warn bytes.Buffer
	src, h := cachedSources(p.url(), &now, &warn, dir)
	src.window.cookieFile, src.window.insecure = cookie, true
	code, body, _ := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body)+warn.String())
	now = sweepLiveNow
	code, body, next := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body)+warn.String())

	files := windowFiles(t, dir)
	require.Len(t, files, 1)
	var all []byte
	require.NoError(t, filepath.Walk(dir, func(path string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		b, err := readMaybeGzipped(path)
		all = append(all, b...)
		return err
	}))
	require.Contains(t, string(all), "kv_cache_usage", "the files hold the metrics")
	for _, secret := range []string{testFirstSession, testRotatedSession, "ds-secret-uid", "proxy/uid", "grafana_session"} {
		assert.NotContains(t, string(all), secret)
	}
	w, err := readWindowFile(files[0], p.url(), sweepNS)
	require.NoError(t, err)
	require.NotEmpty(t, w.Ranges)
	// Kept from the anchor the window learns from, the start of the first
	// window read here.
	require.NotNil(t, next.Source.Learned)
	anchor := next.Source.Learned.From
	require.True(t, anchor.Before(*next.Source.From), "the anchor %s is before the window shown %s", anchor, next.Source.From)
	for _, r := range w.Ranges {
		assert.False(t, r.From.Before(anchor), "%s kept from %s, before the anchor %s", r.Query, r.From, anchor)
		assert.Equal(t, *next.Source.To, r.To)
	}
	if runtime.GOOS != "linux" {
		return
	}
	for _, path := range []string{dir, files[0]} {
		fi, err := os.Stat(path)
		require.NoError(t, err)
		want := os.FileMode(0o600)
		if fi.IsDir() {
			want = 0o700
		}
		assert.Equal(t, want, fi.Mode().Perm(), path)
	}
	assert.False(t, strings.Contains(warn.String(), "not written"), warn.String())
}
