package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// A source is decoded once, whatever reads it: the replay, the series, and
// with the experimental models their cycles all read the line decoded once,
// in the replay's own pass. A line's JSON is checked at most twice, once by
// each of the two reads (the check, which sums the file and counts the
// model's cycles, and the replay), and the open decodes no more than the
// replay alone decodes. Before, the recording was read in a pass per
// reader, four by default and six with both experimental models, each
// checking and decoding every line it read: 55-64% of an open's CPU.
//
// The counter counts every reader in the process (learnrec.CountReads): the
// test is not parallel, and the package's parallel tests run only after
// it. A parallel subtest that reads a recording, added to a sequential test,
// would be counted here.
func TestServeDecodesARecordingOnce(t *testing.T) {
	gz, err := os.ReadFile(olsSweep)
	require.NoError(t, err)
	raw, err := gunzipped(gz)
	require.NoError(t, err)
	rec, err := learnrec.Read(raw)
	require.NoError(t, err)
	lines, analyzes := int64(len(rec.Events)), int64(0)
	for _, ev := range rec.Events {
		if ev.Kind == saturation.KindAnalyze {
			analyzes++
		}
	}
	require.Equal(t, int64(bytes.Count(bytes.TrimRight(raw, "\n"), []byte("\n"))+1), lines, "a line that is no event")
	require.Positive(t, analyzes)
	counter, stop := learnrec.CountReads()
	_, err = learnreplay.StateFrom(context.Background(), learnreplay.BytesSource(raw), learnreplay.Options{},
		learnreplay.StateQuery{ModelID: "model-02"})
	stop()
	require.NoError(t, err)
	replay := counter.Counts()
	require.Positive(t, replay.Decoded)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "rec.jsonl.gz"), gz, 0o644))
	for _, c := range []struct {
		name string
		src  *servedSources
	}{
		{"default", &servedSources{recordings: dir, warn: io.Discard}},
		{"experimental models", &servedSources{recordings: dir, warn: io.Discard, rankMixture: true, tpotDistribution: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			passes := 0
			c.src.onPass = func(int) { passes++ }
			counter, stop := learnrec.CountReads()
			_, err := c.src.Resolve(context.Background(), whatifapi.InputsRequest{Model: "model-02",
				Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "rec.jsonl.gz"}})
			stop()
			require.NoError(t, err)
			read := counter.Counts()
			t.Logf("%d lines, %d Analyze events: %d passes, %d checks, %d values decoded; the replay alone %d checks, %d values decoded",
				lines, analyzes, passes, read.Checked, read.Decoded, replay.Checked, replay.Decoded)
			assert.LessOrEqual(t, passes, servePasses, "the recording was read in a pass per reader")
			assert.LessOrEqual(t, read.Checked, 2*lines, "a line was checked more than once a read")
			assert.LessOrEqual(t, read.Decoded, replay.Decoded, "a line was decoded more than once")
		})
	}
}
