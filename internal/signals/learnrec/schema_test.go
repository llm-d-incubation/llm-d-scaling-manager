package learnrec

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A start line written before the schema existed: the bytes a recording of
// that time holds, field for field.
const preSchemaStart = `{"Saturation":{"EpisodeGap":300000000000,"VariantTimeout":900000000000,"BucketRetention":1800000000000,` +
	`"BorrowTickGap":60000000000},"SLO":null,"Throughput":false,"ThroughputConfig":null,"StoreRecords":0,"Commit":"abc"}`

// An old recording reads as SchemaBase, passes the check and is written again
// byte for byte; a recording made without an option that adds content names
// no schema either.
func TestSchema_OldRecordingStillReads(t *testing.T) {
	var s Start
	require.NoError(t, Unmarshal([]byte(preSchemaStart), &s))
	assert.Zero(t, s.Schema)
	assert.Equal(t, SchemaBase, s.SchemaVersion())
	require.NoError(t, s.CheckSchema())
	again, err := Marshal(s)
	require.NoError(t, err)
	assert.Equal(t, preSchemaStart, string(again), "an old start line is written again byte for byte")

	assert.Zero(t, Options{Dir: "/rec"}.SchemaFor(), "no timings: the start names no schema")
	assert.Equal(t, SchemaTimings, Options{Dir: "/rec", Timings: true}.SchemaFor())
}

// A schema-2 start line round-trips, and a reader refuses a schema newer than
// its own, or a negative one, by name.
func TestSchema_RoundTripAndRefusal(t *testing.T) {
	in := Start{Commit: "abc", Schema: SchemaTimings, Saturation: SaturationStart{EpisodeGap: time.Minute}}
	b, err := Marshal(in)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"Schema":2`)
	var out Start
	require.NoError(t, Unmarshal(b, &out))
	assert.Equal(t, in, out)
	require.NoError(t, out.CheckSchema())

	for _, bad := range []int{SchemaCurrent + 1, -1} {
		err := Start{Schema: bad}.CheckSchema()
		require.Error(t, err, "schema %d", bad)
		assert.Contains(t, err.Error(), "schema")
	}
}
