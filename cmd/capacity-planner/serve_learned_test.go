package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// exportState is GET /v1/state/export of h: its code, body and headers.
func exportState(t *testing.T, h http.Handler) (int, []byte, http.Header) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/state/export", nil))
	return rec.Code, rec.Body.Bytes(), rec.Header()
}

// importState is POST /v1/state/import of file to h, for model ("" any):
// its code and body.
func importState(t *testing.T, h http.Handler, file []byte, model string) (int, []byte) {
	t.Helper()
	path := "/v1/state/import"
	if model != "" {
		path += "?model=" + model
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(file))
	req.Header.Set("Content-Type", "application/gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// withoutRead is in as JSON without how its window was read and what it
// learned from: what two reads of the same window must agree on.
func withoutRead(t *testing.T, in whatifapi.InputsResponse) string {
	t.Helper()
	in.Source.Read, in.Source.Learned = nil, nil
	b, err := json.Marshal(in)
	require.NoError(t, err)
	return string(b)
}

// sweepEarlier is a clock 10 minutes before sweepLiveNow: a first read
// whose window the read at sweepLiveNow extends.
var sweepEarlier = sweepLiveNow.Add(-10 * time.Minute)

// A read of the live window after an earlier one feeds the state only the
// cycles since; its answer is a cold replay's from the same anchor, byte
// for byte.
func TestServeLearned_AWarmReadIsAColdRefit(t *testing.T) {
	p := newSlowProm(t, 20*time.Millisecond, "", false)
	now := sweepEarlier
	src := liveSources(p.url(), &now, io.Discard)
	h := whatifapi.New(whatifapi.Config{Resolver: src}).Handler()
	code, body, first := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	require.NotNil(t, first.Source.Learned)
	assert.False(t, first.Source.Learned.Warm, "the first read learns cold")
	assert.Equal(t, first.Source.Learned.FoldsAt, first.Source.Learned.Cycles)

	now = sweepLiveNow
	start := time.Now()
	code, body, warm := askLive(t, h)
	warmTook := time.Since(start)
	require.Equal(t, http.StatusOK, code, string(body))
	l := warm.Source.Learned
	require.NotNil(t, l)
	assert.True(t, l.Warm, "%+v", l)
	assert.Equal(t, whatifapi.LearnedFromMemory, l.Origin)
	assert.Equal(t, first.Source.Learned.From, l.From, "the anchor stays")
	assert.Equal(t, sweepSteps, l.Cycles, "every cycle from the anchor")
	assert.Equal(t, first.Source.Learned.FoldsAt, l.FoldsAt, "the folds stay")
	assert.True(t, l.From.Before(*warm.Source.From), "learned from before the window shown")

	// A server that never read the window, given the same anchor, replays
	// the whole span.
	cold := liveSources(p.url(), &now, io.Discard)
	cold.lives.anchors = map[string]time.Time{windowKeyOf(p.url(), sweepNS): l.From}
	hc := whatifapi.New(whatifapi.Config{Resolver: cold}).Handler()
	start = time.Now()
	code, body, refit := askLive(t, hc)
	coldTook := time.Since(start)
	require.Equal(t, http.StatusOK, code, string(body))
	require.NotNil(t, refit.Source.Learned)
	assert.False(t, refit.Source.Learned.Warm)
	assert.Equal(t, l.From, refit.Source.Learned.From)
	assert.Equal(t, l.Cycles, refit.Source.Learned.Cycles)
	assert.Equal(t, withoutRead(t, refit), withoutRead(t, warm), "the warm read answers what a cold refit answers")
	t.Logf("cold refit of %d cycles %s; warm read %s (20 ms a request)", l.Cycles, coldTook, warmTook)
}

// A server started on a cache directory replays the learned state kept
// there before it answers: the first read is warm, from disk, asks
// Prometheus for no cycle the cache holds, and answers what a cold refit
// answers.
func TestServeLearned_AWarmStartReadsOnlyTheGap(t *testing.T) {
	p := newSlowProm(t, 20*time.Millisecond, "", false)
	dir := t.TempDir()
	now := sweepEarlier
	_, h := cachedSources(p.url(), &now, io.Discard, dir)
	code, body, first := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	states, err := filepath.Glob(filepath.Join(dir, "*"+learnedFileExt))
	require.NoError(t, err)
	require.Len(t, states, 1, "the learned state is kept beside the window")
	n := len(p.data.Requests())

	now = sweepLiveNow
	var warn bytes.Buffer
	_, h2 := cachedSources(p.url(), &now, &warn, dir)
	start := time.Now()
	code, body, next := askLive(t, h2)
	warmTook := time.Since(start)
	require.Equal(t, http.StatusOK, code, string(body))
	l := next.Source.Learned
	require.NotNil(t, l)
	assert.True(t, l.Warm, "%+v", l)
	assert.Equal(t, whatifapi.LearnedFromDisk, l.Origin)
	assert.Equal(t, first.Source.Learned.From, l.From)
	assert.Equal(t, sweepSteps, l.Cycles)
	assert.Contains(t, warn.String(), "warm from disk")
	tail := rangeQueries(p.data, n)
	require.NotEmpty(t, tail)
	for _, r := range tail {
		assert.True(t, r.Start.After(*first.Source.To), "a warm start asked %s from %s, at or before the cached end %s", r.Query, r.Start, first.Source.To)
	}

	q := newSlowProm(t, 20*time.Millisecond, "", false)
	cold := liveSources(q.url(), &now, io.Discard)
	cold.lives.anchors = map[string]time.Time{windowKeyOf(q.url(), sweepNS): l.From}
	start = time.Now()
	code, body, refit := askLive(t, whatifapi.New(whatifapi.Config{Resolver: cold}).Handler())
	coldTook := time.Since(start)
	require.Equal(t, http.StatusOK, code, string(body))
	// The answers name their Prometheus: the control's is another port.
	refit.Source.Prometheus = next.Source.Prometheus
	assert.Equal(t, withoutRead(t, refit), withoutRead(t, next), "a warm start answers what a cold refit answers")
	t.Logf("cold start %s (%d range queries); warm start from disk %s (%d range queries, each past the cached end) (20 ms a request)",
		coldTook, len(rangeQueries(q.data, 0)), warmTook, len(tail))
}

// A state exported and imported into another server is exported again as
// the same bytes, and that server's next read is warm, from the import.
func TestServeLearned_ExportImportRoundTrips(t *testing.T) {
	p := newSlowProm(t, 0, "", false)
	now := sweepLiveNow
	src := liveSources(p.url(), &now, io.Discard)
	h := whatifapi.New(whatifapi.Config{Resolver: src}).Handler()
	code, _, _ := exportState(t, h)
	assert.Equal(t, http.StatusBadRequest, code, "nothing to export before a read")
	code, body, in := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	code, file, hdr := exportState(t, h)
	require.Equal(t, http.StatusOK, code, string(file))
	assert.Equal(t, "application/gzip", hdr.Get("Content-Type"))
	assert.Contains(t, hdr.Get("Content-Disposition"), "learned-state-"+sweepNS+"-")

	var warn bytes.Buffer
	b := liveSources(p.url(), &now, &warn)
	hb := whatifapi.New(whatifapi.Config{Resolver: b}).Handler()
	code, body = importState(t, hb, file, "")
	require.Equal(t, http.StatusOK, code, string(body)+warn.String())
	var info whatifapi.LearnedInfo
	require.NoError(t, json.Unmarshal(body, &info))
	assert.True(t, info.Warm)
	assert.Equal(t, whatifapi.LearnedFromImport, info.Origin)
	assert.Equal(t, in.Source.Learned.Cycles, info.Cycles)
	assert.Equal(t, in.Source.Learned.From, info.From)
	code, again, _ := exportState(t, hb)
	require.Equal(t, http.StatusOK, code, string(again))
	assert.True(t, bytes.Equal(file, again), "the state exported again is the same file (%d and %d bytes)", len(file), len(again))

	code, body, next := askLive(t, hb)
	require.Equal(t, http.StatusOK, code, string(body))
	require.NotNil(t, next.Source.Learned)
	assert.True(t, next.Source.Learned.Warm)
	assert.Equal(t, whatifapi.LearnedFromImport, next.Source.Learned.Origin)
	assert.Equal(t, withoutRead(t, in), withoutRead(t, next))
}

// A state file is refused when of another layout, planner, Prometheus,
// model, namespace or fleet, or learned too long ago: the import answers
// 400, says so on stderr, and the window then learns cold.
func TestServeLearned_ImportRefusesAnotherWindowsState(t *testing.T) {
	p := newSlowProm(t, 0, "", false)
	other := newSlowProm(t, 0, "", false)
	now := sweepLiveNow
	src := liveSources(p.url(), &now, io.Discard)
	h := whatifapi.New(whatifapi.Config{Resolver: src}).Handler()
	code, body, _ := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	code, file, _ := exportState(t, h)
	require.Equal(t, http.StatusOK, code, string(file))
	edited := func(edit func(*learnedFile)) []byte {
		lf, err := decodeLearned(bytes.NewReader(file))
		require.NoError(t, err)
		edit(lf)
		var b bytes.Buffer
		require.NoError(t, encodeLearned(lf, &b))
		return b.Bytes()
	}
	tooLate := now.Add(whatifapi.LearnedAnchorCap)
	cases := []struct {
		name, prom, model, want string
		file                    []byte
		at                      *time.Time
		version                 string
	}{
		{name: "not a state file", file: []byte("not gzip"), want: "not a state file"},
		{name: "layout", file: edited(func(lf *learnedFile) { lf.Schema = 2 }), want: "layout 2"},
		{name: "planner", file: file, version: "v0.0.0-other", want: "learned by planner"},
		{name: "prometheus", file: file, prom: other.url(), want: "not this server's Prometheus"},
		{name: "model", file: file, model: "another-model", want: "not another-model"},
		{name: "namespace", file: edited(func(lf *learnedFile) { lf.Namespace = "elsewhere" }), want: "does not read"},
		{name: "fleet", file: edited(func(lf *learnedFile) { lf.Fleet = []string{"m-other/decode"} }), want: "fleet"},
		{name: "cycles", file: edited(func(lf *learnedFile) { lf.Cycles++; lf.FoldsAt = lf.Cycles }), want: "cycles"},
		{name: "too old", file: file, at: &tooLate, want: "more than 6h0m0s ago"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.version != "" {
				was := learnedVersion
				learnedVersion = func() string { return c.version }
				t.Cleanup(func() { learnedVersion = was })
			}
			prom := p.url()
			if c.prom != "" {
				prom = c.prom
			}
			at := now
			if c.at != nil {
				at = *c.at
			}
			var warn bytes.Buffer
			b := liveSources(prom, &at, &warn)
			hb := whatifapi.New(whatifapi.Config{Resolver: b}).Handler()
			code, body := importState(t, hb, c.file, c.model)
			assert.Equal(t, http.StatusBadRequest, code, string(body))
			assert.Contains(t, string(body), c.want)
			assert.Contains(t, warn.String(), "learned state refused")
			assert.Empty(t, b.learned.entries, "nothing is kept of a state refused")
			if c.at != nil || c.prom != "" {
				// No window to read there: the sweep has no cycle then,
				// or the other Prometheus is another test's.
				return
			}
			code, body, in := askLive(t, hb)
			require.Equal(t, http.StatusOK, code, string(body))
			require.NotNil(t, in.Source.Learned)
			assert.False(t, in.Source.Learned.Warm, "learned cold")
		})
	}
}

// Neither the state file kept nor the one exported holds the Grafana
// session, the rotated one or the data source's path; the one kept is
// owner-only on Linux. Both hold the cluster's metrics as read.
func TestServeLearned_HoldsNoSecret(t *testing.T) {
	p := newSlowProm(t, 0, "/api/datasources/proxy/uid/ds-secret-uid", true)
	p.rotateTo, p.rotateAt = testRotatedSession, 3
	work := t.TempDir()
	cookie := filepath.Join(work, "cookie")
	require.NoError(t, os.WriteFile(cookie, []byte(testFirstSession), 0o600))
	dir := filepath.Join(work, "cache", "windows")
	now := sweepLiveNow
	var warn bytes.Buffer
	src, h := cachedSources(p.url(), &now, &warn, dir)
	src.window.cookieFile, src.window.insecure = cookie, true
	code, body, _ := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body)+warn.String())
	code, file, _ := exportState(t, h)
	require.Equal(t, http.StatusOK, code, string(file))
	states, err := filepath.Glob(filepath.Join(dir, "*"+learnedFileExt))
	require.NoError(t, err)
	require.Len(t, states, 1)
	kept, err := readMaybeGzipped(states[0])
	require.NoError(t, err)
	exported, err := readMaybeGzipped(writeTemp(t, file))
	require.NoError(t, err)
	for name, b := range map[string][]byte{"kept": kept, "exported": exported} {
		require.Contains(t, string(b), "m-dec-7c9d-0", "the %s state holds the metrics as read", name)
		for _, secret := range []string{testFirstSession, testRotatedSession, "ds-secret-uid", "proxy/uid", "grafana_session"} {
			assert.NotContains(t, string(b), secret, "the %s state", name)
		}
	}
	if runtime.GOOS == "linux" {
		fi, err := os.Stat(states[0])
		require.NoError(t, err)
		assert.Zero(t, fi.Mode().Perm()&0o077, "the state file is %v, not owner-only", fi.Mode().Perm())
	}
}

// writeTemp is b in a file of its own.
func writeTemp(t *testing.T, b []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.gz")
	require.NoError(t, os.WriteFile(path, b, 0o600))
	return path
}

// longStep and longSteps are a sweep of 8 hours at one step a minute.
const (
	longStep  = time.Minute
	longSteps = 480
)

// longProm is the sweep's Prometheus over 8 hours at one step a minute.
func longProm(t *testing.T) *slowProm {
	t.Helper()
	stepOf := func(at time.Time) (int, bool) {
		d := at.Sub(sweepFrom)
		if d < 0 || d%longStep != 0 {
			return 0, false
		}
		return int(d / longStep), d/longStep < longSteps
	}
	p := &slowProm{data: sweepServerOn(t, inferenceengine.EngineVLLM, stepOf)}
	p.front = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.front.Close)
	return p
}

// The anchor stays while the window's end is within 6 h of it, and what is
// held of the window is kept from it; past 6 h it moves to the start of
// the window shown, the state is learned again from there, and what is
// held before it goes.
func TestServeLearned_TheAnchorMovesAtSixHours(t *testing.T) {
	p := longProm(t)
	// The window ends 30 s back, on the step grid: an hour from the
	// sweep's first minute.
	now := sweepFrom.Add(61*time.Minute + 30*time.Second)
	src := liveSources(p.url(), &now, io.Discard)
	src.window.step = longStep
	h := whatifapi.New(whatifapi.Config{Resolver: src}).Handler()
	code, body, first := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	anchor := first.Source.Learned.From
	require.Equal(t, *first.Source.From, anchor)
	held := src.heldWindowOf(p.url(), sweepNS)
	heldFrom := func() time.Time {
		held.mu.Lock()
		defer held.mu.Unlock()
		var lo time.Time
		for _, r := range held.ranges {
			if lo.IsZero() || r.From.Before(lo) {
				lo = r.From
			}
		}
		return lo
	}

	// A read of a window that names its ends, later than the anchor,
	// prunes nothing the anchor's span needs.
	later := anchor.Add(30 * time.Minute)
	code, body = apiPost(t, h, "/v1/inputs", whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{
		Kind: whatifapi.SourcePrometheus, From: later.Format(time.RFC3339Nano), To: first.Source.To.Format(time.RFC3339Nano)}})
	require.Equal(t, http.StatusOK, code, string(body))
	assert.Equal(t, anchor, heldFrom(), "the window is still held from the anchor")

	now = now.Add(whatifapi.LearnedAnchorCap - time.Hour)
	code, body, at6 := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	require.Equal(t, whatifapi.LearnedAnchorCap, at6.Source.To.Sub(anchor), "the window ends 6 h past the anchor")
	assert.True(t, at6.Source.Learned.Warm)
	assert.Equal(t, anchor, at6.Source.Learned.From, "the anchor stays at 6 h")
	assert.Equal(t, 361, at6.Source.Learned.Cycles)
	assert.Equal(t, time.Hour, at6.Source.To.Sub(*at6.Source.From), "the window shown is the last hour")
	assert.Equal(t, anchor, heldFrom(), "the window is held from the anchor")

	now = now.Add(longStep)
	code, body, past := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	l := past.Source.Learned
	assert.False(t, l.Warm, "learned again")
	assert.Equal(t, *past.Source.From, l.From, "the anchor moved to the start of the window shown")
	assert.Equal(t, 61, l.Cycles)
	assert.Equal(t, l.FoldsAt, l.Cycles, "and the folds with it")
	assert.Equal(t, l.From, heldFrom(), "what is held before the new anchor goes")
}

// The self-check's folds are cut once, when the anchor is set, on the span
// learned then: reads of the window as it grows resolve the same folds,
// scored on the same span, until the anchor moves.
func TestServeLearned_TheFoldsStayUntilTheAnchorMoves(t *testing.T) {
	p := longProm(t)
	now := sweepFrom.Add(61*time.Minute + 30*time.Second)
	src := liveSources(p.url(), &now, io.Discard)
	src.window.step = longStep
	// Learned over 2 h at most, so that the anchor moves within the sweep.
	src.learnCap = 2 * time.Hour
	on := true
	type folds struct {
		cycles []int
		at     []time.Time
		key    string
		span   int
		info   whatifapi.LearnedInfo
	}
	read := func() folds {
		t.Helper()
		res, err := src.Resolve(t.Context(), whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{Kind: whatifapi.SourcePrometheus}, SelfCheck: &on})
		require.NoError(t, err)
		require.NotEmpty(t, res.Folds, "folds read")
		require.NotNil(t, res.Check, "scored on the anchor's span")
		require.NotNil(t, res.Inputs.Source.Learned)
		var f folds
		// The folds come in no order (foldFits reads a map).
		fits := slices.Clone(res.Folds)
		slices.SortFunc(fits, func(a, b whatifapi.FoldFit) int { return a.Cycle - b.Cycle })
		for _, x := range fits {
			f.cycles, f.at = append(f.cycles, x.Cycle), append(f.at, x.At)
		}
		f.key, f.span, f.info = res.Check.Key, len(res.Check.Series), *res.Inputs.Source.Learned
		return f
	}
	first := read()
	assert.Equal(t, 61, first.info.Cycles)
	assert.Equal(t, 61, first.span, "scored on the cycles learned when the anchor was set")
	assert.Equal(t, whatifapi.SelfCheckCycles(61), first.cycles)

	now = now.Add(30 * time.Minute)
	grown := read()
	require.True(t, grown.info.Warm)
	assert.Equal(t, 91, grown.info.Cycles)
	assert.Equal(t, first.info.From, grown.info.From)
	assert.Equal(t, first.info.FoldsAt, grown.info.FoldsAt)
	assert.Equal(t, first.cycles, grown.cycles, "the folds stay while the anchor does")
	assert.Equal(t, first.at, grown.at)
	assert.Equal(t, first.span, grown.span)
	assert.Equal(t, first.key, grown.key, "the same self-check, answered again")

	now = now.Add(time.Hour)
	moved := read()
	require.False(t, moved.info.Warm, "the anchor moved: %+v", moved.info)
	assert.True(t, moved.info.From.After(first.info.From))
	assert.NotEqual(t, first.at, moved.at, "the folds move with the anchor")
	assert.NotEqual(t, first.key, moved.key)
}
