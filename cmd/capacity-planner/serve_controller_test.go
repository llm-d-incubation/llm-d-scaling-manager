package main

import (
	"context"
	"io"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The served sources replay the controller over a recording, cycle by
// cycle, with either switch set, X and Y read on every decided cycle; a
// source that is no recording is refused.
func TestServeController_ReplaysARecordingWithEitherSet(t *testing.T) {
	src := &servedSources{warn: io.Discard, recordings: filepath.Dir(threePods)}
	req := whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: filepath.Base(threePods)}}
	for _, set := range whatifapi.ControllerSwitchSets {
		st, err := src.ReplayController(context.Background(), req, set, whatifapi.ControllerSLO{})
		require.NoError(t, err, set)
		n, decided, warm := 0, 0, 0
		var last whatifapi.ReplayedCycle
		for {
			c, ok, err := st.Next(context.Background())
			require.NoError(t, err, set)
			if !ok {
				break
			}
			n++
			assert.Equal(t, n, c.Cycle)
			if c.Controller.ProvidedRead {
				decided++
				assert.GreaterOrEqual(t, c.Controller.DecodeSuggested, c.Controller.DecodeProvided, "X is at least Y")
			}
			if c.WarmUp {
				warm++
			}
			last = c
		}
		require.NoError(t, st.Close())
		t.Logf("%s: %d cycles, %d decided, %d warm-up; last decode X/Y %d/%d", set, n, decided, warm,
			last.Controller.DecodeSuggested, last.Controller.DecodeProvided)
		assert.Positive(t, n)
		assert.Positive(t, decided, "the replayed controller decided the model")
	}
	_, err := src.ReplayController(context.Background(), whatifapi.InputsRequest{Source: &whatifapi.SourceRequest{Kind: whatifapi.SourcePrometheus}}, whatifapi.ControllerAsShipped, whatifapi.ControllerSLO{})
	assert.Error(t, err)
}

// e1Day is a lab recording of two models, decode only, each variant held
// between one and three replicas.
const e1Day = "../../internal/engines/analyzers/learnreplay/testdata/goldens/e1/recording.jsonl.gz"

// replayedDecode is the decode X and Y the controller as shipped, replayed
// over e1Day's model-03 at slo, sums over the cycles it decided.
func replayedDecode(t *testing.T, slo whatifapi.ControllerSLO) (x, y int) {
	t.Helper()
	src := &servedSources{warn: io.Discard, recordings: filepath.Dir(e1Day)}
	req := whatifapi.InputsRequest{Model: "model-03", Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: filepath.Base(e1Day)}}
	st, err := src.ReplayController(context.Background(), req, whatifapi.ControllerAsShipped, slo)
	require.NoError(t, err)
	defer func() { require.NoError(t, st.Close()) }()
	decided := 0
	for {
		c, ok, err := st.Next(context.Background())
		require.NoError(t, err)
		if !ok {
			break
		}
		if c.Controller.ProvidedRead {
			decided++
			x += c.Controller.DecodeSuggested
			y += c.Controller.DecodeProvided
		}
	}
	require.Positive(t, decided, "the replayed controller decided the model")
	return x, y
}

// tpotMean is a TPOT target as a mean, seconds.
func tpotMean(s float64) whatifapi.ControllerSLO {
	return whatifapi.ControllerSLO{TPOT: &whatifapi.PolicyObjective{Statistic: "mean", Seconds: s}}
}

// The SLO the controller is replayed at is the page's, as someone setting
// the SLO analyzer's targets: where the TPOT target binds decode (20 ms on
// this recording), Needed and Planned differ from a target that does not; two
// targets neither of which binds (1 s, 2 s) replay alike.
func TestServeController_PlannedMovesWithTheSLOWhereItBinds(t *testing.T) {
	tightX, tightY := replayedDecode(t, tpotMean(0.02))
	looseX, looseY := replayedDecode(t, tpotMean(2))
	t.Logf("decode X/Y summed over the recording: 20ms %d/%d, 2s %d/%d", tightX, tightY, looseX, looseY)
	assert.Greater(t, tightX, looseX, "Needed rises at the tight target")
	assert.Greater(t, tightY, looseY, "and so does Planned")
	otherX, otherY := replayedDecode(t, tpotMean(1))
	assert.Equal(t, looseX, otherX, "neither loose target binds: the same Needed")
	assert.Equal(t, looseY, otherY, "and the same Planned")
}

// A cycle is replayed unbounded where a variant of its model carries no
// ScaledObject ceiling: a capture that saw no HPA of it. A floor alone of 1
// is not kept, so a variant with a ceiling and no floor is bounded.
func TestServeController_UnboundedWhereAVariantHasNoCeiling(t *testing.T) {
	five := 5
	assert.False(t, unbounded(domain.AnalyzerInput{VariantStates: []domain.VariantReplicaState{{VariantName: "d", MaxReplicas: &five}}}))
	assert.True(t, unbounded(domain.AnalyzerInput{VariantStates: []domain.VariantReplicaState{
		{VariantName: "d", MaxReplicas: &five}, {VariantName: "p"}}}))
}
