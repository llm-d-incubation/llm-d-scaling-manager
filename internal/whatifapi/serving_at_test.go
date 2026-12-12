package whatifapi

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The controller replay's Running is the serving count a day plan bucket's
// Actual is: the median over the source's cycles in the window up to the
// cycle. On a fleet of 5 prefill and 10 decode groups, a cycle that read
// one decode group not serving leaves Running at 5/10; before, Running was
// the last cycle's count, 5/9. A cycle with no source cycle in the window
// has none.
func TestControllerRunningIsTheServingCount(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	series := make([]SeriesSample, 0, 20)
	for i := range 20 {
		d := 10
		if i == 19 {
			d = 9
		}
		series = append(series, SeriesSample{At: t0.Add(time.Duration(i) * 15 * time.Second), Prefill: 5, Decode: d})
	}
	last := series[len(series)-1].At
	cycles := []ReplayedCycle{
		{Cycle: 1, At: last},
		{Cycle: 2, At: last.Add(DefaultDayPlanStep + time.Second)},
	}
	out := controllerCyclesOf(cycles, series, t0, t0.Add(time.Hour))
	require.Len(t, out, 2)
	assert.Equal(t, &FleetCounts{Prefill: 5, Decode: 10}, out[0].Running, "one cycle's dip is not the fleet")
	assert.Nil(t, out[1].Running, "no source cycle in the window")
	assert.Equal(t, actualOf(series), *out[0].Running, "the count a bucket of these cycles reads")
}
