package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// lastCycleDecodeMissed writes the recording at src with one ready decode
// row missing from its last cycle, as one missed scrape reads a Pod, and
// returns its path.
func lastCycleDecodeMissed(t *testing.T, src string) string {
	t.Helper()
	in, err := os.Open(src)
	require.NoError(t, err)
	defer func() { _ = in.Close() }()
	zr, err := gzip.NewReader(in)
	require.NoError(t, err)
	var events []map[string]any
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		dec := json.NewDecoder(bytes.NewReader(sc.Bytes()))
		dec.UseNumber()
		var ev map[string]any
		require.NoError(t, dec.Decode(&ev))
		events = append(events, ev)
	}
	require.NoError(t, sc.Err())
	begin := -1
	for i, ev := range events {
		if ev["Kind"] == "slo.BeginCycle" {
			begin = i
		}
	}
	require.GreaterOrEqual(t, begin, 0, "the recording has a cycle")
	flipped := 0
	for _, ev := range events[begin:] {
		flipped += decodeRowMissed(ev["Data"])
	}
	require.Positive(t, flipped, "the last cycle has a ready decode row")

	path := filepath.Join(t.TempDir(), "recording.jsonl.gz")
	out, err := os.Create(path)
	require.NoError(t, err)
	zw := gzip.NewWriter(out)
	for _, ev := range events {
		b, err := json.Marshal(ev)
		require.NoError(t, err)
		_, err = zw.Write(append(b, '\n'))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	require.NoError(t, out.Close())
	return path
}

// The inputs' fleet is the serving count the day plan and the controller
// replay read (whatifapi.ServingAt), not the last cycle's rows: a last
// cycle that missed one decode Pod's row, on a fleet that did not change,
// leaves the fleet where it was. Before, the fleet read the last cycle,
// one decode short, and every default plan was priced at it.
func TestInputsFleetIsTheServingCount(t *testing.T) {
	resolve := func(path string) *whatifapi.Resolved {
		src := &servedSources{warn: io.Discard, recordings: filepath.Dir(path)}
		req := whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: filepath.Base(path)}}
		res, err := src.Resolve(t.Context(), req)
		require.NoError(t, err)
		return res
	}
	base := resolve(threePods)
	dip := resolve(lastCycleDecodeMissed(t, threePods))
	require.NotEmpty(t, dip.Series)
	require.Len(t, dip.Series, len(base.Series))
	end := len(dip.Series) - 1
	require.Equal(t, base.Series[end].Decode-1, dip.Series[end].Decode, "the last cycle read one decode short")
	want, ok := whatifapi.ServingAt(dip.Series, dip.Series[end].At)
	require.True(t, ok)
	assert.Equal(t, want.Decode, dip.Inputs.Fleet.Decode.Replicas, "the serving count")
	assert.Equal(t, base.Inputs.Fleet.Decode.Replicas, dip.Inputs.Fleet.Decode.Replicas, "one cycle's dip is not the fleet")
	if dip.Inputs.Fleet.Prefill != nil {
		assert.Equal(t, want.Prefill, dip.Inputs.Fleet.Prefill.Replicas)
	}
}

// decodeRowMissed drops the first ready decode row of every analyzer input
// under v, as a scrape that missed the Pod does, and returns how many it
// dropped.
func decodeRowMissed(v any) int {
	n := 0
	switch x := v.(type) {
	case map[string]any:
		rows, okRows := x["ReplicaMetrics"].([]any)
		states, okStates := x["VariantStates"].([]any)
		if okRows && okStates {
			decode := map[string]bool{}
			for _, s := range states {
				if m, ok := s.(map[string]any); ok && m["Role"] == roleDecode {
					decode[m["VariantName"].(string)] = true
				}
			}
			for i, r := range rows {
				if m, ok := r.(map[string]any); ok && decode[m["VariantName"].(string)] && m["Ready"] == true {
					x["ReplicaMetrics"] = slices.Delete(rows, i, i+1)
					n++
					break
				}
			}
		}
		for _, c := range x {
			n += decodeRowMissed(c)
		}
	case []any:
		for _, c := range x {
			n += decodeRowMissed(c)
		}
	}
	return n
}
