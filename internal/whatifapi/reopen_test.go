package whatifapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// versionedResolver is the stub with a version per source
// (SourceIdentifier): version, "" for none. It counts the resolves, and the
// versions asked for given the version it names (previous), and gate, when
// set, holds each resolve until it is closed.
type versionedResolver struct {
	stubResolver
	mu       sync.Mutex
	version  string
	resolves atomic.Int64
	given    atomic.Int64
	gate     chan struct{}
	bytes    int
}

func (r *versionedResolver) setVersion(v string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.version = v
}

func (r *versionedResolver) SourceVersion(_ context.Context, _ InputsRequest, previous string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if previous != "" && previous == r.version {
		r.given.Add(1)
	}
	return r.version, r.version != ""
}

func (r *versionedResolver) Resolve(ctx context.Context, req InputsRequest) (*Resolved, error) {
	r.resolves.Add(1)
	if r.gate != nil {
		<-r.gate
	}
	res, err := r.stubResolver.Resolve(ctx, req)
	if err == nil {
		res.Bytes = r.bytes
	}
	return res, err
}

func openReq(model string) InputsRequest {
	return InputsRequest{Model: model, Source: &SourceRequest{Kind: SourceRecording, Name: "run.jsonl.gz"}}
}

// A reopen of a source whose version has not moved is a lookup: the same
// bytes, no resolve, and a plan on the id it names prices. A version that
// moved, a source with none, and inputs the cache dropped are resolved
// again, as every open was before. The check after a resolve asks for the
// version given the one it looked up (SourceIdentifier's previous), so that
// a source whose marks did not move is not read in full a second time.
func TestReopenIsALookup(t *testing.T) {
	r := &versionedResolver{version: "v1"}
	s := New(Config{Resolver: r, WhatifSchema: "schema-v3"})
	h := s.Handler()
	open := func(model string) []byte {
		t.Helper()
		code, body := post(t, h, "/v1/inputs", openReq(model))
		require.Equal(t, http.StatusOK, code, string(body))
		return body
	}
	first := open("model-01")
	require.EqualValues(t, 1, r.resolves.Load())
	assert.EqualValues(t, 1, r.given.Load(), "the check after the resolve did not give the version it looked up")
	again := open("model-01")
	assert.EqualValues(t, 1, r.resolves.Load(), "a reopen of an unchanged source resolved it again")
	assert.Equal(t, string(first), string(again), "a reopen answered other bytes")
	var doc InputsResponse
	require.NoError(t, json.Unmarshal(again, &doc))
	code, body := post(t, h, "/v1/plan", PlanRequest{InputsID: doc.InputsID})
	assert.Equal(t, http.StatusOK, code, string(body))

	// Another request on the same version is its own open.
	open("ctx-16k")
	assert.EqualValues(t, 2, r.resolves.Load())

	// The version moved: resolved again, then a lookup again.
	r.setVersion("v2")
	open("model-01")
	assert.EqualValues(t, 3, r.resolves.Load(), "a changed source was answered from the old version")
	open("model-01")
	assert.EqualValues(t, 3, r.resolves.Load())

	// No version: every open resolves.
	r.setVersion("")
	open("model-01")
	open("model-01")
	assert.EqualValues(t, 5, r.resolves.Load(), "a source with no version was answered from a cache")

	// The inputs dropped from the cache: the reopen resolves, so that the id
	// it answers is held.
	r2 := &versionedResolver{version: "v1", bytes: 100}
	s2 := New(Config{Resolver: r2, WhatifSchema: "schema-v3", MaxInputsBytes: 150})
	h2 := s2.Handler()
	for _, m := range []string{"model-01", "ctx-16k", "model-01"} {
		code, body := post(t, h2, "/v1/inputs", openReq(m))
		require.Equal(t, http.StatusOK, code, string(body))
	}
	assert.EqualValues(t, 3, r2.resolves.Load(), "a reopen answered an id the inputs cache no longer holds")
}

// Opens of one source at once share one resolve, through the open flight,
// and are answered the same bytes; a reopen is answered while every input
// slot is taken.
func TestConcurrentOpensShareOneResolve(t *testing.T) {
	r := &versionedResolver{version: "v1", gate: make(chan struct{})}
	s := New(Config{Resolver: r, WhatifSchema: "schema-v3", MaxInputs: 1})
	h := s.Handler()
	key, _ := s.openKey(context.Background(), openReq("model-01"), "")
	require.NotEmpty(t, key)
	const n = 3
	bodies := make([][]byte, n)
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { codes[i], bodies[i] = post(t, h, "/v1/inputs", openReq("model-01")) })
	}
	require.Eventually(t, func() bool { return s.openFlight.waiters(key) == n-1 }, 10*time.Second, time.Millisecond,
		"the opens did not join one flight")
	close(r.gate)
	wg.Wait()
	for i := range n {
		require.Equal(t, http.StatusOK, codes[i], string(bodies[i]))
		assert.Equal(t, string(bodies[0]), string(bodies[i]))
	}
	assert.EqualValues(t, 1, r.resolves.Load(), "opens of one source at once resolved it more than once")

	// Every slot taken by another source's open: the reopen is answered.
	r.gate = make(chan struct{})
	done := make(chan int)
	go func() {
		code, _ := post(t, h, "/v1/inputs", openReq("ctx-16k"))
		done <- code
	}()
	require.Eventually(t, func() bool { return len(s.inputSlots) == 1 }, 10*time.Second, time.Millisecond)
	code, body := post(t, h, "/v1/inputs", openReq("model-01"))
	assert.Equal(t, http.StatusOK, code, string(body))
	assert.Equal(t, string(bodies[0]), string(body))
	close(r.gate)
	assert.Equal(t, http.StatusOK, <-done)
}

// A caller that shares an open whose own caller's client went away is not
// answered that caller's body, which may carry a self-check stopped by it:
// it resolves again on its own, and is answered what a fresh server answers.
// Before, it was answered the gone caller's body, self-check and all.
func TestSharedOpenOfAGoneCallerResolvesAgain(t *testing.T) {
	r := &versionedResolver{version: "v1", gate: make(chan struct{})}
	s := New(Config{Resolver: r, WhatifSchema: "schema-v3", SelfCheck: true})
	h := s.Handler()
	key, _ := s.openKey(context.Background(), openReq("model-01"), "")
	b, err := json.Marshal(openReq("model-01"))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	leader := make(chan int)
	go func() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/inputs", bytes.NewReader(b)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		leader <- rec.Code
	}()
	require.Eventually(t, func() bool { return r.resolves.Load() == 1 }, 10*time.Second, time.Millisecond)
	var code int
	var body []byte
	waiter := make(chan struct{})
	go func() {
		code, body = post(t, h, "/v1/inputs", openReq("model-01"))
		close(waiter)
	}()
	require.Eventually(t, func() bool { return s.openFlight.waiters(key) == 1 }, 10*time.Second, time.Millisecond)
	cancel()
	close(r.gate)
	<-leader
	<-waiter
	require.Equal(t, http.StatusOK, code, string(body))
	assert.EqualValues(t, 2, r.resolves.Load(), "the caller sharing a gone caller's open was answered its body")
	fresh := New(Config{Resolver: &versionedResolver{version: "v1"}, WhatifSchema: "schema-v3", SelfCheck: true}).Handler()
	_, fb := post(t, fresh, "/v1/inputs", openReq("model-01"))
	// The self-check's own time moves from run to run.
	var got, want InputsResponse
	require.NoError(t, json.Unmarshal(body, &got))
	require.NoError(t, json.Unmarshal(fb, &want))
	require.NotNil(t, got.SelfCheck)
	require.NotNil(t, want.SelfCheck)
	got.SelfCheck.Seconds, want.SelfCheck.Seconds = 0, 0
	assert.Equal(t, want, got)
}
