package saturation

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// Through Analyze (SwitchITLLineRowWeighted): ten readings on tracedModel at
// 1000 tokens a second, but the one at the highest fill a quiet minute of 2
// tokens a second that reads twice the line. On, the line is the busy
// readings'; off (the negative control, and the constructor's default), the
// quiet reading steepens it.
func TestITLLineRowWeighted_ThroughAnalyze(t *testing.T) {
	const v = "decode-rw"
	run := func(sw map[string]bool) domain.ServiceRateSignal {
		a := srAnalyzer(v)
		if sw != nil {
			require.NoError(t, a.SetSwitchesForReplay(sw))
		}
		rows := srReadings(v, 10)
		for i := range rows {
			rows[i].GenerationTokenRate, rows[i].GenerationTokenRateKnown = 1000, true
		}
		last := &rows[len(rows)-1]
		last.AvgITL *= 2
		last.GenerationTokenRate = 2
		states := []domain.VariantReplicaState{
			{VariantName: v, Role: domain.RoleDecode, AcceleratorName: srAccel, CurrentReplicas: 10, GPUsPerReplica: 1},
		}
		ctx, _ := observedCtx(t)
		res, err := a.Analyze(ctx, makeAnalyzerInput(rows, states))
		require.NoError(t, err)
		return srSignal(t, res, v)
	}
	on := run(map[string]bool{SwitchITLLineRowWeighted: true})
	off := run(map[string]bool{SwitchITLLineRowWeighted: false})
	ctor := run(nil)
	require.True(t, on.HasLine)
	require.True(t, off.HasLine)
	assert.InDelta(t, tracedModel.A, on.LineSlope, 0.05*tracedModel.A, "on, the busy readings' slope")
	assert.Greater(t, off.LineSlope, 1.2*tracedModel.A, "off, the quiet reading steepens the line")
	assert.Equal(t, off, ctor, "the constructor's default is off")
}
