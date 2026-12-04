package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// statesAPI is a server on src: a new one each call, so that no inputs
// request is answered from the server's own reopen lookup, only from the
// replays src kept.
func statesAPI(src *servedSources) http.Handler {
	return whatifapi.New(whatifapi.Config{Resolver: src, WhatifSchema: "schema-v3"}).Handler()
}

// statesSource is a source on a directory holding the goldens' recordings
// that counts the passes it opens.
func statesSource(t *testing.T) (*servedSources, *int) {
	t.Helper()
	_, served := servedAPI(t)
	passes := 0
	served.onPass = func(int) { passes++ }
	return served, &passes
}

// statesAnswers is what a server answers of req: its inputs, the day plan
// and the in-sample check on them, each body with the self-check's own
// time left out (it moves from run to run).
func statesAnswers(t *testing.T, h http.Handler, req whatifapi.InputsRequest) []string {
	t.Helper()
	code, body := apiPost(t, h, "/v1/inputs", req)
	require.Equal(t, http.StatusOK, code, "%s", body)
	var in whatifapi.InputsResponse
	require.NoError(t, json.Unmarshal(body, &in))
	out := make([]string, 0, 3)
	out = append(out, string(openUntimedBody(body)))
	for _, ask := range []struct {
		path string
		body any
	}{
		{"/v1/dayplan", whatifapi.DayPlanRequest{InputsID: in.InputsID, Step: "5m", ExperimentalModels: true}},
		{"/v1/backtest", whatifapi.BacktestRequest{InputsID: in.InputsID, InSample: true, Step: "5m"}},
	} {
		code, body := apiPost(t, h, ask.path, ask.body)
		out = append(out, ask.path+" "+http.StatusText(code)+" "+string(openUntimedBody(body)))
	}
	return out
}

// openUntimedBody is body less its "seconds" lines: the self-check's time.
func openUntimedBody(body []byte) []byte {
	var out [][]byte
	for _, l := range bytes.Split(body, []byte("\n")) {
		if !bytes.Contains(l, []byte(`"seconds":`)) {
			out = append(out, l)
		}
	}
	return bytes.Join(out, []byte("\n"))
}

// A resolve answered from a kept replay answers the bytes a server that
// never read the recording answers: the inputs, the day plan and the check,
// on every golden served, at the last cycle and at an earlier one, with and
// without the self-check, and at a snapshot replay mode read beside the
// last. The kept resolve reads no pass over the recording.
func TestKeptReplayAnswersTheSameBytes(t *testing.T) {
	names := make([]string, 0, len(servedRecordings))
	for name := range servedRecordings {
		names = append(names, name)
	}
	sort.Strings(names)
	on := true
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			src, passes := statesSource(t)
			full := whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: name}}
			res, err := src.Resolve(context.Background(), full)
			require.NoError(t, err)
			total := res.Inputs.Source.TotalCycles
			require.Greater(t, total, 4)
			// Replay mode's read: the last cycle and its snapshots, in one
			// replay.
			snap := total / 2
			_, early, err := src.ResolveCycles(context.Background(), full, func(int) []int { return []int{snap} })
			require.NoError(t, err)
			require.Contains(t, early, snap)

			atSnap := full
			atSnap.Source = &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: name, Cycle: snap}
			off := false
			atSnap.SelfCheck = &off
			checked := full
			checked.SelfCheck = &on
			for label, req := range map[string]whatifapi.InputsRequest{"last cycle": full, "snapshot": atSnap, "self-checked": checked} {
				// Read once, so the replay that serves it is kept.
				statesAnswers(t, statesAPI(src), req)
				*passes = 0
				got := statesAnswers(t, statesAPI(src), req)
				assert.Zero(t, *passes, "%s: a kept replay read the recording again", label)
				// The reference keeps no replay: each resolve reads the
				// recording, as before the cache.
				_, ref := servedAPI(t)
				ref.states.off = true
				want := statesAnswers(t, statesAPI(ref), req)
				require.Len(t, got, len(want))
				for i := range want {
					assert.Equal(t, want[i], got[i], "%s: answer %d", label, i)
				}
			}
		})
	}
}

// A changed recording, model, replay switch, or a cycle the replay kept
// did not read is another replay: the recording is read again (the
// negative control of the lookup). The same request on the same bytes is
// read from the replay kept.
func TestKeptReplayKeyNamesEveryOption(t *testing.T) {
	gz, err := os.ReadFile(olsSweep)
	require.NoError(t, err)
	dir := t.TempDir()
	path := filepath.Join(dir, "rec.jsonl.gz")
	require.NoError(t, os.WriteFile(path, gz, 0o644))
	passes := 0
	src := &servedSources{recordings: dir, warn: io.Discard, onPass: func(int) { passes++ }}
	base := whatifapi.InputsRequest{Model: "model-02", Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "rec.jsonl.gz"}}
	read := func(req whatifapi.InputsRequest) int {
		t.Helper()
		passes = 0
		_, err := src.Resolve(context.Background(), req)
		require.NoError(t, err)
		return passes
	}
	require.Positive(t, read(base), "the first resolve read no pass")
	assert.Zero(t, read(base), "the same request on the same bytes")

	withModel := base
	withModel.TTFTModel, withModel.TPOTModel = "v2", "v2"
	assert.Zero(t, read(withModel), "a model reads the series the replay kept: no other replay")

	for name, req := range map[string]func(r *whatifapi.InputsRequest){
		"a replay switch (prefillVPPlateau)":  func(r *whatifapi.InputsRequest) { r.PrefillVPPlateau = true },
		"a replay switch (prefillHitAtCount)": func(r *whatifapi.InputsRequest) { r.PrefillHitAtCount = true },
		"a replay switch (experimentalTTFT)":  func(r *whatifapi.InputsRequest) { r.ExperimentalTTFT = true },
		"a replay switch (stepMinuteMixture)": func(r *whatifapi.InputsRequest) { on := !whatif.DefaultStepMinuteMixture; r.StepMinuteMixture = &on },
		"a cycle the replay did not read": func(r *whatifapi.InputsRequest) {
			r.Source = &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "rec.jsonl.gz", Cycle: 100}
		},
		"the self-check's folds": func(r *whatifapi.InputsRequest) { on := true; r.SelfCheck = &on },
	} {
		t.Run(name, func(t *testing.T) {
			r := base
			req(&r)
			assert.Positive(t, read(r), "another replay was answered from the one kept")
			assert.Zero(t, read(r), "the same request again")
		})
	}
	t.Run("the recording rewritten", func(t *testing.T) {
		later := time.Now().Add(time.Hour)
		require.NoError(t, os.WriteFile(path, gz, 0o644))
		require.NoError(t, os.Chtimes(path, later, later))
		assert.Positive(t, read(base), "a rewritten file was answered from the replay of the file before")
		assert.Zero(t, read(base), "the rewritten file again")
	})

	k := func(version, model string, f answerFlags) string {
		f.model = model
		return stateKeyOf(version, &f)
	}
	one := k("v1", "m", answerFlags{})
	assert.Equal(t, one, k("v1", "m", answerFlags{}))
	for name, other := range map[string]string{
		"version":    k("v2", "m", answerFlags{}),
		"model":      k("v1", "n", answerFlags{}),
		"namespace":  k("v1", "m", answerFlags{window: captureFlags{namespace: "ns"}}),
		"vp plateau": k("v1", "m", answerFlags{vpPlateau: true}),
		"hit":        k("v1", "m", answerFlags{hitAtCount: true}),
		"service":    k("v1", "m", answerFlags{vpServiceLine: true}),
		"f(load)":    k("v1", "m", answerFlags{fLoadCurve: true}),
		"ttft":       k("v1", "m", answerFlags{experimentalTTFT: true}),
	} {
		assert.NotEqual(t, one, other, "%s is not in the key", name)
	}
}

// keptReplayFields is what each field of an inputs request is to a kept
// replay: in its key, read from the state on every resolve, read by the fit
// after the resolve, or a source the server keeps no replay of. A field not
// named fails TestKeptReplayKnowsEveryRequestField: a new field that moves
// the replay must be put in stateKeyOf.
var keptReplayFields = map[string]string{
	"Model":                       "key",
	"Source":                      "key: the file's version; its fields below",
	"Source.Kind":                 "key: only a recording is kept",
	"Source.Name":                 "key: the file's version",
	"Source.Cycle":                "key: a state is kept by its cycle (replayedStates.at)",
	"Source.Cycles":               "not kept",
	"Source.Namespace":            "not kept: a Prometheus source",
	"Source.From":                 "not kept: a Prometheus source",
	"Source.To":                   "not kept: a Prometheus source",
	"PrefillVariant":              "state: read from the state (resolved)",
	"DecodeVariant":               "state: read from the state (resolved)",
	"SelfCheck":                   "key: the folds' states, by cycle",
	"PrefillVPPlateau":            "key: a replay switch",
	"PrefillHitAtCount":           "key: a replay switch",
	"PrefillVPServiceLine":        "key: a replay switch",
	"PrefillFLoadCurve":           "key: a replay switch",
	"ExperimentalTTFT":            "key: a replay switch",
	"PrefillChunkedTailPS":        "key: a replay switch",
	"PrefillQueueTail":            "key: a replay switch",
	"PrefillV3":                   "key: a replay switch",
	"StepMinuteMixture":           "key: a replay switch",
	"DecodeLoopGain":              "state: priced from the state",
	"TTFTModel":                   "state: every series is collected (seriesWantAll)",
	"TPOTModel":                   "state: every series is collected (seriesWantAll)",
	"RankMixtureStratified":       "fit",
	"RankMixtureKVHold":           "fit",
	"RankMixtureRemainderSpread":  "fit",
	"RankMixtureMinFitWindow":     "fit",
	"RankMixtureRemainderServer":  "fit",
	"RankMixtureCoordinatorParts": "fit",
	"TPOTDistMinFitSteps":         "fit",
}

// Every field of an inputs request, and of its source, is named in
// keptReplayFields, and every replay switch among them moves the key
// (TestKeptReplayKeyNamesEveryOption).
func TestKeptReplayKnowsEveryRequestField(t *testing.T) {
	var walk func(prefix string, typ reflect.Type)
	seen := map[string]bool{}
	walk = func(prefix string, typ reflect.Type) {
		for i := range typ.NumField() {
			f := typ.Field(i)
			name := prefix + f.Name
			seen[name] = true
			_, ok := keptReplayFields[name]
			assert.True(t, ok, "%s is not in keptReplayFields: say whether it moves the replay (stateKeyOf)", name)
			if f.Name == "Source" {
				walk(name+".", reflect.TypeFor[whatifapi.SourceRequest]())
			}
		}
	}
	walk("", reflect.TypeFor[whatifapi.InputsRequest]())
	for name := range keptReplayFields {
		assert.True(t, seen[name], "keptReplayFields names %s, which no request has", name)
	}
}

// The replays kept weigh at most the cache's bound, the newest kept
// whatever it weighs, and the least used is dropped first.
func TestKeptReplaysAreBounded(t *testing.T) {
	gz, err := os.ReadFile(olsSweep)
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "rec.jsonl.gz"), gz, 0o644))
	resolveAll := func(src *servedSources) {
		t.Helper()
		for _, sw := range []func(r *whatifapi.InputsRequest){
			func(*whatifapi.InputsRequest) {},
			func(r *whatifapi.InputsRequest) { r.PrefillVPPlateau = true },
			func(r *whatifapi.InputsRequest) { r.PrefillHitAtCount = true },
		} {
			req := whatifapi.InputsRequest{Model: "model-02", Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "rec.jsonl.gz"}}
			sw(&req)
			_, err := src.Resolve(context.Background(), req)
			require.NoError(t, err)
		}
	}
	roomy := &servedSources{recordings: dir, warn: io.Discard}
	resolveAll(roomy)
	c := roomy.states.cache()
	require.Equal(t, 3, c.Len(), "three replays, each kept")
	one := c.Bytes() / 3
	require.Positive(t, one)
	t.Logf("a replay of ols-sweep weighs %d KiB", one>>10)

	tight := &servedSources{recordings: dir, warn: io.Discard}
	tight.states.maxBytes = one + one/2
	resolveAll(tight)
	c = tight.states.cache()
	assert.Equal(t, 1, c.Len(), "the replays past the bound are dropped")
	assert.LessOrEqual(t, c.Bytes(), tight.states.maxBytes, "the replays kept weigh more than the bound")

	tiny := &servedSources{recordings: dir, warn: io.Discard}
	tiny.states.maxBytes = 1
	resolveAll(tiny)
	assert.Equal(t, 1, tiny.states.cache().Len(), "the newest replay is kept whatever it weighs")
}

// Replay mode reads the recording in one open: the check and the replay
// that reads every snapshot. Each snapshot's fit, with the model its
// fleet's class earns, reads the replay kept. Before, each fit replayed the
// recording again to its cycle: on a production day, minutes a snapshot.
func TestServeReplayReadsTheRecordingOnce(t *testing.T) {
	h, passes := replayAPI(t, 4)
	require.Eventually(t, func() bool {
		st := replayGet(t, h, nil)
		require.NotEqual(t, whatifapi.PlaybackFailed, st.Status, st.Detail)
		return st.Status == whatifapi.PlaybackReady && st.Resolved == len(st.Snapshots)
	}, 5*time.Minute, 100*time.Millisecond)
	st := replayGet(t, h, nil)
	for _, x := range st.SnapshotStates {
		require.Equal(t, whatifapi.SnapshotHeld, x.Status, "cycle %d: %s", x.Cycle, x.Detail)
	}
	assert.Equal(t, int64(2), passes.Load(), "passes over the recording to read and fit %d snapshots", len(st.Snapshots))
}

// An open of a recording whose fleet's class earns a model reads it once:
// the resolve with the model reads the replay the first resolve kept.
// Before, it replayed the recording again.
func TestServeOpenOfAClassModelReadsOnce(t *testing.T) {
	src, passes := statesSource(t)
	in, _ := apiInputs(t, statesAPI(src), "q32.jsonl.gz", "")
	require.NotNil(t, in.TTFTModel, "q32's class earns a TTFT model: the case this test is about")
	assert.Equal(t, 2, *passes, "passes over the recording to open it")
}
