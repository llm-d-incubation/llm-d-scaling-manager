package whatifapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi/apitest"
)

// fakeClock is a clock that moves only when told.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }
func (c *fakeClock) step(ms int)    { c.t = c.t.Add(time.Duration(ms) * time.Millisecond) }

// Each stage is charged its own time alone: a stage inside another is taken
// out of the outer one, a stage left open is closed with its parent, and the
// stages and other add up to the total.
func TestTimingChargesEachStageItsOwnTime(t *testing.T) {
	c := &fakeClock{t: time.Unix(0, 0)}
	tm := newTiming(c.now)
	c.step(1) // other
	endCurves := tm.Stage(StageCurves)
	c.step(10)
	endCorners := tm.Stage(StageCorners)
	c.step(30)
	endCorners()
	c.step(5)
	endCurves()
	endLimits := tm.Stage(StageLimits)
	c.step(4)
	tm.Stage(StageCorners) // left open: closed with the limits
	c.step(6)
	endLimits()
	tm.Add(StageWait, 2*time.Millisecond)
	c.step(2) // the wait, measured by its caller
	c.step(3) // other
	got, order, err := apitest.ParseServerTiming(tm.header())
	require.NoError(t, err)
	assert.Equal(t, []string{StageCorners, StageCurves, StageLimits, StageWait, StageOther, StageTotal}, order)
	assert.Equal(t, map[string]apitest.Timing{
		StageCurves:  {Ms: 15, Calls: 1},
		StageCorners: {Ms: 36, Calls: 2},
		StageLimits:  {Ms: 4, Calls: 1},
		StageWait:    {Ms: 2, Calls: 1},
		StageOther:   {Ms: 4},
		StageTotal:   {Ms: 61},
	}, got)

	// Once written, the record is closed.
	tm.Add(StageWait, time.Second)
	again, _, err := apitest.ParseServerTiming(tm.header())
	require.NoError(t, err)
	assert.Equal(t, 2.0, again[StageWait].Ms)
}

// A nil Timing, outside a request, records nothing and does not panic.
func TestTimingNilIsANoOp(t *testing.T) {
	var tm *Timing
	tm.Stage(StageCurves)()
	tm.Add(StageWait, time.Second)
	assert.True(t, tm.clock().IsZero())
	StageOf(context.Background(), StageCurves)()
	assert.Nil(t, timingOf(context.Background()))
}

// timedRequest is a request with the response's Server-Timing read, and the time
// the handler took as the caller saw it.
func timedRequest(t *testing.T, h http.Handler, method, path string, body []byte) (int, map[string]apitest.Timing, time.Duration) {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	start := time.Now()
	h.ServeHTTP(rec, req)
	wall := time.Since(start)
	header := rec.Header().Get("Server-Timing")
	require.NotEmpty(t, header, "%s %s answered no Server-Timing", method, path)
	got, _, err := apitest.ParseServerTiming(header)
	require.NoError(t, err, header)
	return rec.Code, got, wall
}

// Every response carries the header, errors and the page included, and its
// stages add up to its total, which is no more than the handler's time.
func TestServerTimingOnEveryResponse(t *testing.T) {
	h, _, _ := counted(t)
	for _, c := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodGet, "/v1/sources", "", http.StatusOK},
		{http.MethodPost, "/v1/inputs", `{"source": {"kind": "recording", "name": "run.jsonl.gz"}}`, http.StatusOK},
		{http.MethodPost, "/v1/plan", `{"inputsId": "sha256:none"}`, http.StatusNotFound},
		{http.MethodPost, "/v1/plan", `{`, http.StatusBadRequest},
		{http.MethodGet, "/v1/nothing", "", http.StatusNotFound},
		{http.MethodGet, "/", "", http.StatusOK},
	} {
		code, got, wall := timedRequest(t, h, c.method, c.path, []byte(c.body))
		assert.Equal(t, c.status, code, "%s %s", c.method, c.path)
		require.Contains(t, got, StageTotal, "%s %s", c.method, c.path)
		require.Contains(t, got, StageOther, "%s %s", c.method, c.path)
		sumsToTotal(t, got, c.method+" "+c.path)
		assert.LessOrEqual(t, got[StageTotal].Ms, float64(wall.Microseconds())/1000+0.001, "%s %s", c.method, c.path)
	}
}

// The header names what a plan priced: a new fleet's curves and limits, once
// each, and a cached plan none.
func TestServerTimingNamesThePlansStages(t *testing.T) {
	h, curves, limits := counted(t)
	id := inputsOf(t, h)
	body := []byte(`{"inputsId": "` + id + `", "traffic": {"classes": {"critical": {"rate": 4}}}}`)
	code, got, _ := timedRequest(t, h, http.MethodPost, "/v1/plan", body)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, 1, *curves)
	assert.Equal(t, apitest.Timing{Ms: got[StageCurves].Ms, Calls: 1}, got[StageCurves])
	assert.Equal(t, 1, got[StageLimits].Calls)
	assert.Equal(t, 1, got[StagePlan].Calls)

	code, got, _ = timedRequest(t, h, http.MethodPost, "/v1/plan", body)
	require.Equal(t, http.StatusOK, code)
	assert.NotContains(t, got, StageCurves, "a cached plan priced curves")
	assert.NotContains(t, got, StageLimits, "a cached plan priced limits")
	assert.NotContains(t, got, StagePlan, "a cached plan priced")
	assert.Equal(t, 1, *curves)
	assert.Equal(t, 1, *limits)
}

// The page session's counts of curves and limits priced, read from the
// headers, are the server's own counts (the hooks TestCaching reads).
func TestPageSessionCountsMatchTheHooks(t *testing.T) {
	h, curves, limits := counted(t)
	steps, err := apitest.PageSession(h, map[string]any{"source": map[string]any{"kind": SourceRecording, "name": "run.jsonl.gz"}})
	require.NoError(t, err)
	require.Greater(t, len(steps), 10, "the session stopped early")
	require.Positive(t, *curves)
	require.Positive(t, *limits)
	assert.Equal(t, *curves, apitest.Count(steps, StageCurves))
	assert.Equal(t, *limits, apitest.Count(steps, StageLimits))
	for _, s := range steps {
		assert.Contains(t, s.Timing, StageTotal, s.Name)
	}
}

// Opens of one source at once share one call: each caller that waited on
// another's names wait once, for at least the time the call was held, and
// the caller that ran it names none. The wait is charged at the top level,
// so each caller's entries still add up to its total.
func TestServerTimingNamesTheWaitOfASharedOpen(t *testing.T) {
	const held = 20 * time.Millisecond
	r := &versionedResolver{version: "v1", gate: make(chan struct{})}
	s := New(Config{Resolver: r, WhatifSchema: "schema-v3"})
	h := s.Handler()
	key, _ := s.openKey(context.Background(), openReq("model-01"), "")
	require.NotEmpty(t, key)
	body, err := json.Marshal(openReq("model-01"))
	require.NoError(t, err)
	const n = 3
	codes := make([]int, n)
	headers := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			req := httptest.NewRequest(http.MethodPost, "/v1/inputs", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			codes[i], headers[i] = rec.Code, rec.Header().Get("Server-Timing")
		})
	}
	require.Eventually(t, func() bool { return s.openFlight.waiters(key) == n-1 }, 10*time.Second, time.Millisecond,
		"the opens did not join one flight")
	time.Sleep(held)
	close(r.gate)
	wg.Wait()
	require.EqualValues(t, 1, r.resolves.Load(), "premise: the opens shared one resolve")

	waited := 0
	for i := range n {
		require.Equal(t, http.StatusOK, codes[i])
		got, _, err := apitest.ParseServerTiming(headers[i])
		require.NoError(t, err, headers[i])
		if w, ok := got[StageWait]; ok {
			waited++
			assert.Equal(t, 1, w.Calls, headers[i])
			assert.GreaterOrEqual(t, w.Ms, float64(held.Microseconds())/1000, "the wait is shorter than the call was held: %s", headers[i])
		}
		sumsToTotal(t, got, headers[i])
	}
	assert.Equal(t, n-1, waited, "every caller but the one that ran the open names wait, and that one does not")
}

// A plan two requests ask at once is priced once: the one that joined names
// wait once, for at least the time the pricing was held, the one that priced
// it names none, and each one's entries still add up to its total. The wait
// is one instrumentation (flight.doFor) for every flight; this pins it on a
// second one.
func TestServerTimingNamesTheWaitOfASharedPlan(t *testing.T) {
	const held = 20 * time.Millisecond
	r := &stubResolver{}
	s := New(Config{Resolver: r, WhatifSchema: "schema-v3"})
	h := s.Handler()
	id := inputsOf(t, h)
	req := PlanRequest{InputsID: id, Traffic: &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: f64(4)}}}}
	e, _ := s.inputs.get(id)
	sc, err := scenarioOf(&e.doc, req)
	require.NoError(t, err)
	key := contentID("scenario", sc)
	body, err := json.Marshal(req)
	require.NoError(t, err)

	r.gate = make(chan struct{})
	const n = 2
	codes := make([]int, n)
	headers := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			rq := httptest.NewRequest(http.MethodPost, "/v1/plan", bytes.NewReader(body))
			rq.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, rq)
			codes[i], headers[i] = rec.Code, rec.Header().Get("Server-Timing")
		})
	}
	require.Eventually(t, func() bool { return s.planFlight.waiters(key) == n-1 }, 10*time.Second, time.Millisecond,
		"the plans did not join one flight")
	time.Sleep(held)
	close(r.gate)
	wg.Wait()

	waited := 0
	for i := range n {
		require.Equal(t, http.StatusOK, codes[i], headers[i])
		got, _, err := apitest.ParseServerTiming(headers[i])
		require.NoError(t, err, headers[i])
		if w, ok := got[StageWait]; ok {
			waited++
			assert.Equal(t, 1, w.Calls, headers[i])
			assert.GreaterOrEqual(t, w.Ms, float64(held.Microseconds())/1000, "the wait is shorter than the plan was held: %s", headers[i])
			assert.NotContains(t, got, StagePlan, "the plan that waited priced: %s", headers[i])
		} else {
			assert.Contains(t, got, StagePlan, "the plan that ran names no plan stage: %s", headers[i])
		}
		sumsToTotal(t, got, headers[i])
	}
	assert.Equal(t, n-1, waited, "the plan that joined names wait, and the one that priced does not")
}

// sumsToTotal holds a header's entries to its total: each is rounded to the
// microsecond.
func sumsToTotal(t *testing.T, got map[string]apitest.Timing, msg string) {
	t.Helper()
	sum := 0.0
	for name, e := range got {
		if name != StageTotal {
			sum += e.Ms
		}
	}
	assert.InDelta(t, got[StageTotal].Ms, sum, 0.001*float64(len(got)), msg)
}
