package steadystate

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// The replayed controller's capacity store holds the engine parameters the
// recorded controller filed: every recorded scale target of the model rides
// the cycle after it, and filed, the store prices the variant at the
// recorded batch cap. Without them the store holds no record at all, and the
// analyzers price every variant as one whose scale target they could not
// read.
func TestControllerReplay_FilesTheRecordedScaleTargets(t *testing.T) {
	rec := readRecording(t, filepath.Join(fidelityGoldens, "pd-restart", learnreplay.RecordingName))
	in, err := learnreplay.OpenControllerInputs(learnreplay.BytesSource(rec), learnreplay.StateQuery{})
	require.NoError(t, err)
	defer func() { _ = in.Close() }()
	ns, model := in.Model()

	read, err := learnrec.Read(rec)
	require.NoError(t, err)
	recorded := map[string]capacity.EngineParams{}
	n := 0
	for _, ev := range read.Events {
		if ev.Kind != capacity.KindFileScaleTarget {
			continue
		}
		var d capacity.FileScaleTargetEvent
		require.NoError(t, ev.DecodeData(&d))
		if d.Namespace == ns && d.ModelID == model {
			recorded[d.Variant] = d.Params
			n++
		}
	}
	require.Positive(t, n, "premise: the golden files its scale targets")

	r, err := NewControllerReplay(ControllerReplayOptions{Interval: in.Start().Saturation.BorrowTickGap / 3})
	require.NoError(t, err)
	filed := 0
	for {
		c, ok, err := in.Next()
		require.NoError(t, err)
		if !ok {
			break
		}
		for _, s := range c.Restored {
			r.Restore(s.At, s.State)
		}
		for _, d := range c.Filed {
			r.FileScaleTarget(c.At, d)
			filed++
		}
		_, err = r.Step(context.Background(), c.At, c.Input)
		require.NoError(t, err)
	}
	assert.LessOrEqual(t, filed, n, "only the model's, and none twice")
	assert.Positive(t, filed)
	for variant, want := range recorded {
		got := r.e.capacityStore.Get(ns, model, variant)
		require.NotNil(t, got, "variant %s: the store holds its record", variant)
		require.NotNil(t, got.EngineParams, "variant %s: with its engine parameters", variant)
		assert.Equal(t, want.MaxNumSeqs, got.EngineParams.MaxNumSeqs, "variant %s: at the recorded batch cap", variant)
	}
}
