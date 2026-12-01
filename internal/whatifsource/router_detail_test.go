package whatifsource

import (
	"bytes"
	"context"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource/promtest"
)

// routerDetailTokenQueries is the router-detail histograms read per model.
var routerDetailTokenQueries = []string{registration.QuerySLORouterInputTokenBuckets,
	registration.QuerySLORouterCachedTokenBuckets, registration.QuerySLORouterOutputTokenBuckets}

// routerDetailFleet is detailFleet's decode Pod, and with withDetail the
// router's three token histograms for the model.
func routerDetailFleet(t *testing.T, withDetail bool) *promtest.Server {
	t.Helper()
	srv := promtest.New()
	baseFleet(t, srv, testPod)
	if !withDetail {
		return srv
	}
	model := func(le string) map[string]string {
		return map[string]string{"model_name": testModel, "target_model_name": testModel, "le": le, "namespace": testNS}
	}
	for _, q := range routerDetailTokenQueries {
		srv.Add(promQL(t, q), promtest.Const(model("1024"), 2), promtest.Const(model("+Inf"), 3))
	}
	return srv
}

func routerDetailOpts(t *testing.T, srv *promtest.Server, on bool) Options {
	opts := roleOfOpts(t, srv)
	opts.To = t0.Add((detailSteps - 1) * 15 * time.Second)
	opts.RecordRouterDetail = on
	return opts
}

// With the option, every step's router latency carries the token
// histograms at the capture's step, the start line names
// SchemaRouterDetail, and the generated recording carries both.
func TestCapture_RouterDetailRecordsTheTokenHistograms(t *testing.T) {
	srv := routerDetailFleet(t, true)
	defer srv.Close()
	d, _ := capture(t, routerDetailOpts(t, srv, true))

	assert.Equal(t, learnrec.SchemaRouterDetail, d.start.Schema)
	require.Len(t, d.cycles, detailSteps)
	want := []domain.LengthBucket{{UpperBound: 1024, Rate: 2}, {UpperBound: math.Inf(1), Rate: 3}}
	for i, c := range d.cycles {
		require.NotNil(t, c.Input.RouterLatency, "cycle %d", i)
		assert.Equal(t, want, c.Input.RouterLatency.InputTokenBuckets, "cycle %d", i)
		assert.Equal(t, want, c.Input.RouterLatency.CachedTokenBuckets, "cycle %d", i)
		assert.Equal(t, want, c.Input.RouterLatency.OutputTokenBuckets, "cycle %d", i)
	}
	// Every router-detail query is asked, the prefix one included, and
	// only in the capture's namespace.
	asked := srv.Queries()
	for _, q := range append(routerDetailTokenQueries, registration.QuerySLORouterPrefixPredictedBuckets) {
		assert.Contains(t, asked, promQL(t, q))
	}

	rep, err := learnreplay.Replay(context.Background(), d.raw, learnreplay.Options{Mode: learnreplay.Generate})
	require.NoError(t, err)
	read, err := learnrec.Read(rep.Recording)
	require.NoError(t, err)
	var start learnrec.Start
	require.NoError(t, read.Events[0].DecodeData(&start))
	assert.Equal(t, learnrec.SchemaRouterDetail, start.Schema)
	assert.Contains(t, string(rep.Recording), `"InputTokenBuckets":`)

	// With both options the schema is the newer one.
	both := routerDetailOpts(t, srv, true)
	both.RecordEngineDetail = true
	d, _ = capture(t, both)
	assert.Equal(t, learnrec.SchemaRouterDetail, d.start.Schema)
}

// Without the option a capture neither asks the router-detail queries nor
// writes any of it: the same window captures to the same bytes whether or
// not the router exports the series, and names no schema.
func TestCapture_RouterDetailOffIsByteIdentical(t *testing.T) {
	with := routerDetailFleet(t, true)
	defer with.Close()
	without := routerDetailFleet(t, false)
	defer without.Close()
	var a, b bytes.Buffer
	_, err := Capture(context.Background(), routerDetailOpts(t, with, false), &a)
	require.NoError(t, err)
	_, err = Capture(context.Background(), routerDetailOpts(t, without, false), &b)
	require.NoError(t, err)
	rawA, rawB := gunzip(t, a.Bytes()), gunzip(t, b.Bytes())
	require.NotEmpty(t, rawA)
	assert.Equal(t, string(rawB), string(rawA), "an option that is off changes nothing")
	for _, name := range []string{"InputTokenBuckets", "CachedTokenBuckets", "OutputTokenBuckets", "PrefixPredictedBuckets", `"Schema"`} {
		assert.NotContains(t, string(rawA), name)
	}
	asked := with.Queries()
	require.NotEmpty(t, asked)
	for _, q := range append(routerDetailTokenQueries, registration.QuerySLORouterPrefixPredictedBuckets) {
		assert.NotContains(t, asked, promQL(t, q), "option off: the detail's query was asked")
	}
}
