package whatif

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Past the measured ceiling, under the knee, the rate stays refused, so no
// count is sized there, but the TPOT is the line's own at the rate's fill,
// flagged PastMeasuredSequences: an estimate with the line's band, not a
// lower bound at the ceiling's fill (LatencyAtLeast), and not saturation.
// At 1.5 x the evening's ceiling on ten replicas the line reads a TPOT over
// the one at the ceiling. Past the knee itself the figure is saturation's,
// as before.
func TestMeasuredSequences_PastTheCeilingTheLineAnswers(t *testing.T) {
	d := eveningDecode(10)
	at := SLOAtReplicas(d, ReplicasQuery{Rate: eveningCeiling * (1 - 1e-6)})
	atMean, ok := at.MeanTPOT.(Answer)
	require.True(t, ok)

	slo := SLOAtReplicas(d, ReplicasQuery{Rate: 1.5 * eveningCeiling})
	assert.True(t, PastKnee(slo.Rate), "the rate past the ceiling is carried: %+v", slo.Rate)
	ru, ok := slo.Rate.(Unanswerable)
	require.True(t, ok, "no count is sized past the ceiling")
	assert.Contains(t, ru.Flags, PastMeasuredSequences, "named as the edge of the data, not saturation")
	assert.NotContains(t, ru.Detail, "no figure past it is read off the line")
	m, ok := slo.MeanTPOT.(Answer)
	require.True(t, ok)
	assert.Contains(t, m.Flags, PastMeasuredSequences)
	assert.NotContains(t, m.Flags, LatencyAtLeast, "a lower bound, not the line's estimate")
	assert.Contains(t, m.Flags, RefusedReason(Saturated), "a count is sized there")
	assert.Greater(t, m.Value, atMean.Value, "not read past the ceiling's fill")
	assert.Contains(t, ContractTriggers(m.Flags), ContractExtrapolated)

	// The control: past the knee it is saturation, no PastMeasuredSequences.
	k, ok := KneeRate(d).(Answer)
	require.True(t, ok)
	sat, ok := SLOAtReplicas(d, ReplicasQuery{Rate: 2 * k.Value}).MeanTPOT.(Answer)
	require.True(t, ok)
	assert.NotContains(t, sat.Flags, PastMeasuredSequences)
	assert.Contains(t, sat.Flags, LatencyAtLeast)
}
