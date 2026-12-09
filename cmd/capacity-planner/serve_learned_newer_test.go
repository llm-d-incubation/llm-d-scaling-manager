package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// exportStateAt is GET /v1/state/export?query of h: its code, body and
// headers.
func exportStateAt(t *testing.T, h http.Handler, query url.Values) (int, []byte) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/state/export?"+query.Encode(), nil))
	return rec.Code, rec.Body.Bytes()
}

// importStateAt is POST /v1/state/import?query of file to h: its code and
// body.
func importStateAt(t *testing.T, h http.Handler, file []byte, query url.Values) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/state/import?"+query.Encode(), bytes.NewReader(file))
	req.Header.Set("Content-Type", "application/gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// A page reads the live window with no model named (the window's only
// one) and then exports its state naming the model the inputs answered
// for: the export finds it by the model the state is of, as an import
// does; a model the window has no state of is refused.
func TestServeLearned_ExportByTheModelTheInputsName(t *testing.T) {
	p := newSlowProm(t, 0, "", false)
	now := sweepLiveNow
	h := whatifapi.New(whatifapi.Config{Resolver: liveSources(p.url(), &now, io.Discard)}).Handler()
	code, body, in := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	require.NotEmpty(t, in.Model)

	code, all := exportStateAt(t, h, url.Values{"namespace": {sweepNS}})
	require.Equal(t, http.StatusOK, code, string(all))
	code, named := exportStateAt(t, h, url.Values{"namespace": {sweepNS}, "model": {in.Model}})
	require.Equal(t, http.StatusOK, code, "export of model %s: %s", in.Model, named)
	assert.True(t, bytes.Equal(all, named), "the same state, named by its model")

	code, body = exportStateAt(t, h, url.Values{"namespace": {sweepNS}, "model": {"other-org/other-model"}})
	assert.Equal(t, http.StatusBadRequest, code, string(body))
	assert.Contains(t, string(body), "other-org/other-model")
}

// A state file older than the state the window holds is refused, 409
// NewerStateHeld, saying the file is older, and the window keeps its own;
// with confirm=1 it
// replaces it, and the answer says it replaced a newer one.
func TestServeLearned_ImportRefusesAnOlderState(t *testing.T) {
	p := newSlowProm(t, 0, "", false)
	now := sweepEarlier
	h := whatifapi.New(whatifapi.Config{Resolver: liveSources(p.url(), &now, io.Discard)}).Handler()
	code, body, first := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	code, older := exportStateAt(t, h, nil)
	require.Equal(t, http.StatusOK, code, string(older))

	now = sweepLiveNow
	code, body, next := askLive(t, h)
	require.Equal(t, http.StatusOK, code, string(body))
	require.Greater(t, next.Source.Learned.Cycles, first.Source.Learned.Cycles, "the second read learned more")
	code, newer := exportStateAt(t, h, nil)
	require.Equal(t, http.StatusOK, code, string(newer))

	code, body = importStateAt(t, h, older, url.Values{"model": {next.Model}})
	require.Equal(t, http.StatusConflict, code, string(body))
	var refusal whatifapi.ErrorResponse
	require.NoError(t, json.Unmarshal(body, &refusal))
	assert.Equal(t, whatifapi.ReasonNewerState, refusal.Reason)
	assert.Contains(t, refusal.Error, "older")
	assert.Contains(t, refusal.Error, whatifapi.StateReplaceNewerParam+"=1")
	code, kept := exportStateAt(t, h, nil)
	require.Equal(t, http.StatusOK, code, string(kept))
	assert.True(t, bytes.Equal(newer, kept), "the newer state is kept")

	// The same file, or a newer one, loads without asking.
	code, body = importStateAt(t, h, newer, nil)
	require.Equal(t, http.StatusOK, code, string(body))
	var same whatifapi.LearnedInfo
	require.NoError(t, json.Unmarshal(body, &same))
	require.NotNil(t, same.Replaced)
	assert.False(t, same.Replaced.Newer)

	code, body = importStateAt(t, h, older, url.Values{"model": {next.Model}, whatifapi.StateReplaceNewerParam: {"1"}})
	require.Equal(t, http.StatusOK, code, string(body))
	var info whatifapi.LearnedInfo
	require.NoError(t, json.Unmarshal(body, &info))
	assert.Equal(t, first.Source.Learned.Cycles, info.Cycles)
	require.NotNil(t, info.Replaced)
	assert.True(t, info.Replaced.Newer)
	assert.Equal(t, next.Source.Learned.Cycles, info.Replaced.Cycles)

	code, body = importStateAt(t, h, older, url.Values{whatifapi.StateReplaceNewerParam: {"maybe"}})
	assert.Equal(t, http.StatusBadRequest, code, string(body))
}
