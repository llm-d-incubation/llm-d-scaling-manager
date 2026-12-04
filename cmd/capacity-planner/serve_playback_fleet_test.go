package main

import (
	"context"
	"flag"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// goldenRecording is the learner golden name's recording.
func goldenRecording(name string) string {
	return "../../internal/engines/analyzers/learnreplay/testdata/goldens/" + name + "/recording.jsonl.gz"
}

// playbackOf plays the golden name back with the fleet the flags of args
// pick, as serve --replay does, and returns its state once it is no longer
// warming.
func playbackOf(t *testing.T, name string, args ...string) whatifapi.PlaybackState {
	t.Helper()
	dir := t.TempDir()
	b, err := os.ReadFile(goldenRecording(name))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, name+".jsonl.gz"), b, 0o644))
	src := &servedSources{recordings: dir, warn: io.Discard}

	var p playbackFlags
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	p.register(fs)
	require.NoError(t, fs.Parse(append([]string{"--replay", name + ".jsonl.gz", "--replay-snapshots", "2"}, args...)))
	require.NoError(t, p.check(fs, src))
	cfg := p.config(io.Discard)

	api := whatifapi.New(whatifapi.Config{Resolver: src, WhatifSchema: "schema-v3", Playback: cfg})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go api.RunPlayback(ctx)
	h := api.Handler()
	var st whatifapi.PlaybackState
	require.Eventually(t, func() bool {
		st = replayGet(t, h, nil)
		return st.Status != whatifapi.PlaybackWarming
	}, 5*time.Minute, 100*time.Millisecond)
	if st.Status == whatifapi.PlaybackReady {
		// The figures stand once the cursor's snapshot is fitted.
		require.Eventually(t, func() bool {
			st = replayGet(t, h, nil)
			return st.Inputs != nil
		}, 5*time.Minute, 100*time.Millisecond)
	}
	return st
}

// A recording of several models plays back the one --replay-model names,
// and without it is refused by the flag that names one.
func TestServeReplayPicksTheModel(t *testing.T) {
	st := playbackOf(t, "acceptance")
	require.Equal(t, whatifapi.PlaybackFailed, st.Status)
	assert.Contains(t, st.Detail, "name one with --replay-model")
	assert.Contains(t, st.Detail, "ns-01/model-01, ns-01/model-02, ns-01/model-03")

	st = playbackOf(t, "acceptance", "--replay-model", "model-02")
	require.Equal(t, whatifapi.PlaybackReady, st.Status, st.Detail)
	assert.Positive(t, st.TotalCycles)
	require.NotNil(t, st.Inputs)
	assert.Equal(t, "model-02", st.Inputs.Model, "the page's requests name the model too")
}

// A model with several decode variants plays back the one
// --replay-decode-variant names, and without it is refused by that flag,
// not by the request field a page sets.
func TestServeReplayPicksTheDecodeVariant(t *testing.T) {
	st := playbackOf(t, "mu-paths")
	require.Equal(t, whatifapi.PlaybackFailed, st.Status)
	assert.Contains(t, st.Detail, "name one with --replay-decode-variant")
	assert.NotContains(t, st.Detail, "decodeVariant")

	st = playbackOf(t, "mu-paths", "--replay-decode-variant", "variant-02")
	require.Equal(t, whatifapi.PlaybackReady, st.Status, st.Detail)
	require.NotNil(t, st.Inputs)
	assert.Equal(t, "variant-02", st.Inputs.DecodeVariant)
}

// The fleet flags pick nothing without --replay, and are refused there.
func TestServeReplayFleetFlagsNeedReplay(t *testing.T) {
	for _, name := range []string{replayModelFlag, replayDecodeVariantFlag, replayPrefillVariantFlag} {
		var p playbackFlags
		fs := flag.NewFlagSet("serve", flag.ContinueOnError)
		p.register(fs)
		require.NoError(t, fs.Parse([]string{"--" + name, "x"}))
		err := p.check(fs, &servedSources{})
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "--"+name+" needs --replay")
	}
}

// A page's request still names the fleet by its own fields: the flags are
// named only in serve --replay's own requests.
func TestServeFleetRefusalOutsideReplayNamesTheRequestField(t *testing.T) {
	dir := t.TempDir()
	b, err := os.ReadFile(goldenRecording("mu-paths"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "mu.jsonl.gz"), b, 0o644))
	src := &servedSources{recordings: dir, warn: io.Discard}
	off := false
	_, err = src.Resolve(context.Background(), whatifapi.InputsRequest{SelfCheck: &off,
		Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "mu.jsonl.gz"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "name one with decodeVariant")
	assert.NotContains(t, err.Error(), "--replay-")
}
