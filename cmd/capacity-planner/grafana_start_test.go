package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource"
)

// startServeArgs runs serve with args until the test ends, and returns the
// address it serves on, or the error it stopped with before it served.
func startServeArgs(t *testing.T, args []string) (string, *safeBuffer, func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	warn := &safeBuffer{}
	go func() {
		done <- run(ctx, append([]string{"serve", "--listen", "127.0.0.1:0"}, args...), io.Discard, warn)
	}()
	var once sync.Once
	var stopped error
	stop := func() error {
		once.Do(func() {
			cancel()
			select {
			case stopped = <-done:
			case <-time.After(10 * time.Second):
				t.Error("serve did not stop")
			}
		})
		return stopped
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, rest, ok := strings.Cut(warn.String(), "API on "); ok {
			if addr, _, _ := strings.Cut(rest, " "); addr != "" {
				t.Cleanup(func() { _ = stop() })
				return addr, warn, stop
			}
		}
		select {
		case err := <-done:
			cancel()
			return "", warn, func() error { return err }
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	t.Fatalf("serve did not listen; stderr: %s", warn.String())
	return "", nil, nil
}

// A server started while the Grafana session has ended still starts: it
// finds no data source through the session, so it serves on the one its
// last start found, and says so. Before, it exited, telling the user that
// a running server reads a fresh paste, with no server running.
func TestServe_AnEndedSessionAtStartStillServes(t *testing.T) {
	srv := sweepServer(t)
	const live, stale = "the-live-session-value", "logged-out-session-4321"
	g := newCookieGrafana(t, srv.Config.Handler, live)
	file := cookieFile(t, live)
	args := []string{"--grafana", g.URL, "--grafana-cookie-file", file, "--ca-file", caFile(t, g.Server),
		"--cache-dir", t.TempDir(), "--namespace", sweepNS}

	addr, warn, stop := startServeArgs(t, args)
	require.NotEmpty(t, addr, "the first start, on a live session: %s", warn.String())
	require.NoError(t, stop())

	require.NoError(t, os.WriteFile(file, []byte(stale), 0o600))
	addr, warn, stop = startServeArgs(t, args)
	if addr == "" {
		t.Fatalf("serve exited on the ended session: %v; stderr: %s", stop(), warn.String())
	}
	assert.Contains(t, warn.String(), grafanaSessionEnded+" before serve started: serving on the data source found last")
	assert.Contains(t, warn.String(), "uid "+grafanaUID)
	resp, err := http.Post("http://"+addr+"/v1/plan", "application/json", strings.NewReader(`{"inputsId": "sha256:none"}`))
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode, "it answers")
	assert.NotContains(t, warn.String(), stale)
	require.NoError(t, stop())
}

// With no data source kept from an earlier start, a start on an ended
// session cannot serve, and says to start again rather than that a running
// server reads the paste.
func TestServe_AnEndedSessionAtAFirstStartSaysToStartAgain(t *testing.T) {
	g := newCookieGrafana(t, http.NotFoundHandler(), "the-live-session-value")
	addr, warn, stop := startServeArgs(t, []string{"--grafana", g.URL, "--grafana-cookie-file", cookieFile(t, "logged-out-session-4321"),
		"--ca-file", caFile(t, g.Server), "--cache-dir", t.TempDir(), "--namespace", sweepNS})
	require.Empty(t, addr, "stderr: %s", warn.String())
	err := stop()
	require.Error(t, err)
	assert.True(t, errors.Is(err, whatifsource.ErrGrafanaSession), "%v", err)
	assert.Contains(t, err.Error(), "serve has not started")
	assert.Contains(t, err.Error(), "start it again once the file holds a fresh value")
}

// The client a start on an ended session serves with is the session's: a
// query is refused as an ended session until a fresh value is pasted into
// the file, and the next query after the paste is answered.
func TestResolveGrafana_AnEndedSessionAtStartTakesAFreshPaste(t *testing.T) {
	srv := sweepServer(t)
	const live, stale = "the-live-session-value", "logged-out-session-4321"
	g := newCookieGrafana(t, srv.Config.Handler, live)
	file := cookieFile(t, live)
	known := filepath.Join(t.TempDir(), knownDataSourcesFile)
	flags := func() captureFlags {
		return captureFlags{grafana: g.URL, cookieFile: file, caFile: caFile(t, g.Server), timeout: 10 * time.Second, grafanaKnown: known}
	}
	first := flags()
	require.NoError(t, first.resolveGrafana(context.Background(), io.Discard))
	fi, err := os.Stat(known)
	require.NoError(t, err)
	if fi.Mode().Perm()&0o077 != 0 && filepath.Separator == '/' {
		t.Errorf("%s is %v: want owner-only", known, fi.Mode().Perm())
	}
	b, err := os.ReadFile(known)
	require.NoError(t, err)
	assert.NotContains(t, string(b), live, "the file keeps the data source, never the cookie")

	require.NoError(t, os.WriteFile(file, []byte(stale), 0o600))
	f := flags()
	var warn bytes.Buffer
	require.NoError(t, f.resolveGrafana(context.Background(), &warn))
	assert.Equal(t, first.prometheus, f.prometheus, "the data source found last")
	require.NotNil(t, f.grafanaClient)
	query := func() error {
		resp, err := f.grafanaClient.Get(f.prometheus + "/api/v1/query?query=1")
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return errors.New(resp.Status)
		}
		return nil
	}
	err = query()
	require.Error(t, err)
	assert.True(t, errors.Is(err, whatifsource.ErrGrafanaSession), "%v", err)
	// A paste of another size, so the file's stamp moves however coarse the
	// file system's clock (live+"\n" is stale's size).
	paste := live + "\n\n"
	require.NotEqual(t, len(stale), len(paste))
	require.NoError(t, os.WriteFile(file, []byte(paste), 0o600))
	assert.NoError(t, query(), "the next query after the paste")
	assert.NotContains(t, warn.String(), stale)
}
