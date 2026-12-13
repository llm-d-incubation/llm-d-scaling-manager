package whatif

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Past the measured ceiling, more rate never shows a shorter TPOT: from
// under the ceiling, through the line's own figures past it, to past the
// knee, where the figure is read at no fill under the one the rate needs
// and says it is a lower bound (LatencyAtLeast). Reading past the knee at
// the ceiling's fill showed 1000 r/s at a mean TPOT of 1.69 ms where it had
// shown 4.87.
func TestMeasuredSequences_MoreRateNeverLowersTheTPOT(t *testing.T) {
	d := eveningDecode(10)
	k, ok := KneeRate(d).(Answer)
	require.True(t, ok)
	require.Less(t, eveningCeiling, k.Value, "the ceiling is under the knee")

	prev, prevRate := 0.0, 0.0
	for _, rate := range []float64{0.5 * eveningCeiling, 0.99 * eveningCeiling, 1.2 * eveningCeiling,
		0.5 * (eveningCeiling + k.Value), 0.99 * k.Value, 1.01 * k.Value, 2 * k.Value, 10 * k.Value} {
		slo := SLOAtReplicas(d, ReplicasQuery{Rate: rate})
		m, ok := slo.MeanTPOT.(Answer)
		require.True(t, ok, "rate %.4g: %+v", rate, slo.MeanTPOT)
		assert.GreaterOrEqual(t, m.Value, prev*(1-1e-9), "rate %.4g reads under rate %.4g", rate, prevRate)
		if rate > k.Value {
			assert.Contains(t, m.Flags, LatencyAtLeast, "past the knee the figure is a lower bound")
		}
		prev, prevRate = m.Value, rate
	}
}
