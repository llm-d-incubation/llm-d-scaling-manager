package learnrec

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The router-detail option names SchemaRouterDetail, with or without the
// timing option: a schema is the oldest reader that reads the recording.
func TestSchema_RouterDetail(t *testing.T) {
	assert.Equal(t, SchemaRouterDetail, Options{Dir: "/rec", RouterDetail: true}.SchemaFor())
	assert.Equal(t, SchemaRouterDetail, Options{Dir: "/rec", RouterDetail: true, Timings: true}.SchemaFor())
	assert.Equal(t, SchemaTimings, Options{Dir: "/rec", Timings: true}.SchemaFor())
	assert.Zero(t, Options{Dir: "/rec"}.SchemaFor())
	assert.Equal(t, SchemaRouterDetail, SchemaCurrent)
	require.NoError(t, Start{Schema: SchemaRouterDetail}.CheckSchema())
	require.NoError(t, Start{Schema: SchemaTimings}.CheckSchema(), "a schema-2 recording still reads")
}

// A router latency written before the router-detail histograms existed:
// the bytes a recording of that time holds, field for field.
const preDetailRouter = `{"ModelID":"m","Namespace":"ns","ReplicaMetrics":null,"VariantStates":null,"Config":null,"ConfigType":"",` +
	`"SchedulerQueue":null,"ArrivalRate":0,` +
	`"RouterLatency":{"WindowSeconds":300,"TTFTBuckets":[{"UpperBound":0.5,"Rate":1},{"UpperBound":"+Inf","Rate":2}],` +
	`"TPOTSumRate":0.1,"TPOTCountRate":2}}`

// An old router latency reads with every router-detail field nil and is
// written again byte for byte; one that carries them round-trips them.
func TestRouterDetail_OldReadsAndNewRoundTrips(t *testing.T) {
	var old Input
	require.NoError(t, Unmarshal([]byte(preDetailRouter), &old))
	require.NotNil(t, old.RouterLatency)
	assert.Nil(t, old.RouterLatency.InputTokenBuckets)
	assert.Nil(t, old.RouterLatency.CachedTokenBuckets)
	assert.Nil(t, old.RouterLatency.OutputTokenBuckets)
	assert.Nil(t, old.RouterLatency.PrefixPredictedBuckets)
	again, err := Marshal(old)
	require.NoError(t, err)
	assert.Equal(t, preDetailRouter, string(again), "an old router latency is written again byte for byte")

	in := old
	r := *old.RouterLatency
	r.InputTokenBuckets = []domain.LengthBucket{{UpperBound: 1024, Rate: 2}, {UpperBound: math.Inf(1), Rate: 3}}
	r.CachedTokenBuckets = []domain.LengthBucket{{UpperBound: 512, Rate: 1}}
	r.OutputTokenBuckets = []domain.LengthBucket{{UpperBound: 128, Rate: 0.5}}
	r.PrefixPredictedBuckets = []domain.RouterPrefixBuckets{{Plugin: "approx", Role: "prefill",
		Buckets: []domain.LengthBucket{{UpperBound: 256, Rate: 1.5}}}}
	in.RouterLatency = &r
	b, err := Marshal(in)
	require.NoError(t, err)
	for _, name := range []string{"InputTokenBuckets", "CachedTokenBuckets", "OutputTokenBuckets", "PrefixPredictedBuckets"} {
		assert.Contains(t, string(b), `"`+name+`":`)
	}
	var out Input
	require.NoError(t, Unmarshal(b, &out))
	assert.Equal(t, in, out)
	again, err = Marshal(out)
	require.NoError(t, err)
	assert.Equal(t, string(b), string(again))
}
