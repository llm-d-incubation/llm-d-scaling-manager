package main

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keepAliveLine is the line keepAlive says once when it starts.
const keepAliveLine = "keeping the Grafana session alive"

// signsIn reports whether Grafana takes value, as a browser would send it.
func signsIn(g *cookieGrafana, value string) bool {
	req, err := http.NewRequest(http.MethodGet, g.URL+"/api/datasources", http.NoBody)
	if err != nil {
		return false
	}
	req.AddCookie(&http.Cookie{Name: grafanaSessionCookie, Value: value})
	resp, err := g.Client().Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// A server nothing asks with keeps its Grafana session: Grafana retires a
// value unrotated for retire, and serve, idle for more than three times
// that, still holds a live value in the file, rotated by its keep-alive.
func TestServe_KeepsAnIdleGrafanaSessionAlive(t *testing.T) {
	const retire = 400 * time.Millisecond
	every := grafanaKeepAliveEvery
	grafanaKeepAliveEvery = retire / 4
	t.Cleanup(func() { grafanaKeepAliveEvery = every })
	const live = "the-pasted-session-value"
	g := newCookieGrafana(t, http.NotFoundHandler(), live)
	g.mu.Lock()
	g.retireAfter = retire
	g.mu.Unlock()
	file := cookieFile(t, live)
	addr, warn, stop := startServeArgs(t, []string{"--grafana", g.URL, "--grafana-cookie-file", file,
		"--ca-file", caFile(t, g.Server), "--cache-dir", t.TempDir(), "--namespace", sweepNS})
	require.NotEmpty(t, addr, "stderr: %s", warn.String())

	time.Sleep(3*retire + retire/2)
	// Eventually, not at once: a rotation may be in flight, Grafana's new
	// value set and not yet written back.
	held := ""
	assert.Eventually(t, func() bool {
		b, err := os.ReadFile(file)
		if err != nil {
			return false
		}
		held = parseGrafanaSession(string(b))
		valid, _, _ := g.state()
		return held == valid && signsIn(g, held)
	}, retire, 5*time.Millisecond, "after %v idle the file holds the value Grafana takes", 3*retire+retire/2)
	_, rotations, _ := g.state()
	assert.GreaterOrEqual(t, rotations, 3)
	assert.True(t, strings.HasPrefix(held, "rotated-session-"), "a value rotated to")
	require.NoError(t, stop())
	assert.Equal(t, 1, strings.Count(warn.String(), keepAliveLine), "said once: %s", warn.String())
	assert.NotContains(t, warn.String(), live)
	assert.NotContains(t, warn.String(), "rotated-session-")
}

// The keep-alive on an ended session says so once, however many rotations
// Grafana refuses, and keeps the session pasted into the file next.
func TestGrafanaSession_KeepAliveSaysOnceWhenRefusedAndTakesAPaste(t *testing.T) {
	const live, stale = "the-live-session-value", "ended-session-value-9876"
	g := newCookieGrafana(t, http.NotFoundHandler(), live)
	file := cookieFile(t, stale)
	var warn safeBuffer
	f := captureFlags{cookieFile: file, caFile: caFile(t, g.Server), timeout: 10 * time.Second}
	hc, err := f.httpClient(g.URL+grafanaPrefix, &warn)
	require.NoError(t, err)
	s := grafanaSessionOf(hc)
	require.NotNil(t, s)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.keepAlive(ctx, 20*time.Millisecond)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	time.Sleep(200 * time.Millisecond)
	_, rotations, _ := g.state()
	assert.Zero(t, rotations, "Grafana rotates no ended session")
	assert.Equal(t, 1, strings.Count(warn.String(), grafanaSessionEnded+": rotating it to keep it alive failed"), "said once: %s", warn.String())

	// A paste of another size, so the file's stamp moves however coarse the
	// file system's clock.
	require.NoError(t, os.WriteFile(file, []byte(live+"\n"), 0o600))
	require.Eventually(t, func() bool {
		_, n, _ := g.state()
		return n >= 2
	}, 5*time.Second, 10*time.Millisecond, "the paste is rotated, and kept rotating")
	cancel()
	<-done
	// The value rotated to: the last rotation may have been cut short by
	// the cancel, after Grafana set a newer one.
	b, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(parseGrafanaSession(string(b)), "rotated-session-"), "the file holds a value rotated to")
	assert.Equal(t, 1, strings.Count(warn.String(), keepAliveLine), "said once: %s", warn.String())
	for _, v := range []string{live, stale, "rotated-session-"} {
		assert.NotContains(t, warn.String(), v)
	}
}
