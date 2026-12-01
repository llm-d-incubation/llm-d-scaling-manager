package learnreplay

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
)

// The planner lists its row-weighted ITL lines off after their DEV score
// (saturation.SwitchITLLineRowWeighted): listed, so a caller can turn them
// on; the controller's constructor keeps them off too
// (saturation.TestPlannerSwitches_OffFromTheConstructor).
func TestPlannerSwitches_TheRowWeightedLineIsListedOff(t *testing.T) {
	on, set := PlannerSwitches()[PackageSaturation][saturation.SwitchITLLineRowWeighted]
	assert.True(t, set && !on)
	assert.False(t, withPlannerSwitches(nil)[PackageSaturation][saturation.SwitchITLLineRowWeighted])
}

// The line by sequences of a variant whose groups hold different counts:
// a sparse low group off the line, and busy ones on it. Weighted
// (rowWeighted), the busy groups set the line; unweighted, the sparse group
// moves it.
func TestSequenceLineOf_RowWeightedReachesTheLine(t *testing.T) {
	l := newLineSamples()
	rm := func(n, step float64) domain.ReplicaMetrics {
		return domain.ReplicaMetrics{VariantName: "agg", AvgITL: step, AvgITLKnown: true, GenerationTokenRate: n / step,
			GenerationTokenRateKnown: true}
	}
	note := func(n, step float64, count int) {
		for range count {
			l.noteSequences(rm(n, step), domain.RoleBoth, 0.01, 0, time.Time{})
		}
	}
	line := func(n float64) float64 { return 0.006 + 0.0002*n }
	note(1.2, 0.004, 10)
	for _, n := range []float64{3, 6, 12, 24} {
		note(n, line(n), 400)
	}
	on := l.sequenceLineOf("agg", true, true)
	off := l.sequenceLineOf("agg", true, false)
	require.True(t, on.Identified(), on.Why)
	require.True(t, off.Identified(), off.Why)
	assert.True(t, on.RowWeighted)
	assert.InEpsilon(t, 0.0002, on.Line.A, 0.02, "on: the busy groups' slope")
	assert.Greater(t, off.Line.A, 1.05*0.0002, "off: the sparse group steepens the line")
}
