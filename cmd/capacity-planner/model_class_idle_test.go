package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// idlePrefillRecording writes the recording at src with every prefill
// variant's replicas pending at every cycle, and returns its path: the
// recording still names a prefill role, with its rows, but the role serves
// no pod.
func idlePrefillRecording(t *testing.T, src string) string {
	t.Helper()
	in, err := os.Open(src)
	require.NoError(t, err)
	defer func() { _ = in.Close() }()
	zr, err := gzip.NewReader(in)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "idle-prefill.jsonl.gz")
	out, err := os.Create(path)
	require.NoError(t, err)
	zw := gzip.NewWriter(out)
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	states := 0
	for sc.Scan() {
		dec := json.NewDecoder(bytes.NewReader(sc.Bytes()))
		dec.UseNumber()
		var ev map[string]any
		require.NoError(t, dec.Decode(&ev))
		states += idlePrefill(ev["Data"])
		b, err := json.Marshal(ev)
		require.NoError(t, err)
		_, err = zw.Write(append(b, '\n'))
		require.NoError(t, err)
	}
	require.NoError(t, sc.Err())
	require.NoError(t, zw.Close())
	require.NoError(t, out.Close())
	require.Positive(t, states, "the recording has prefill states to idle")
	return path
}

// idlePrefill sets every prefill variant state under v pending in whole,
// and returns how many it set.
func idlePrefill(v any) int {
	n := 0
	switch x := v.(type) {
	case map[string]any:
		if states, ok := x["VariantStates"].([]any); ok {
			for _, s := range states {
				if m, ok := s.(map[string]any); ok && m["Role"] == rolePrefill {
					m["PendingReplicas"] = m["CurrentReplicas"]
					n++
				}
			}
			return n
		}
		for _, c := range x {
			n += idlePrefill(c)
		}
	case []any:
		for _, c := range x {
			n += idlePrefill(c)
		}
	}
	return n
}

// A prefill role that serves no pod is read as aggregated, as the study's
// classifier reads a fleet whose judged steps had no prefill pod, and every
// command reads it so through the one reader (classSignalsOf). A reader
// keyed on whether a prefill variant is named reads it as P/D instead.
func TestModelByClass_AnIdlePrefillRoleIsAggregatedOnEveryCommand(t *testing.T) {
	withTable(t, tpotForBothRoles)
	rec := idlePrefillRecording(t, q32Recording)
	at, _ := atReplicasOn(t, rec)
	require.NotNil(t, at.Models)
	assert.True(t, strings.HasPrefix(at.Models.TTFT.Class, "R=agg "), "at-replicas: %s", at.Models.TTFT.Class)

	code, body := apiPost(t, servedOne(t, rec), "/v1/inputs", whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{
		Kind: whatifapi.SourceRecording, Name: "run.jsonl.gz"}})
	require.Equal(t, 200, code, "%s", body)
	var in whatifapi.InputsResponse
	require.NoError(t, json.Unmarshal(body, &in))
	require.NotNil(t, in.Models)
	require.NotNil(t, in.Fleet.Prefill, "the inputs still name the prefill role")
	assert.Equal(t, at.Models.TTFT.Class, in.Models.TTFT.Class, "serve reads the class as at-replicas does")
}
