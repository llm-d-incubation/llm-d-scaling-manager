package main

import (
	"context"
	"encoding/json"
	"errors"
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

// grafanaUID is the fake Grafana's data source, and grafanaToken the
// service-account token it takes.
const (
	grafanaUID   = "prom-uid-7"
	grafanaToken = "glsa_test_token_1234"
)

// grafanaPrefix is the data-source proxy's path: Prometheus' API lives
// under it, and nowhere else.
const grafanaPrefix = "/api/datasources/proxy/uid/" + grafanaUID

// fakeGrafana is a Grafana data-source proxy in front of a Prometheus
// handler: it serves only under grafanaPrefix, only with the token, and
// records every path it was asked. Under /old it redirects, 308, to the
// same request without /old, as a moved Grafana does. deny is the answer
// to a request without the token: 401, an expired or unknown token, or
// 403, a token not allowed the data source.
type fakeGrafana struct {
	*httptest.Server
	mu    sync.Mutex
	paths []string
	deny  int
}

func newFakeGrafana(t *testing.T, prom http.Handler) *fakeGrafana {
	t.Helper()
	g := &fakeGrafana{deny: http.StatusUnauthorized}
	g.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.paths = append(g.paths, r.Method+" "+r.URL.Path)
		deny := g.deny
		g.mu.Unlock()
		if rest, ok := strings.CutPrefix(r.URL.Path, "/old"); ok {
			u := *r.URL
			u.Path = rest
			http.Redirect(w, r, u.RequestURI(), http.StatusPermanentRedirect)
			return
		}
		rest, ok := strings.CutPrefix(r.URL.Path, grafanaPrefix)
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+grafanaToken {
			w.WriteHeader(deny)
			msg := "invalid API key"
			if deny == http.StatusForbidden {
				msg = "Access denied to datasource"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
			return
		}
		switch {
		case rest == "/api/v1/metadata":
			_, _ = w.Write([]byte(`{"status":"success","data":{}}`))
			return
		case rest == "/api/v1/series", rest == "/api/v1/labels",
			strings.HasPrefix(rest, "/api/v1/label/") && strings.HasSuffix(rest, "/values"):
			_, _ = w.Write([]byte(`{"status":"success","data":[]}`))
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = rest
		prom.ServeHTTP(w, r2)
	}))
	t.Cleanup(g.Close)
	return g
}

// asked is every path the proxy was asked, as "METHOD path".
func (g *fakeGrafana) asked() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.paths)
}

// grafanaToken writes the token as a file only its owner reads.
func grafanaTokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "grafana-token")
	require.NoError(t, os.WriteFile(path, []byte(token+"\n"), 0o600))
	return path
}

// Every request the planner's Prometheus client builds keeps the base
// URL's path: query, query_range, series, labels, label values and
// metadata, from a base with and without a trailing slash, and through a
// redirect, which also keeps the token (the same host, over https).
func TestClient_KeepsThePathPrefix(t *testing.T) {
	srv := sweepServer(t)
	g := newFakeGrafana(t, srv.Config.Handler)
	token := grafanaTokenFile(t, grafanaToken)
	ca := caFile(t, g.Server)
	for _, base := range []string{g.URL + grafanaPrefix, g.URL + grafanaPrefix + "/", g.URL + "/old" + grafanaPrefix} {
		t.Run(strings.TrimPrefix(base, g.URL), func(t *testing.T) {
			before := len(g.asked())
			f := captureFlags{prometheus: base, tokenFile: token, caFile: ca, timeout: 10 * time.Second}
			api, err := f.client(&strings.Builder{})
			require.NoError(t, err)
			ctx := context.Background()
			end := sweepFrom.Add(time.Minute)
			_, _, _, err = api.Query(ctx, "up", sweepFrom)
			require.NoError(t, err, "query")
			_, _, _, err = api.QueryRange(ctx, "up", promv1.Range{Start: sweepFrom, End: end, Step: sweepStep})
			require.NoError(t, err, "query_range")
			_, _, _, err = api.Series(ctx, []string{"up"}, sweepFrom, end)
			require.NoError(t, err, "series")
			_, _, _, err = api.LabelNames(ctx, nil, sweepFrom, end)
			require.NoError(t, err, "labels")
			_, _, _, err = api.LabelValues(ctx, "job", nil, sweepFrom, end)
			require.NoError(t, err, "label values")
			_, err = api.Metadata(ctx, "up", "")
			require.NoError(t, err, "metadata")
			asked := g.asked()[before:]
			require.NotEmpty(t, asked)
			want := []string{"/api/v1/query", "/api/v1/query_range", "/api/v1/series", "/api/v1/labels", "/api/v1/label/job/values", "/api/v1/metadata"}
			for _, w := range want {
				assert.True(t, slices.ContainsFunc(asked, func(p string) bool { return strings.HasSuffix(p, " "+grafanaPrefix+w) }),
					"%s not asked under the prefix: %v", w, asked)
			}
			for _, p := range asked {
				_, path, _ := strings.Cut(p, " ")
				assert.True(t, strings.HasPrefix(path, grafanaPrefix) || strings.HasPrefix(path, "/old"+grafanaPrefix),
					"a request off the prefix: %s", p)
			}
		})
	}
}

// Through a Grafana data-source proxy, the answer is the direct
// Prometheus' answer: the same window, the same series, the same JSON.
func TestPrometheus_ThroughAGrafanaProxyIsTheDirectAnswer(t *testing.T) {
	srv := sweepServer(t)
	g := newFakeGrafana(t, srv.Config.Handler)
	question := []string{"replicas-to-slo", "-o", "json"}
	direct, code := runCmd(t, slices.Concat(question, sweepWindow(srv.URL))...)
	require.Equal(t, 0, code, direct)
	proxied, code := runCmd(t, slices.Concat(question, sweepWindow(g.URL+grafanaPrefix),
		[]string{"--bearer-token-file", grafanaTokenFile(t, grafanaToken), "--ca-file", caFile(t, g.Server)})...)
	require.Equal(t, 0, code, proxied)
	var a, b map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(direct), &a))
	require.NoError(t, json.Unmarshal([]byte(proxied), &b))
	delete(a, "source")
	delete(b, "source")
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	assert.JSONEq(t, string(ja), string(jb))
	assert.NotEmpty(t, g.asked())
}

// A token the proxy refuses is an access error, named, exit 1: 401 for an
// expired or unknown token, 403 for one not allowed the data source (asked
// by POST, refused, asked again by GET, refused). It is never read as a
// series that is absent, and the token is never printed.
func TestPrometheus_ARefusedTokenIsAnAccessError(t *testing.T) {
	srv := sweepServer(t)
	for _, c := range []struct {
		name   string
		deny   int
		status string
	}{
		{"expired", http.StatusUnauthorized, "401 Unauthorized"},
		{"not allowed", http.StatusForbidden, "403 Forbidden"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newFakeGrafana(t, srv.Config.Handler)
			g.deny = c.deny
			const stale = "glsa_expired_token_5678"
			window := slices.Concat(sweepWindow(g.URL+grafanaPrefix), []string{"--bearer-token-file", grafanaTokenFile(t, stale),
				"--ca-file", caFile(t, g.Server)})
			var out, warn strings.Builder
			err := run(context.Background(), slices.Concat([]string{"replicas-to-slo"}, window), &out, &warn)
			require.Error(t, err)
			assert.True(t, errors.Is(err, whatifsource.ErrPrometheusAccess), "%v", err)
			assert.Equal(t, 1, exitCode(err), "%v", err)
			assert.Contains(t, err.Error(), c.status)
			assert.Contains(t, err.Error(), "Viewer role")
			for _, s := range []string{err.Error(), out.String(), warn.String()} {
				assert.NotContains(t, s, stale)
			}

			f := captureFlags{prometheus: g.URL + grafanaPrefix, tokenFile: grafanaTokenFile(t, stale), caFile: caFile(t, g.Server), timeout: 10 * time.Second}
			api, err := f.client(&strings.Builder{})
			require.NoError(t, err)
			_, _, _, err = api.QueryRange(context.Background(), "up", promv1.Range{Start: sweepFrom, End: sweepFrom.Add(time.Minute), Step: sweepStep})
			require.ErrorIs(t, err, whatifsource.ErrPrometheusAccess)
			if c.deny == http.StatusForbidden {
				assert.Contains(t, err.Error(), "Access denied to datasource")
				asked := g.asked()
				assert.True(t, slices.Contains(asked, "POST "+grafanaPrefix+"/api/v1/query_range") &&
					slices.Contains(asked, "GET "+grafanaPrefix+"/api/v1/query_range"), "POST then GET: %v", asked)
			}
		})
	}
}
