package main

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// On a warm live window the inputs learn from an anchor before the window
// shown, so the recording they keep is of that longer span; the controller
// replayed over the window shown is captured from the samples the inputs
// read, and asks Prometheus nothing. A second replay of it generates
// nothing either.
func TestServeController_AWarmWindowIsReplayedFromWhatIsHeld(t *testing.T) {
	p := newSlowProm(t, 0, "", false)
	now := sweepEarlier
	var warn bytes.Buffer
	src := liveSources(p.url(), &now, &warn)
	h := whatifapi.New(whatifapi.Config{Resolver: src}).Handler()
	code, body, _ := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	now = sweepLiveNow
	code, body, in := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	require.True(t, in.Source.Learned.Warm)
	require.True(t, in.Source.Learned.From.Before(*in.Source.From), "the state learns from before the window shown")

	req := whatifapi.InputsRequest{Model: in.Model, Source: &whatifapi.SourceRequest{Kind: whatifapi.SourcePrometheus,
		From: in.Source.From.Format(time.RFC3339Nano), To: in.Source.To.Format(time.RFC3339Nano)}}
	generations := func() int { return strings.Count(warn.String(), "capacity-planner: caveat:") }
	replay := func() int {
		asked := len(p.data.Requests())
		st, err := src.ReplayController(context.Background(), req, "", whatifapi.ControllerSLO{})
		require.NoError(t, err)
		n := 0
		for {
			_, ok, err := st.Next(context.Background())
			require.NoError(t, err)
			if !ok {
				break
			}
			n++
		}
		require.NoError(t, st.Close())
		require.Positive(t, n, "cycles replayed")
		return len(p.data.Requests()) - asked
	}
	assert.Zero(t, replay(), "the replay asked Prometheus for a window the inputs hold")
	once := generations()
	assert.Zero(t, replay(), "and again")
	assert.Equal(t, once, generations(), "the window shown is generated once")
}
