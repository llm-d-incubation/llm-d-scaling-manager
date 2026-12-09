package prometheus

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/api"
	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// queryRecorder is a Prometheus stand-in that records the namespace each
// query named, on its URL and in its form.
type queryRecorder struct {
	mu            sync.Mutex
	url, form     []string
	methods       []string
	queriesServed int
}

func (q *queryRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	urlNS := r.URL.Query()["namespace"]
	_ = r.ParseForm()
	q.mu.Lock()
	q.url = append(q.url, urlNS...)
	q.form = append(q.form, r.PostForm["namespace"]...)
	q.methods = append(q.methods, r.Method)
	q.queriesServed++
	q.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
}

func queryThrough(t *testing.T, env map[string]string) *queryRecorder {
	t.Helper()
	rec := &queryRecorder{}
	srv := httptest.NewServer(rec)
	t.Cleanup(srv.Close)
	env["PROMETHEUS_BASE_URL"] = srv.URL
	env[envPrometheusAllowHTTP] = "true"
	cfg := testConfigFromEnv(t, env)
	cc, err := CreatePrometheusClientConfig(cfg)
	require.NoError(t, err)
	client, err := api.NewClient(*cc)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// A query that names another namespace in its parameter: the key wins.
	_, _, _, err = promv1.NewAPI(client).Query(ctx, `up{namespace="other"}`, time.Now())
	require.NoError(t, err)
	return rec
}

// PROMETHEUS_QUERY_NAMESPACE puts namespace= on every query, on the URL and
// in the POST form the client sends; unset, none is sent.
func TestQueryNamespace_EveryQueryNamesIt(t *testing.T) {
	rec := queryThrough(t, map[string]string{"PROMETHEUS_QUERY_NAMESPACE": " cl1-run "})
	require.Positive(t, rec.queriesServed)
	assert.Equal(t, []string{"cl1-run"}, rec.url, "methods %v", rec.methods)
	if rec.methods[0] == http.MethodPost {
		assert.Equal(t, []string{"cl1-run"}, rec.form)
	}

	off := queryThrough(t, map[string]string{})
	require.Positive(t, off.queriesServed)
	assert.Empty(t, off.url)
	assert.Empty(t, off.form)
}
