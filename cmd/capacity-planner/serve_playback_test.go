package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// replayAPI is the API in replay mode on the q32 golden, read at snapshots
// snapshots, with its playback run until the test ends, and the passes its
// source opened.
func replayAPI(t *testing.T, snapshots int) (http.Handler, *atomic.Int64) {
	t.Helper()
	dir := t.TempDir()
	b, err := os.ReadFile(q32Recording)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "q32.jsonl.gz"), b, 0o644))
	var passes atomic.Int64
	src := &servedSources{recordings: dir, warn: io.Discard, onPass: func(int) { passes.Add(1) }}
	api := whatifapi.New(whatifapi.Config{Resolver: src, WhatifSchema: "schema-v3",
		Playback: &whatifapi.PlaybackConfig{Source: "q32.jsonl.gz", Snapshots: snapshots, Window: 30 * time.Minute}})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go api.RunPlayback(ctx)
	return api.Handler(), &passes
}

// replayGet is GET /v1/replay, or POST with body.
func replayGet(t *testing.T, h http.Handler, body any) whatifapi.PlaybackState {
	t.Helper()
	var code int
	var raw []byte
	if body == nil {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/replay", nil))
		code, raw = rec.Code, rec.Body.Bytes()
	} else {
		code, raw = apiPost(t, h, "/v1/replay", body)
	}
	require.Equal(t, http.StatusOK, code, "%s", raw)
	var st whatifapi.PlaybackState
	require.NoError(t, json.Unmarshal(raw, &st))
	return st
}

// The figures the cursor stands at, at every snapshot, are the bytes a
// direct inputs request at that cycle answers on a server that never played
// the recording back; the page's request for them is a lookup, opening no
// pass over the recording.
func TestServeReplayFiguresAreADirectInputsAtTheCycle(t *testing.T) {
	h, passes := replayAPI(t, 4)
	var st whatifapi.PlaybackState
	require.Eventually(t, func() bool {
		st = replayGet(t, h, nil)
		return st.Status != whatifapi.PlaybackWarming
	}, 5*time.Minute, 100*time.Millisecond)
	require.Equal(t, whatifapi.PlaybackReady, st.Status, st.Detail)
	// The snapshots are fitted after the replay, one at a time.
	require.Eventually(t, func() bool {
		st = replayGet(t, h, nil)
		return st.Resolved == len(st.Snapshots)
	}, 5*time.Minute, 100*time.Millisecond)
	for _, x := range st.SnapshotStates {
		require.Equal(t, whatifapi.SnapshotHeld, x.Status, "cycle %d: %s", x.Cycle, x.Detail)
	}
	require.Len(t, st.Snapshots, 4)
	require.Equal(t, st.TotalCycles, st.Snapshots[3])

	direct, _ := servedAPI(t)
	ids := map[string]int{}
	for _, c := range st.Snapshots {
		at := replayGet(t, h, whatifapi.PlaybackRequest{SeekCycle: c})
		require.Equal(t, c, at.Cycle)
		require.Equal(t, c, at.FiguresCycle)
		require.NotNil(t, at.Inputs)

		before := passes.Load()
		code, replayed := apiPost(t, h, "/v1/inputs", at.Inputs)
		require.Equal(t, http.StatusOK, code, "%s", replayed)
		assert.Equal(t, before, passes.Load(), "cycle %d: the page's request is a lookup", c)

		off := false
		code, want := apiPost(t, direct, "/v1/inputs", whatifapi.InputsRequest{SelfCheck: &off,
			Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "q32.jsonl.gz", Cycle: c}})
		require.Equal(t, http.StatusOK, code, "%s", want)
		assert.JSONEq(t, string(want), string(replayed), "cycle %d: the snapshot is the direct inputs at its cycle", c)

		var doc whatifapi.InputsResponse
		require.NoError(t, json.Unmarshal(replayed, &doc))
		assert.Equal(t, c, doc.Source.Cycle)
		ids[doc.InputsID] = c
	}
	// The check above is not vacuous: every snapshot is a state of its own.
	assert.Len(t, ids, 4, "each snapshot has its own inputs")

	// The Live check: the planner at an earlier snapshot predicting a later
	// one is the later one split at the earlier's cycle, its fit read again.
	byCycle := map[int]string{}
	for id, c := range ids {
		byCycle[c] = id
	}
	fitAt := replayGet(t, h, whatifapi.PlaybackRequest{SeekCycle: st.Snapshots[0]}).At
	code, replayed := apiPost(t, h, "/v1/backtest", whatifapi.BacktestRequest{InputsID: byCycle[st.Snapshots[0]],
		TestInputsID: byCycle[st.Snapshots[2]], Step: "5m"})
	require.Equal(t, http.StatusOK, code, "%s", replayed)
	code, want := apiPost(t, direct, "/v1/backtest", whatifapi.BacktestRequest{InputsID: byCycle[st.Snapshots[2]],
		FitUntil: fitAt.UTC().Format(time.RFC3339Nano), Step: "5m"})
	require.Equal(t, http.StatusOK, code, "%s", want)
	// The fit is the same state under another id (a split's fit names its
	// variants), so the ids are set aside, and every figure compared.
	var got, exp map[string]any
	require.NoError(t, json.Unmarshal(replayed, &got))
	require.NoError(t, json.Unmarshal(want, &exp))
	assert.Equal(t, byCycle[st.Snapshots[0]], got["fit"].(map[string]any)["inputsId"], "the fit is the snapshot")
	for _, m := range []map[string]any{got, exp} {
		delete(m, "backtestId")
		delete(m["fit"].(map[string]any), "inputsId")
	}
	assert.Equal(t, exp, got, "the Live check is the split at the fit's cycle")
	steps, _ := got["steps"].([]any)
	require.NotEmpty(t, steps, "a check with steps to compare")

	// The page's Live check prices on the snapshot every other view does:
	// in-sample, every step of the recording, the snapshot's own models.
	code, body := apiPost(t, h, "/v1/backtest", whatifapi.BacktestRequest{InputsID: byCycle[st.Snapshots[2]], InSample: true, Step: "5m"})
	require.Equal(t, http.StatusOK, code, "%s", body)
	var in whatifapi.BacktestResponse
	require.NoError(t, json.Unmarshal(body, &in))
	assert.Equal(t, byCycle[st.Snapshots[2]], in.Fit.InputsID, "the fit is the snapshot itself")
	assert.Equal(t, st.TotalCycles, in.Test.Cycles, "every cycle of the recording is priced")
	require.NotEmpty(t, in.VerdictLines)
	assert.Contains(t, in.VerdictLines[0], "In-sample")
	assert.NotEmpty(t, in.Steps)
}

// staircaseC is a lab P/D recording whose policy sets an SLO of its own (a
// TTFT target, no TPOT), each variant held at two replicas.
const staircaseC = "../../internal/engines/analyzers/learnreplay/testdata/goldens/ttft-staircase-c-on/recording.jsonl.gz"

// In replay mode the controller is replayed at the day plan's SLO, as if
// someone set its SLO analyzer to the page's: a TPOT target that binds
// decode (10 ms on this recording) has it ask for more decode replicas
// (Needed) than one that does not, and two targets that do not bind order
// alike. Planned does not move here: every variant is held at two
// replicas (TestServeController_PlannedMovesWithTheSLOWhereItBinds is
// Planned moving on a recording whose ceiling leaves it room). Before, the
// replay ran once at the server's SLO, and a page SLO moved nothing.
func TestServeReplay_TheControllerIsReplayedAtThePagesSLO(t *testing.T) {
	dir := t.TempDir()
	b, err := os.ReadFile(staircaseC)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "c.jsonl.gz"), b, 0o644))
	src := &servedSources{recordings: dir, warn: io.Discard}
	api := whatifapi.New(whatifapi.Config{Resolver: src, WhatifSchema: "schema-v3",
		Playback: &whatifapi.PlaybackConfig{Source: "c.jsonl.gz", Snapshots: 2, Window: 2 * time.Hour}})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go api.RunPlayback(ctx)
	h := api.Handler()
	var st whatifapi.PlaybackState
	require.Eventually(t, func() bool {
		st = replayGet(t, h, nil)
		return st.Status != whatifapi.PlaybackWarming
	}, 5*time.Minute, 100*time.Millisecond)
	require.Equal(t, whatifapi.PlaybackReady, st.Status, st.Detail)
	// The cursor at the last cycle: the replay runs over the whole recording.
	require.Eventually(t, func() bool {
		st = replayGet(t, h, whatifapi.PlaybackRequest{SeekCycle: st.TotalCycles})
		return st.Inputs != nil && st.FiguresCycle == st.TotalCycles
	}, 5*time.Minute, 100*time.Millisecond)
	code, body := apiPost(t, h, "/v1/inputs", st.Inputs)
	require.Equal(t, http.StatusOK, code, "%s", body)
	var in whatifapi.InputsResponse
	require.NoError(t, json.Unmarshal(body, &in))

	// decode is the replayed controller's decode Needed and Planned summed
	// over the day plan's buckets at a TPOT target, once its replay is done.
	decode := func(tpot float64) (needed, planned int) {
		t.Helper()
		req := whatifapi.DayPlanRequest{InputsID: in.InputsID, Step: "5m", ControllerReplay: whatifapi.ControllerAsShipped,
			SLO: &whatifapi.SLORequest{TPOT: &whatifapi.Objective{Statistic: "mean", Target: &tpot}}}
		var plan whatifapi.DayPlanResponse
		require.Eventually(t, func() bool {
			code, body := apiPost(t, h, "/v1/dayplan", req)
			require.Equal(t, http.StatusOK, code, "%s", body)
			plan = whatifapi.DayPlanResponse{}
			require.NoError(t, json.Unmarshal(body, &plan))
			require.NotNil(t, plan.ControllerReplay)
			require.NotEqual(t, whatifapi.ControllerFailed, plan.ControllerReplay.Status, plan.ControllerReplay.Detail)
			return plan.ControllerReplay.Status == whatifapi.ControllerDone
		}, 5*time.Minute, 50*time.Millisecond)
		for _, b := range plan.Buckets {
			if c := b.ControllerReplayed; c != nil && c.Needed != nil && c.Planned != nil {
				needed += c.Needed.Decode
				planned += c.Planned.Decode
			}
		}
		require.Positive(t, planned, "the replay reached the buckets")
		return needed, planned
	}
	tightX, tightY := decode(0.01)
	looseX, looseY := decode(2)
	otherX, otherY := decode(1)
	t.Logf("decode Needed/Planned over the buckets: 10ms %d/%d, 2s %d/%d, 1s %d/%d", tightX, tightY, looseX, looseY, otherX, otherY)
	assert.Greater(t, tightX, looseX, "Needed rises at the TPOT target that binds")
	assert.Equal(t, tightY, looseY, "Planned is held at the variants' two replicas")
	assert.Equal(t, looseX, otherX, "two targets that do not bind: the same Needed")
	assert.Equal(t, looseY, otherY, "and the same Planned")
}
