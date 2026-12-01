package learnreplay

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// withSchema is raw with its start line naming schema.
func withSchema(t *testing.T, raw []byte, schema int) []byte {
	t.Helper()
	head, rest, ok := bytes.Cut(raw, []byte("\n"))
	require.True(t, ok)
	read, err := learnrec.Read(append(bytes.Clone(head), '\n'))
	require.NoError(t, err)
	require.Len(t, read.Events, 1)
	require.Equal(t, learnrec.KindStart, read.Events[0].Kind)
	var start learnrec.Start
	require.NoError(t, read.Events[0].DecodeData(&start))
	start.Schema = schema
	line, err := learnrec.Marshal(learnrec.Event{Seq: read.Events[0].Seq, Now: read.Events[0].Now,
		Kind: learnrec.KindStart, Data: start})
	require.NoError(t, err)
	return append(append(line, '\n'), rest...)
}

// Export and the golden reader refuse a recording of a schema newer than
// this build's by name, as a replay does; schema 2 and an old recording
// that names none both read.
func TestSchema_ExportAndGoldenRefuseANewerSchema(t *testing.T) {
	raw := cacheTierRecording(t, parsedLayouts(t)[0], nil)
	require.NotContains(t, string(raw), `"Schema"`, "precondition: the fixture names no schema")
	want := fmt.Sprintf("schema is %d", learnrec.SchemaCurrent+1)
	newer := withSchema(t, raw, learnrec.SchemaCurrent+1)

	_, _, err := Export(newer, ExportOptions{Key: []byte("k")})
	require.Error(t, err)
	assert.Contains(t, err.Error(), want)
	_, err = readAnalyzerUse(newer, 0)
	require.Error(t, err)
	assert.Contains(t, err.Error(), want)

	// The controls: the recording as written, and as schema 2, read.
	for _, ok := range [][]byte{raw, withSchema(t, raw, learnrec.SchemaTimings)} {
		_, _, err = Export(ok, ExportOptions{Key: []byte("k")})
		require.NoError(t, err)
		_, err = readAnalyzerUse(ok, 0)
		require.NoError(t, err)
	}
}
