package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// A plan of a pair of variants the replay's SeriesSet does not hold reads
// its series in a pass of its own, and is answered the figures that pass
// gives: the series, the latency, the rank mixture's cycles and the TPOT
// distribution's, each as its own reader reads them over the whole
// recording. Two recordings the set does not hold the fleet's pair of, made
// from the pd-restart golden: one whose variants are called by other names
// for its first half, so the names the fleet prices are first seen late,
// and one whose first cycle names more decode variants than the set keeps
// pairs of (no golden has either).
func TestServeSeriesTheSetDoesNotHold(t *testing.T) {
	gz, err := os.ReadFile(filepath.Join(goldenDir, "pd-restart", "recording.jsonl.gz"))
	require.NoError(t, err)
	raw, err := gunzipped(gz)
	require.NoError(t, err)
	for _, c := range []struct {
		name string
		rec  []byte
	}{
		{"a name first seen late", namesFirstSeenLate(t, raw)},
		{"more pairs than the set keeps", morePairsThanTheSetKeeps(t, raw)},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "rec.jsonl"), c.rec, 0o644))
			passes := 0
			src := &servedSources{recordings: dir, warn: io.Discard, rankMixture: true, tpotDistribution: true,
				onPass: func(int) { passes++ }}
			res, err := src.Resolve(context.Background(), whatifapi.InputsRequest{Model: "model-02",
				Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "rec.jsonl"}})
			require.NoError(t, err)
			v := fleetVariants(res)
			require.NotEmpty(t, v.Prefill, "a P/D fleet")
			assert.NotContains(t, v.Decode, "-before", "the fleet prices a name of the recording's first half")
			assert.Greater(t, passes, servePasses, "the fleet's series were read from the set")

			own := learnreplay.BytesSource(c.rec)
			series, latency, err := seriesAndLatencyOf(own, &learnreplay.State{Namespace: res.Inputs.Namespace, ModelID: res.Inputs.Model}, v)
			require.NoError(t, err)
			require.NotEmpty(t, series)
			t.Logf("fleet %+v: %d passes, %d cycles", v, passes, len(series))
			full := &whatifapi.Resolved{Inputs: res.Inputs, Series: series}
			require.NoError(t, rankMixtureFrom(own, full))
			require.NoError(t, decodeSeriesFrom(own, full))
			assert.Equal(t, series, res.Series, "the series")
			assert.Equal(t, latency, res.Latency, "the latency")
			assert.Equal(t, full.Mixture, res.Mixture, "the rank mixture's cycles")
			assert.Equal(t, full.Decode, res.Decode, "the TPOT distribution's cycles")
		})
	}
}

// recordingLines is rec's lines, without their newlines.
func recordingLines(rec []byte) []string {
	return strings.Split(string(bytes.TrimRight(rec, "\n")), "\n")
}

// joinedLines is lines as a recording.
func joinedLines(lines []string) []byte {
	return []byte(strings.Join(lines, "\n") + "\n")
}

// recordedEvent is a recording's line, its data unread.
type recordedEvent struct {
	Seq  json.RawMessage
	Now  json.RawMessage
	Kind string
	Data json.RawMessage
}

// plainJSON is v as JSON, its HTML characters as written.
func plainJSON(t *testing.T, v any) []byte {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	require.NoError(t, enc.Encode(v))
	return bytes.TrimRight(b.Bytes(), "\n")
}

// namesFirstSeenLate is rec with every variant its last saturation Analyze
// input names called name+"-before" on each line before its middle Analyze
// event.
func namesFirstSeenLate(t *testing.T, rec []byte) []byte {
	t.Helper()
	lines := recordingLines(rec)
	var analyzes []int
	for i, l := range lines {
		var ev recordedEvent
		require.NoError(t, json.Unmarshal([]byte(l), &ev))
		if ev.Kind == saturation.KindAnalyze {
			analyzes = append(analyzes, i)
		}
	}
	require.NotEmpty(t, analyzes)
	var last recordedEvent
	require.NoError(t, json.Unmarshal([]byte(lines[analyzes[len(analyzes)-1]]), &last))
	var d struct {
		Input struct {
			VariantStates []struct{ VariantName string }
		}
	}
	require.NoError(t, json.Unmarshal(last.Data, &d))
	require.GreaterOrEqual(t, len(d.Input.VariantStates), 2, "a prefill and a decode variant")
	for i := range analyzes[len(analyzes)/2] {
		for _, vs := range d.Input.VariantStates {
			lines[i] = strings.ReplaceAll(lines[i], fmt.Sprintf("%q", vs.VariantName), fmt.Sprintf("%q", vs.VariantName+"-before"))
		}
	}
	return joinedLines(lines)
}

// morePairsThanTheSetKeeps is rec with 16 more decode variants in its first
// saturation Analyze input, each a copy of a decode variant there: 34 pairs
// of a prefill and a decode name.
func morePairsThanTheSetKeeps(t *testing.T, rec []byte) []byte {
	t.Helper()
	lines := recordingLines(rec)
	for i, l := range lines {
		var ev recordedEvent
		require.NoError(t, json.Unmarshal([]byte(l), &ev))
		if ev.Kind != saturation.KindAnalyze {
			continue
		}
		var data, input map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(ev.Data, &data))
		require.NoError(t, json.Unmarshal(data["Input"], &input))
		var states []map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(input["VariantStates"], &states))
		var records map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(data["Records"], &records))
		var decode map[string]json.RawMessage
		for _, vs := range states {
			if string(vs["Role"]) == `"decode"` {
				decode = vs
			}
		}
		require.NotNil(t, decode, "a decode variant in the first cycle")
		var name string
		require.NoError(t, json.Unmarshal(decode["VariantName"], &name))
		extras := make([]map[string]json.RawMessage, 0, 16)
		for n := range 16 {
			extra := maps.Clone(decode)
			extraName := fmt.Sprintf("extra-%02d", n)
			extra["VariantName"] = plainJSON(t, extraName)
			extras = append(extras, extra)
			records[extraName] = records[name]
		}
		input["VariantStates"] = plainJSON(t, append(states, extras...))
		data["Input"] = plainJSON(t, input)
		data["Records"] = plainJSON(t, records)
		lines[i] = fmt.Sprintf(`{"Seq":%s,"Now":%s,"Kind":%q,"Data":%s}`, ev.Seq, ev.Now, ev.Kind, plainJSON(t, data))
		return joinedLines(lines)
	}
	require.FailNow(t, "no saturation Analyze event")
	return nil
}
