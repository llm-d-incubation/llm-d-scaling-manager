package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource"
)

// listingGrafana is a Grafana that takes grafanaToken, lists the data
// sources in list at /api/datasources (or refuses that list with 403 when
// forbidList is set), lists them as its pages do at /api/frontend/settings,
// and proxies every data source's UID to prom, recording the UIDs asked.
type listingGrafana struct {
	*httptest.Server
	mu         sync.Mutex
	list       string
	forbidList bool
	settings   string
	uids       []string
}

func newListingGrafana(t *testing.T, prom http.Handler, list string) *listingGrafana {
	t.Helper()
	g := &listingGrafana{list: list}
	g.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+grafanaToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"invalid API key"}`))
			return
		}
		g.mu.Lock()
		list, forbid, settings := g.list, g.forbidList, g.settings
		g.mu.Unlock()
		switch r.URL.Path {
		case "/api/datasources":
			if forbid {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"You'll need additional permissions to perform this action."}`))
				return
			}
			_, _ = w.Write([]byte(list))
			return
		case "/api/frontend/settings":
			_, _ = w.Write([]byte(settings))
			return
		}
		rest, ok := strings.CutPrefix(r.URL.Path, grafanaProxyPath)
		uid, rest, _ := strings.Cut(rest, "/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		g.mu.Lock()
		if !slices.Contains(g.uids, uid) {
			g.uids = append(g.uids, uid)
		}
		g.mu.Unlock()
		rest = "/" + rest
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

func (g *listingGrafana) askedUIDs() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.uids)
}

// grafanaWindow is sweepWindow with --grafana base in place of
// --prometheus.
func grafanaWindow(base string) []string {
	w := sweepWindow("")
	return slices.Concat([]string{"--grafana", base}, w[2:])
}

// Data sources as Grafana lists them: two Prometheus, B the default, and
// a Loki.
const (
	promA = `{"uid":"uid-a","name":"A","type":"prometheus","isDefault":false}`
	promB = `{"uid":"uid-b","name":"B","type":"prometheus","isDefault":true}`
	promC = `{"uid":"uid-c","name":"C","type":"prometheus","isDefault":false}`
	loki  = `{"uid":"uid-l","name":"Logs","type":"loki","isDefault":false}`
)

// The data source picked from Grafana's list: the only Prometheus, else
// the default one, else the one --grafana-datasource names by UID or name;
// several and no choice, or a choice that names none, lists them.
func TestResolveGrafana_PicksTheDataSource(t *testing.T) {
	for _, c := range []struct {
		name, list, want string
		pick             string
		err              []string
		usage            bool
	}{
		{name: "the only Prometheus", list: "[" + loki + "," + promA + "]", pick: "uid-a"},
		{name: "several: the default", list: "[" + promA + "," + promB + "," + loki + "]", pick: "uid-b"},
		{name: "several, no default", list: "[" + promA + "," + promC + "]", usage: true,
			err: []string{"2 Prometheus data sources and none is the default", "--grafana-datasource", `"A" (uid uid-a)`, `"C" (uid uid-c)`}},
		{name: "by name", list: "[" + promA + "," + promC + "]", want: "C", pick: "uid-c"},
		{name: "by UID", list: "[" + promA + "," + promC + "]", want: "uid-c", pick: "uid-c"},
		{name: "by name over the default", list: "[" + promA + "," + promB + "]", want: "A", pick: "uid-a"},
		{name: "a name that is none", list: "[" + promA + "," + promC + "]", want: "D", usage: true,
			err: []string{`--grafana-datasource "D" names no Prometheus data source`, `"A" (uid uid-a)`, `"C" (uid uid-c)`}},
		{name: "none", list: "[" + loki + "]", err: []string{"lists no Prometheus data source", "1 data sources of other types"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newListingGrafana(t, http.NotFoundHandler(), c.list)
			f := captureFlags{grafana: g.URL + "/", grafanaDataSource: c.want, tokenFile: grafanaTokenFile(t, grafanaToken),
				caFile: caFile(t, g.Server), timeout: 10 * time.Second}
			var warn bytes.Buffer
			err := f.resolveGrafana(context.Background(), &warn)
			if c.err != nil {
				require.Error(t, err, "picked %s", f.prometheus)
				for _, w := range c.err {
					assert.Contains(t, err.Error(), w)
				}
				assert.Equal(t, c.usage, exitCode(err) == 2, "%v", err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, g.URL+grafanaProxyPath+c.pick, f.prometheus)
			assert.Contains(t, warn.String(), "(uid "+c.pick+")")
		})
	}
}

// A user Grafana refuses the list to (403, as a Viewer may be) is read
// the data sources its pages list, the default by its name.
func TestResolveGrafana_ListRefusedReadsThePagesSettings(t *testing.T) {
	g := newListingGrafana(t, http.NotFoundHandler(), "")
	g.forbidList = true
	g.settings = `{"defaultDatasource":"B","datasources":{"A":{"uid":"uid-a","name":"A","type":"prometheus"},` +
		`"B":{"uid":"uid-b","name":"B","type":"prometheus"},"Logs":{"uid":"uid-l","name":"Logs","type":"loki"}}}`
	f := captureFlags{grafana: g.URL, tokenFile: grafanaTokenFile(t, grafanaToken), caFile: caFile(t, g.Server), timeout: 10 * time.Second}
	require.NoError(t, f.resolveGrafana(context.Background(), &bytes.Buffer{}))
	assert.Equal(t, g.URL+grafanaProxyPath+"uid-b", f.prometheus)
}

// Through --grafana, an answer and a capture read the picked data
// source, and the answer is the one --prometheus gives on its proxy URL.
func TestGrafana_AnswersThroughThePickedDataSource(t *testing.T) {
	srv := sweepServer(t)
	g := newListingGrafana(t, srv.Config.Handler, "["+promA+","+promB+"]")
	auth := []string{"--bearer-token-file", grafanaTokenFile(t, grafanaToken), "--ca-file", caFile(t, g.Server)}
	question := []string{"replicas-to-slo", "-o", "json"}
	var viaGrafana, viaProxy, warn bytes.Buffer
	require.NoError(t, run(context.Background(), slices.Concat(question, grafanaWindow(g.URL), auth), &viaGrafana, &warn))
	assert.Contains(t, warn.String(), `data source "B" (uid uid-b)`)
	require.NoError(t, run(context.Background(), slices.Concat(question, sweepWindow(g.URL+grafanaProxyPath+"uid-b"), auth),
		&viaProxy, &bytes.Buffer{}))
	assert.JSONEq(t, viaProxy.String(), viaGrafana.String())
	out := filepath.Join(t.TempDir(), "c.gz")
	require.NoError(t, run(context.Background(), slices.Concat([]string{"capture", "-o", out}, grafanaWindow(g.URL), auth),
		&bytes.Buffer{}, &bytes.Buffer{}))
	assert.Equal(t, []string{"uid-b"}, g.askedUIDs())
}

// --grafana with --prometheus or --recording, over http, and
// --grafana-datasource alone are usage errors, on every command that takes
// the window, and ask nothing of Grafana.
func TestGrafana_UsageErrors(t *testing.T) {
	g := newListingGrafana(t, http.NotFoundHandler(), "["+promA+"]")
	token := []string{"--bearer-token-file", grafanaTokenFile(t, grafanaToken)}
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"with --prometheus", slices.Concat(grafanaWindow(g.URL), []string{"--prometheus", g.URL + grafanaPrefix}),
			"--grafana and --prometheus both name where to read from; give one"},
		{"over http", grafanaWindow(strings.Replace(g.URL, "https:", "http:", 1)), "is not an https URL"},
		{"--grafana-datasource alone", slices.Concat(sweepWindow(g.URL+grafanaPrefix), []string{"--grafana-datasource", "A"}),
			"--grafana-datasource is for --grafana"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, cmd := range [][]string{{"replicas-to-slo"}, {"capture", "-o", filepath.Join(t.TempDir(), "c.gz")}, {"serve"}} {
				var out, warn bytes.Buffer
				err := run(context.Background(), slices.Concat(cmd, c.args, token), &out, &warn)
				require.Error(t, err, "%s", cmd[0])
				assert.Equal(t, 2, exitCode(err), "%s: %v", cmd[0], err)
				assert.Contains(t, err.Error(), c.want, cmd[0])
			}
		})
	}
	var out bytes.Buffer
	err := run(context.Background(), []string{"replicas-to-slo", "--recording", "r.jsonl", "--grafana", g.URL}, &out, &out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--recording and --grafana both name where to answer from")
	assert.Empty(t, g.askedUIDs())
}

// A token Grafana refuses for the list is the access error a refused
// query is: exit 1, the status, and the token never printed.
func TestGrafana_ARefusedTokenIsAnAccessError(t *testing.T) {
	g := newListingGrafana(t, http.NotFoundHandler(), "["+promA+"]")
	args := slices.Concat([]string{"replicas-to-slo"}, grafanaWindow(g.URL),
		[]string{"--bearer-token-file", grafanaTokenFile(t, "glsa_revoked_token_9876"), "--ca-file", caFile(t, g.Server)})
	var out, warn bytes.Buffer
	err := run(context.Background(), args, &out, &warn)
	require.Error(t, err)
	assert.True(t, errors.Is(err, whatifsource.ErrPrometheusAccess), "%v", err)
	assert.Equal(t, 1, exitCode(err), "%v", err)
	assert.Contains(t, err.Error(), "401 Unauthorized")
	for _, s := range []string{err.Error(), out.String(), warn.String()} {
		assert.NotContains(t, s, "glsa_revoked_token_9876")
	}
}

// With the Grafana session, the list is asked through the session: a
// session Grafana no longer knows says so, and a rotation on the list's
// answer is the value every query after it sends, written to the file.
func TestGrafana_TheListGoesThroughTheSession(t *testing.T) {
	srv := sweepServer(t)
	t.Run("expired", func(t *testing.T) {
		g := newCookieGrafana(t, srv.Config.Handler, "the-live-session-value")
		const stale = "logged-out-session-4321"
		file := cookieFile(t, stale)
		var out, warn bytes.Buffer
		err := run(context.Background(), slices.Concat([]string{"replicas-to-slo"}, grafanaWindow(g.URL),
			[]string{"--grafana-cookie-file", file, "--ca-file", caFile(t, g.Server)}), &out, &warn)
		require.Error(t, err)
		assert.True(t, errors.Is(err, whatifsource.ErrGrafanaSession), "%v", err)
		assert.Equal(t, 1, exitCode(err), "%v", err)
		assert.Contains(t, err.Error(), "session expired or was logged out")
		for _, s := range []string{err.Error(), out.String(), warn.String()} {
			assert.NotContains(t, s, stale)
		}
	})
	for _, how := range []string{"Set-Cookie", "rotate"} {
		t.Run(how, func(t *testing.T) {
			g := newCookieGrafana(t, srv.Config.Handler, firstSession)
			if how == "Set-Cookie" {
				g.setOnNext = true
			} else {
				g.askRotation = true
			}
			file := cookieFile(t, firstSession)
			var out, warn bytes.Buffer
			require.NoError(t, run(context.Background(), slices.Concat([]string{"replicas-to-slo", "-o", "json"}, grafanaWindow(g.URL),
				[]string{"--grafana-cookie-file", file, "--ca-file", caFile(t, g.Server)}), &out, &warn))
			valid, rotations, seen := g.state()
			require.NotEqual(t, firstSession, valid)
			require.Greater(t, len(seen), 2)
			assert.Equal(t, firstSession, seen[0], "the list is the first request")
			if how == "rotate" {
				assert.Equal(t, 1, rotations)
			}
			for i, v := range seen[1:] {
				assert.Equal(t, valid, v, "request %d after the list sent another value", i+1)
			}
			assertFileHolds(t, file, valid)
			for _, s := range []string{out.String(), warn.String()} {
				assert.NotContains(t, s, firstSession)
				assert.NotContains(t, s, valid)
			}
		})
	}
}
