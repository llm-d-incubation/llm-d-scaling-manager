package main

import (
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// decidedCycles replays the controller as shipped over req and counts the
// cycles and those it decided.
func decidedCycles(t *testing.T, src *servedSources, req whatifapi.InputsRequest) (n, decided int) {
	t.Helper()
	st, err := src.ReplayController(context.Background(), req, whatifapi.ControllerAsShipped, whatifapi.ControllerSLO{})
	require.NoError(t, err)
	defer func() { require.NoError(t, st.Close()) }()
	for {
		c, ok, err := st.Next(context.Background())
		require.NoError(t, err)
		if !ok {
			return n, decided
		}
		n++
		if c.Controller.ProvidedRead {
			decided++
		}
	}
}

// The controller is replayed over a live Prometheus window from the
// recording its inputs captured, kept by the window's namespace and ends:
// the same cycles as the recording replayed, and Prometheus is not read
// again. A window not kept is captured again, and a window with no ends is
// refused.
func TestServeController_ReplaysALiveWindowFromItsCapture(t *testing.T) {
	gz, err := os.ReadFile(threePods)
	require.NoError(t, err)
	data, err := gunzipped(gz)
	require.NoError(t, err)
	from, to := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC), time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)
	// A Prometheus nothing listens on: a read of it fails at once.
	src := &servedSources{warn: io.Discard, allowed: []string{"ns"},
		window: captureFlags{prometheus: "http://127.0.0.1:1", namespace: "ns", timeout: 2 * time.Second}}
	src.windows.keep("ns", from, to, data)

	live := whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{Kind: whatifapi.SourcePrometheus, Namespace: "ns",
		From: from.Format(time.RFC3339Nano), To: to.Format(time.RFC3339Nano)}}
	start := time.Now()
	n, decided := decidedCycles(t, src, live)
	t.Logf("replayed %d cycles (%d decided) of a %d-byte window recording in %s", n, decided, len(data), time.Since(start))
	rec := &servedSources{warn: io.Discard, recordings: "../../internal/engines/analyzers/learnreplay/testdata/goldens/ttft-three-pods"}
	wn, wdecided := decidedCycles(t, rec, whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "recording.jsonl.gz"}})
	assert.Positive(t, decided, "the replayed controller decided the model")
	assert.Equal(t, wn, n, "the window's cycles are the recording's")
	assert.Equal(t, wdecided, decided)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	later := *live.Source
	later.To = to.Add(time.Minute).Format(time.RFC3339Nano)
	_, err = src.ReplayController(ctx, whatifapi.InputsRequest{Source: &later}, whatifapi.ControllerAsShipped, whatifapi.ControllerSLO{})
	assert.Error(t, err, "a window not kept is read from Prometheus again")

	open := *live.Source
	open.From, open.To = "", ""
	_, err = src.ReplayController(ctx, whatifapi.InputsRequest{Source: &open}, whatifapi.ControllerAsShipped, whatifapi.ControllerSLO{})
	assert.ErrorContains(t, err, "both ends")
}
