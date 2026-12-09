package whatifapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	authzv1 "k8s.io/api/authorization/v1"
)

// learnedStub is stubResolver keeping learned states: it exports nothing
// and loads every file.
type learnedStub struct{ stubResolver }

func (*learnedStub) ExportState(context.Context, string, string) ([]byte, string, error) {
	return nil, "", InputErrorf("none")
}

func (*learnedStub) ImportState(context.Context, []byte, string, bool) (LearnedInfo, error) {
	return LearnedInfo{Warm: true}, nil
}

// With Kubernetes authentication a learned state imported is authorized as
// post on its path, as an upload is: a user granted get, the read-only
// API's verb, may not change what the window answers everyone.
func TestStateImportIsAuthorizedAsPost(t *testing.T) {
	c := newCluster("/whatif"+StateImportPath, "")
	h := NewAuthenticator(c, nil, 0, nil).Wrap(New(Config{Resolver: &stubResolver{}}).Handler())
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, StateImportPath, strings.NewReader("x"))
	req.Header.Set("Content-Type", "application/gzip")
	req.Header.Set("Authorization", "Bearer good")
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "may not post /whatif/v1/state/import")
	require.NotNil(t, c.lastSAR.NonResourceAttributes)
	assert.Equal(t, authzv1.NonResourceAttributes{Path: "/whatif/v1/state/import", Verb: "post"}, *c.lastSAR.NonResourceAttributes)
}

// A server whose resolver keeps no learned state answers both state
// endpoints 404; an import of another type than gzip is a 415, so that no
// form a page posts across sites is read.
func TestStateEndpoints(t *testing.T) {
	h := New(Config{Resolver: &stubResolver{}}).Handler()
	for _, r := range []*http.Request{httptest.NewRequest(http.MethodGet, "/v1/state/export", nil),
		httptest.NewRequest(http.MethodPost, StateImportPath, strings.NewReader("x"))} {
		r.Header.Set("Content-Type", "application/gzip")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		assert.Equal(t, http.StatusNotFound, rec.Code, "%s %s: %s", r.Method, r.URL, rec.Body.String())
	}
	h = New(Config{Resolver: &learnedStub{}}).Handler()
	for _, ct := range []string{"text/plain", "application/x-www-form-urlencoded", ""} {
		r := httptest.NewRequest(http.MethodPost, StateImportPath, strings.NewReader("x"))
		r.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		assert.Equal(t, http.StatusUnsupportedMediaType, rec.Code, "%q: %s", ct, rec.Body.String())
	}
}
