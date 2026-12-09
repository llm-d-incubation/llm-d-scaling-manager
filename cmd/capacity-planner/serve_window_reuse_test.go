package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// A second resolve of a live window that did not move, under another
// request (another self-check setting here; the models a fleet's class
// picks, on a server), captures and generates nothing: the recording
// generated for it is answered again, its read says so, and its answer is
// the first one's. The first read reports the time it took.
func TestServeLive_TheSameWindowIsGeneratedOnce(t *testing.T) {
	p := newSlowProm(t, 0, "", false)
	now := sweepLiveNow
	var warn bytes.Buffer
	src := liveSources(p.url(), &now, &warn)
	h := whatifapi.New(whatifapi.Config{Resolver: src}).Handler()
	code, body, first := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	require.NotNil(t, first.Source.Read)
	assert.False(t, first.Source.Read.Reused)
	assert.Greater(t, first.Source.Read.ReadSeconds, 0.0, "the read's measured time")
	generated := strings.Count(warn.String(), "capacity-planner: caveat:")
	require.Positive(t, generated, "a generation says what the capture could not see")
	asked := len(p.data.Requests())

	off := false
	code, body = apiPost(t, h, "/v1/inputs", whatifapi.InputsRequest{SelfCheck: &off,
		Source: &whatifapi.SourceRequest{Kind: whatifapi.SourcePrometheus}})
	require.Equal(t, http.StatusOK, code, string(body))
	var again whatifapi.InputsResponse
	require.NoError(t, json.Unmarshal(body, &again))
	assert.Equal(t, generated, strings.Count(warn.String(), "capacity-planner: caveat:"), "nothing generated again")
	assert.Equal(t, asked, len(p.data.Requests()), "nothing asked of Prometheus")
	require.NotNil(t, again.Source.Read)
	assert.True(t, again.Source.Read.Reused)
	assert.Zero(t, again.Source.Read.RangeQueries)
	assert.Zero(t, again.Source.Read.FetchedSeconds)
	assert.Equal(t, *first.Source.To, *again.Source.To)
	assert.Equal(t, first.Model, again.Model)
	assert.Equal(t, first.Observed, again.Observed, "the same window's figures")
}
