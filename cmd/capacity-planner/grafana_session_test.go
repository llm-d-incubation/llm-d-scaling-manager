package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource"
)

// cookieGrafana is a Grafana data-source proxy that signs in by the
// grafana_session cookie. One value is valid at a time: without grace, a
// rotation retires the old value at once, stricter than Grafana, so a
// request that sends a stale value is refused. It rotates in Grafana's two ways:
// setOnNext sets the next value on the next answer (Set-Cookie), and
// askRotation answers 401 session.token.rotate until the client POSTs the
// rotate endpoint. It lists one data source, its proxy's, at
// /api/datasources, under the same rules.
type cookieGrafana struct {
	*httptest.Server
	mu          sync.Mutex
	valid       string
	n           int
	setOnNext   bool
	askRotation bool
	// grace also accepts the value just retired, as Grafana does for a
	// while: a request already in flight when another rotated is not
	// refused.
	grace     bool
	prev      string
	rotations int
	// retireAfter, when set, retires a value unrotated for that long, as
	// Grafana retires a session nothing rotates; born is when the valid
	// value was set.
	retireAfter time.Duration
	born        time.Time
	// seen is every cookie value a data-source request carried, in order.
	seen []string
	// failRotate fails the next rotations, one entry each, in order.
	failRotate []rotateFailure
}

// rotateFailure is one rotation cookieGrafana fails: it waits hang (or
// until the client gives up), then answers status, where one is set,
// rotating nothing.
type rotateFailure struct {
	hang   time.Duration
	status int
}

func newCookieGrafana(t *testing.T, prom http.Handler, value string) *cookieGrafana {
	t.Helper()
	g := &cookieGrafana{valid: value, born: time.Now()}
	g.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := ""
		if c, err := r.Cookie(grafanaSessionCookie); err == nil {
			got = c.Value
		}
		g.mu.Lock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == grafanaRotatePath && len(g.failRotate) > 0 {
			f := g.failRotate[0]
			g.failRotate = g.failRotate[1:]
			g.mu.Unlock()
			select {
			case <-time.After(f.hang):
			case <-r.Context().Done():
				return
			}
			if f.status != 0 {
				w.WriteHeader(f.status)
			}
			return
		}
		if r.URL.Path == grafanaRotatePath {
			if r.Method != http.MethodPost || !g.live(got) {
				g.mu.Unlock()
				http.SetCookie(w, &http.Cookie{Name: grafanaSessionCookie, Value: "", MaxAge: -1})
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			g.rotations++
			g.next(w)
			g.askRotation = false
			g.mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
			return
		}
		g.seen = append(g.seen, got)
		rest, ok := strings.CutPrefix(r.URL.Path, grafanaPrefix)
		listing := r.URL.Path == "/api/datasources"
		switch {
		case !ok && !listing:
			g.mu.Unlock()
			http.NotFound(w, r)
			return
		case !g.live(got) && (!g.grace || got != g.prev || got == ""):
			g.mu.Unlock()
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Unauthorized","messageId":"auth.unauthorized","statusCode":401}`))
			return
		case g.askRotation:
			g.mu.Unlock()
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"token needs to be rotated","messageId":"session.token.rotate","statusCode":401}`))
			return
		case g.setOnNext:
			g.setOnNext = false
			g.next(w)
		}
		g.mu.Unlock()
		if listing {
			_, _ = w.Write([]byte(`[{"uid":"` + grafanaUID + `","name":"Prometheus","type":"prometheus","isDefault":true}]`))
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = rest
		prom.ServeHTTP(w, r2)
	}))
	t.Cleanup(g.Close)
	return g
}

// next retires the valid value and sets a new one on w. mu is held.
func (g *cookieGrafana) next(w http.ResponseWriter) {
	g.n++
	g.prev = g.valid
	g.valid = fmt.Sprintf("rotated-session-%04d-abcdef", g.n)
	g.born = time.Now()
	http.SetCookie(w, &http.Cookie{Name: grafanaSessionCookie, Value: g.valid, Path: "/", HttpOnly: true, MaxAge: 2592000})
}

// live reports whether got is the valid value and not retired. mu is held.
func (g *cookieGrafana) live(got string) bool {
	return got == g.valid && (g.retireAfter <= 0 || time.Since(g.born) <= g.retireAfter)
}

func (g *cookieGrafana) state() (valid string, rotations int, seen []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.valid, g.rotations, slices.Clone(g.seen)
}

// cookieFile writes content as the --grafana-cookie-file.
func cookieFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "grafana-cookie")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// cookieClient is the Prometheus API through g with the cookie in file.
func cookieClient(t *testing.T, g *cookieGrafana, file string, warn *bytes.Buffer) promv1.API {
	t.Helper()
	f := captureFlags{prometheus: g.URL + grafanaPrefix, cookieFile: file, caFile: caFile(t, g.Server), timeout: 10 * time.Second}
	api, err := f.client(warn)
	require.NoError(t, err)
	return api
}

// assertFileHolds checks the cookie file holds value and is its owner's
// alone.
func assertFileHolds(t *testing.T, file, value string) {
	t.Helper()
	b, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, value, parseGrafanaSession(string(b)))
	if os.PathSeparator == '/' {
		info, err := os.Stat(file)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(outputMode), info.Mode().Perm())
	}
}

const firstSession = "first-session-0123456789"

func TestParseGrafanaSession(t *testing.T) {
	for in, want := range map[string]string{
		firstSession + "\n":                                                 firstSession,
		"  " + firstSession + "  ":                                          firstSession,
		"grafana_session=" + firstSession + "\n":                            firstSession,
		"Cookie: a=1; grafana_session=" + firstSession + "; b":              firstSession,
		"cookie: grafana_session_expiry=1; grafana_session=" + firstSession: firstSession,
		`"` + firstSession + `"`:                                            firstSession,
		"padded==":                                                          "padded==",
		"":                                                                  "",
		"other=1; another=2":                                                "",
		"two words":                                                         "",
		"grafana_session=":                                                  "",
	} {
		assert.Equal(t, want, parseGrafanaSession(in), "%q", in)
	}
}

// The cookie goes over https to Grafana's host, its case aside, and to
// nothing else: not over http to the same host, not to another host or
// port. The caller's request is never changed.
func TestGrafanaSession_SendsTheCookieOverHTTPSToItsHostOnly(t *testing.T) {
	for _, c := range []struct {
		url  string
		sent bool
	}{
		{"https://grafana.example/api/datasources/proxy/uid/x/api/v1/query", true},
		{"https://GRAFANA.Example/api/datasources/proxy/uid/x/api/v1/query", true},
		{"http://grafana.example/api/datasources/proxy/uid/x/api/v1/query", false},
		{"https://other.example/api/datasources/proxy/uid/x/api/v1/query", false},
		{"https://grafana.example:8443/api/datasources/proxy/uid/x/api/v1/query", false},
	} {
		base := &recordingRT{}
		u, err := http.NewRequest(http.MethodGet, "https://grafana.example/api/datasources/proxy/uid/x", nil)
		require.NoError(t, err)
		s := newGrafanaSession(base, u.URL, filepath.Join(t.TempDir(), "c"), firstSession, &bytes.Buffer{})
		req, err := http.NewRequest(http.MethodGet, c.url, nil)
		require.NoError(t, err)
		resp, err := s.RoundTrip(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Len(t, base.seen, 1)
		want := ""
		if c.sent {
			want = grafanaSessionCookie + "=" + firstSession
		}
		assert.Equal(t, want, base.seen[0].Header.Get("Cookie"), c.url)
		assert.Empty(t, req.Header.Get("Cookie"), "the caller's request was changed")
	}
}

// A cookie for an http Grafana is refused, as a token is, and so is a
// cookie with a token: exit 2, and neither value is printed.
func TestGrafanaCookie_UsageErrors(t *testing.T) {
	srv := sweepServer(t)
	cookie := cookieFile(t, firstSession)
	token := grafanaTokenFile(t, grafanaToken)
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"over http", slices.Concat(sweepWindow(srv.URL+grafanaPrefix), []string{"--grafana-cookie-file", cookie}), "https Grafana only"},
		{"with a token", slices.Concat(sweepWindow(strings.Replace(srv.URL, "http:", "https:", 1)+grafanaPrefix),
			[]string{"--grafana-cookie-file", cookie, "--bearer-token-file", token}), "give one"},
		{"an empty file", slices.Concat(sweepWindow(strings.Replace(srv.URL, "http:", "https:", 1)+grafanaPrefix),
			[]string{"--grafana-cookie-file", cookieFile(t, "\n")}), "holds no grafana_session value"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, cmd := range [][]string{{"replicas-to-slo"}, {"capture", "-o", filepath.Join(t.TempDir(), "c.gz")}} {
				var out, warn bytes.Buffer
				err := run(context.Background(), slices.Concat(cmd, c.args), &out, &warn)
				require.Error(t, err)
				assert.Equal(t, 2, exitCode(err), "%v", err)
				assert.Contains(t, err.Error(), c.want)
				for _, s := range []string{err.Error(), out.String(), warn.String()} {
					assert.NotContains(t, s, firstSession)
					assert.NotContains(t, s, grafanaToken)
				}
			}
		})
	}
}

// A value Grafana sets on an answer is the one the next request sends, and
// is written back to the file, its owner's alone.
func TestGrafanaCookie_TakesTheRotatedValue(t *testing.T) {
	g := newCookieGrafana(t, sweepServer(t).Config.Handler, firstSession)
	file := cookieFile(t, "grafana_session="+firstSession+"\n")
	api := cookieClient(t, g, file, &bytes.Buffer{})
	g.mu.Lock()
	g.setOnNext = true
	g.mu.Unlock()
	ctx := context.Background()
	_, _, _, err := api.Query(ctx, "up", sweepFrom)
	require.NoError(t, err)
	_, _, _, err = api.Query(ctx, "up", sweepFrom)
	require.NoError(t, err, "the second request sent a retired value")
	valid, _, seen := g.state()
	require.NotEqual(t, firstSession, valid)
	assert.Equal(t, []string{firstSession, valid}, seen)
	assertFileHolds(t, file, valid)

	// A restart reads the rotated value from the file.
	_, _, _, err = cookieClient(t, g, file, &bytes.Buffer{}).Query(ctx, "up", sweepFrom)
	require.NoError(t, err)
}

// A 401 that asks for rotation is rotated once, however many requests get
// it at once, and every request then asks again with the new value.
func TestGrafanaCookie_RotatesWhenGrafanaAsks(t *testing.T) {
	g := newCookieGrafana(t, sweepServer(t).Config.Handler, firstSession)
	file := cookieFile(t, firstSession)
	api := cookieClient(t, g, file, &bytes.Buffer{})
	g.mu.Lock()
	g.askRotation, g.grace = true, true
	g.mu.Unlock()
	const n = 16
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _, errs[i] = api.QueryRange(context.Background(), "up",
				promv1.Range{Start: sweepFrom, End: sweepFrom.Add(time.Minute), Step: sweepStep})
		}()
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	valid, rotations, _ := g.state()
	assert.Equal(t, 1, rotations)
	assertFileHolds(t, file, valid)
}

// Once a rotation is taken, no request sends the old value: many at once
// all send the new one, which the server alone accepts.
func TestGrafanaCookie_ConcurrentRequestsAfterRotationSendTheNewValue(t *testing.T) {
	g := newCookieGrafana(t, sweepServer(t).Config.Handler, firstSession)
	file := cookieFile(t, firstSession)
	api := cookieClient(t, g, file, &bytes.Buffer{})
	g.mu.Lock()
	g.setOnNext = true
	g.mu.Unlock()
	_, _, _, err := api.Query(context.Background(), "up", sweepFrom)
	require.NoError(t, err)
	_, _, before := g.state()
	const n = 32
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _, errs[i] = api.Query(context.Background(), "up", sweepFrom)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	valid, _, seen := g.state()
	after := seen[len(before):]
	require.Len(t, after, n)
	for _, v := range after {
		assert.Equal(t, valid, v)
	}
}

// A session Grafana no longer knows (expired, or logged out) is an access
// error that says so and says what to do: exit 1, the status, no token
// advice, and the value never printed.
func TestGrafanaCookie_AnExpiredSessionSaysSo(t *testing.T) {
	srv := sweepServer(t)
	g := newCookieGrafana(t, srv.Config.Handler, "the-live-session-value")
	const stale = "logged-out-session-4321"
	file := cookieFile(t, stale)
	window := slices.Concat(sweepWindow(g.URL+grafanaPrefix), []string{"--grafana-cookie-file", file, "--ca-file", caFile(t, g.Server)})
	for _, cmd := range [][]string{{"replicas-to-slo"}, {"capture", "-o", filepath.Join(t.TempDir(), "c.gz")}} {
		var out, warn bytes.Buffer
		err := run(context.Background(), slices.Concat(cmd, window), &out, &warn)
		require.Error(t, err)
		assert.True(t, errors.Is(err, whatifsource.ErrPrometheusAccess), "%v", err)
		assert.True(t, errors.Is(err, whatifsource.ErrGrafanaSession), "%v", err)
		assert.Equal(t, 1, exitCode(err), "%v", err)
		for _, want := range []string{"access to Prometheus refused", "401 Unauthorized", grafanaSessionEnded, "expired or was logged out",
			"paste a fresh grafana_session cookie value into " + file, "no restart needed"} {
			assert.Contains(t, err.Error(), want)
		}
		assert.NotContains(t, err.Error(), "Viewer role")
		for _, s := range []string{err.Error(), out.String(), warn.String()} {
			assert.NotContains(t, s, stale)
		}
	}
	assertFileHolds(t, file, stale)
}

// Through a rotation, the answer is the answer, and neither value is
// printed.
func TestGrafanaCookie_NeverPrinted(t *testing.T) {
	srv := sweepServer(t)
	g := newCookieGrafana(t, srv.Config.Handler, firstSession)
	g.setOnNext = true
	file := cookieFile(t, firstSession)
	window := slices.Concat(sweepWindow(g.URL+grafanaPrefix), []string{"--grafana-cookie-file", file, "--ca-file", caFile(t, g.Server)})
	var out, warn bytes.Buffer
	require.NoError(t, run(context.Background(), slices.Concat([]string{"replicas-to-slo", "-o", "json"}, window), &out, &warn))
	var js map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(out.Bytes(), &js))
	valid, _, _ := g.state()
	require.NotEqual(t, firstSession, valid)
	for _, s := range []string{out.String(), warn.String()} {
		assert.NotContains(t, s, firstSession)
		assert.NotContains(t, s, valid)
	}
}

// touchCookie writes value to file as a fresh paste does, its modification
// time moved on so the change is seen whatever the file system's clock
// resolution.
func touchCookie(t *testing.T, file, value string) {
	t.Helper()
	require.NoError(t, os.WriteFile(file, []byte(value+"\n"), 0o600))
	later := time.Now().Add(2 * time.Second)
	require.NoError(t, os.Chtimes(file, later, later))
}

// A fresh cookie pasted into the file reaches a client that is already
// running, on its next request: the session that ended is not a restart.
// The change is said on warn, never the value.
func TestGrafanaCookie_AFreshPasteReachesARunningClient(t *testing.T) {
	const live = "the-live-session-value"
	g := newCookieGrafana(t, sweepServer(t).Config.Handler, live)
	const stale = "logged-out-session-4321"
	file := cookieFile(t, stale)
	var warn bytes.Buffer
	api := cookieClient(t, g, file, &warn)
	ctx := context.Background()
	_, _, _, err := api.Query(ctx, "up", sweepFrom)
	require.Error(t, err)
	assert.True(t, errors.Is(err, whatifsource.ErrGrafanaSession), "%v", err)
	assert.Contains(t, err.Error(), grafanaSessionEnded)

	touchCookie(t, file, "grafana_session="+live)
	_, _, _, err = api.Query(ctx, "up", sweepFrom)
	require.NoError(t, err, "the running client kept the value that ended")
	_, _, seen := g.state()
	assert.Equal(t, []string{stale, live}, seen)
	assert.Contains(t, warn.String(), "changed: the next request sends the session it holds now")
	assert.NotContains(t, warn.String(), live)
	assert.NotContains(t, warn.String(), stale)
}

// Two clients on one file follow each other's rotations: the one that did
// not rotate sends the value the other rotated to, not the one Grafana
// retired. Without grace, as cookieGrafana answers, the retired value is
// refused at once.
func TestGrafanaCookie_TwoClientsOnOneFileFollowEachOther(t *testing.T) {
	g := newCookieGrafana(t, sweepServer(t).Config.Handler, firstSession)
	file := cookieFile(t, firstSession)
	a := cookieClient(t, g, file, &bytes.Buffer{})
	b := cookieClient(t, g, file, &bytes.Buffer{})
	ctx := context.Background()
	g.mu.Lock()
	g.setOnNext = true
	g.mu.Unlock()
	_, _, _, err := a.Query(ctx, "up", sweepFrom)
	require.NoError(t, err)
	valid, _, _ := g.state()
	require.NotEqual(t, firstSession, valid)
	assertFileHolds(t, file, valid)
	// The rotation's write may land within the file system's clock
	// resolution of the first: move its time on, as a later write would.
	later := time.Now().Add(2 * time.Second)
	require.NoError(t, os.Chtimes(file, later, later))

	_, _, _, err = b.Query(ctx, "up", sweepFrom)
	require.NoError(t, err, "the second client sent the value the first one rotated away")
	_, _, seen := g.state()
	assert.Equal(t, valid, seen[len(seen)-1])
}

// A file that holds no value, or is gone, leaves the running session as it
// is: an editor's empty save is not a session ended.
func TestGrafanaCookie_AnEmptyOrMissingFileKeepsTheSession(t *testing.T) {
	g := newCookieGrafana(t, sweepServer(t).Config.Handler, firstSession)
	file := cookieFile(t, firstSession)
	api := cookieClient(t, g, file, &bytes.Buffer{})
	ctx := context.Background()
	touchCookie(t, file, "")
	_, _, _, err := api.Query(ctx, "up", sweepFrom)
	require.NoError(t, err, "an empty file ended the session")
	require.NoError(t, os.Remove(file))
	_, _, _, err = api.Query(ctx, "up", sweepFrom)
	require.NoError(t, err, "a removed file ended the session")
}
