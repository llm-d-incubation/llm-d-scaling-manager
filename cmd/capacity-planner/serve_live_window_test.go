package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource/promtest"
)

// slowProm is the sweep's Prometheus behind a front that takes delay per
// request, serves it under prefix (a Grafana proxy's path), and counts the
// requests in flight at once.
type slowProm struct {
	data   *promtest.Server
	front  *httptest.Server
	delay  time.Duration
	prefix string

	mu                    sync.Mutex
	inFlight, maxInFlight int
	// cookies is every grafana_session value sent; rotateTo, when set, is
	// set on the rotateAt-th range query's answer, as Grafana rotates a
	// session.
	cookies  []string
	rotateTo string
	rotateAt int
	ranges   int
}

// testFirstSession and testRotatedSession are a Grafana session's values,
// before and after it rotates: neither may be kept on disk.
const (
	testFirstSession   = "first-session-value-1"
	testRotatedSession = "rotated-session-value-2"
)

// newSlowProm is a slowProm over the sweep's series; tls serves it over
// https, as a Grafana is.
func newSlowProm(t *testing.T, delay time.Duration, prefix string, tls bool) *slowProm {
	t.Helper()
	p := &slowProm{data: sweepServer(t), delay: delay, prefix: prefix}
	h := http.HandlerFunc(p.serve)
	if tls {
		p.front = httptest.NewTLSServer(h)
	} else {
		p.front = httptest.NewServer(h)
	}
	t.Cleanup(p.front.Close)
	return p
}

// url is the Prometheus base URL the planner is given.
func (p *slowProm) url() string { return p.front.URL + p.prefix }

func (p *slowProm) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.inFlight++
	p.maxInFlight = max(p.maxInFlight, p.inFlight)
	if c, err := r.Cookie(grafanaSessionCookie); err == nil {
		p.cookies = append(p.cookies, c.Value)
	}
	if strings.HasSuffix(r.URL.Path, "/api/v1/query_range") {
		p.ranges++
		if p.rotateTo != "" && p.ranges == p.rotateAt {
			http.SetCookie(w, &http.Cookie{Name: grafanaSessionCookie, Value: p.rotateTo, Path: "/", MaxAge: 3600})
		}
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.inFlight--
		p.mu.Unlock()
	}()
	time.Sleep(p.delay)
	r2 := r.Clone(r.Context())
	r2.URL.Path = strings.TrimPrefix(r.URL.Path, p.prefix)
	p.data.Config.Handler.ServeHTTP(w, r2)
}

// most is the most requests that were in flight at once.
func (p *slowProm) most() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.maxInFlight
}

// rangeQueries is the range queries the data server answered from the
// n-th on.
func rangeQueries(srv *promtest.Server, from int) []promtest.Request {
	var out []promtest.Request
	for i, r := range srv.Requests() {
		if i >= from && r.Path == "/api/v1/query_range" {
			out = append(out, r)
		}
	}
	return out
}

// sweepLiveNow is a clock at which the live window ends at the sweep's
// last step: 30 s past it, at most.
var sweepLiveNow = sweepFrom.Add((sweepSteps-1)*sweepStep + 30*time.Second)

// liveSources is a server reading the sweep's Prometheus at prom, on the
// clock now.
func liveSources(prom string, now *time.Time, warn io.Writer) *servedSources {
	return &servedSources{warn: warn, allowed: []string{sweepNS}, now: func() time.Time { return *now },
		window: captureFlags{prometheus: prom, namespace: sweepNS, roleOf: repeated{"decode=app=m-dec"}, step: sweepStep,
			timeout: 30 * time.Second, engine: "vllm", gpus: gpusFlag{n: 1}, batchCap: 64}}
}

// askLive is POST /v1/inputs of the live window: its code, body and
// inputs.
func askLive(t *testing.T, h http.Handler) (int, []byte, whatifapi.InputsResponse) {
	t.Helper()
	code, body := apiPost(t, h, "/v1/inputs", whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{Kind: whatifapi.SourcePrometheus}})
	var in whatifapi.InputsResponse
	if code == http.StatusOK {
		require.NoError(t, json.Unmarshal(body, &in))
	}
	return code, body, in
}

// A page reload asks the live window again: within its freshness the
// server answers the same inputs at once, and asks Prometheus nothing.
func TestServeLive_AReloadIsALookup(t *testing.T) {
	p := newSlowProm(t, 0, "", false)
	now := sweepLiveNow
	src := liveSources(p.url(), &now, io.Discard)
	h := whatifapi.New(whatifapi.Config{Resolver: src}).Handler()

	start := time.Now()
	code, first, in := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(first))
	cold := time.Since(start)
	read := len(p.data.Requests())
	require.Positive(t, read, "the first ask read the window")

	start = time.Now()
	code, again, _ := askLive(t, h)
	warm := time.Since(start)
	require.Equal(t, http.StatusOK, code, string(again))
	assert.Equal(t, read, len(p.data.Requests()), "a reload asks Prometheus nothing")
	assert.Equal(t, string(first), string(again), "and answers the same inputs")
	require.NotNil(t, in.Source.To)
	t.Logf("first read %s (%d requests), reload %s", cold, read, warm)

	// 50 s on, past the step the window ends at and within its freshness,
	// the same.
	now = now.Add(50 * time.Second)
	code, again, _ = askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(again))
	assert.Equal(t, read, len(p.data.Requests()), "a reload within the window's freshness asks Prometheus nothing")
	assert.Equal(t, string(first), string(again), "and answers the same inputs")
}

// Past its freshness the live window moves on, and the next ask reads only
// the cycles since the last read: every range query starts past the end
// read before.
func TestServeLive_ARefreshReadsOnlyTheNewCycles(t *testing.T) {
	p := newSlowProm(t, 20*time.Millisecond, "", false)
	now := sweepLiveNow.Add(-10 * time.Minute)
	src := liveSources(p.url(), &now, io.Discard)
	h := whatifapi.New(whatifapi.Config{Resolver: src}).Handler()
	start := time.Now()
	code, body, first := askLive(t, h)
	cold := time.Since(start)
	require.Equal(t, http.StatusOK, code, string(body))
	require.NotNil(t, first.Source.To)
	n := len(p.data.Requests())
	queries := len(rangeQueries(p.data, 0))

	now = sweepLiveNow
	start = time.Now()
	code, body, next := askLive(t, h)
	warm := time.Since(start)
	require.Equal(t, http.StatusOK, code, string(body))
	require.NotNil(t, next.Source.To)
	require.True(t, next.Source.To.After(*first.Source.To), "the window moved on: %s, then %s", first.Source.To, next.Source.To)
	tail := rangeQueries(p.data, n)
	require.NotEmpty(t, tail)
	for _, r := range tail {
		assert.True(t, r.Start.After(*first.Source.To), "a range query from %s, at or before the end read before, %s: %s",
			r.Start.Format(time.RFC3339), first.Source.To.Format(time.RFC3339), r.Query)
	}
	assert.LessOrEqual(t, len(tail), queries, "no query asked twice")
	t.Logf("first read %d range queries over the window in %s; the refresh %d, each from %s on, in %s (20 ms a request)",
		queries, cold, len(tail), first.Source.To.Add(sweepStep).Format(time.RFC3339), warm)

	// The refresh read the samples a read of the whole span reads, from
	// the anchor the window learns from: the recordings generated from
	// them are the same bytes.
	require.NotNil(t, next.Source.Learned)
	anchor := next.Source.Learned.From
	require.Equal(t, *first.Source.From, anchor, "the window learns from the start of its first read")
	q := newSlowProm(t, 0, "", false)
	full := liveSources(q.url(), &now, io.Discard)
	code, body = apiPost(t, whatifapi.New(whatifapi.Config{Resolver: full}).Handler(), "/v1/inputs", whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{
		Kind: whatifapi.SourcePrometheus, From: anchor.Format(time.RFC3339Nano), To: next.Source.To.Format(time.RFC3339Nano)}})
	require.Equal(t, http.StatusOK, code, string(body))
	a, ok := src.windows.get(sweepNS, anchor, *next.Source.To)
	require.True(t, ok)
	b, ok := full.windows.get(sweepNS, anchor, *next.Source.To)
	require.True(t, ok)
	require.NotEmpty(t, a)
	assert.True(t, bytes.Equal(a, b), "the refreshed window's recording is the full read's (%d and %d bytes)", len(a), len(b))
}

// A read asks at most maxRangeQueries range queries at once, though the
// collector asks a step's all at once.
func TestServeLive_RangeQueriesAreBounded(t *testing.T) {
	p := newSlowProm(t, 20*time.Millisecond, "", false)
	now := sweepLiveNow
	src := liveSources(p.url(), &now, io.Discard)
	h := whatifapi.New(whatifapi.Config{Resolver: src}).Handler()
	start := time.Now()
	code, body, _ := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	t.Logf("read %d requests at 20 ms each in %s, at most %d at once", len(p.data.Requests()), time.Since(start), p.most())
	assert.LessOrEqual(t, p.most(), 4, "at most 4 range queries at once")
}

// The Grafana session is rotated mid-read, while range queries run in
// parallel through the one client: the new value is written back to the
// cookie file, and sent from then on.
func TestServeLive_TheSessionRotatesThroughTheBoundedReads(t *testing.T) {
	p := newSlowProm(t, 5*time.Millisecond, "/api/datasources/proxy/uid/ds1", true)
	p.rotateTo, p.rotateAt = testRotatedSession, 5
	dir := t.TempDir()
	cookie := dir + "/cookie"
	require.NoError(t, os.WriteFile(cookie, []byte(testFirstSession), 0o600))
	now := sweepLiveNow
	var warn bytes.Buffer
	src := liveSources(p.url(), &now, &warn)
	src.window.cookieFile, src.window.insecure = cookie, true
	h := whatifapi.New(whatifapi.Config{Resolver: src}).Handler()
	code, body, _ := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body)+warn.String())
	b, err := readGrafanaSession(cookie)
	require.NoError(t, err)
	assert.Equal(t, testRotatedSession, b, "the rotated value is written back")
	p.mu.Lock()
	last := p.cookies[len(p.cookies)-1]
	p.mu.Unlock()
	assert.Equal(t, testRotatedSession, last, "and sent from then on")
}

// A reload is a lookup only for a user who may read the namespace: the
// check runs before the held inputs are answered.
func TestServeLive_AReloadChecksTheNamespace(t *testing.T) {
	p := newSlowProm(t, 0, "", false)
	now := sweepLiveNow
	src := liveSources(p.url(), &now, io.Discard)
	allowed := true
	src.namespaceAllowed = func(_ context.Context, ns string) error {
		if allowed {
			return nil
		}
		return whatifapi.ForbiddenError{Err: errors.New("bob may not get pods in " + ns)}
	}
	h := whatifapi.New(whatifapi.Config{Resolver: src}).Handler()
	code, body, _ := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	allowed = false
	code, body, _ = askLive(t, h)
	assert.Equal(t, http.StatusForbidden, code, "a held window is not answered to a user who may not read it: %s", body)
}
