package saturation

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/internal/learnertest"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A figure on the class prior never prices below a measured rate of the
// variant's own, however thin: the prior's band is for a decode nothing has
// measured. A borrowed reading is not the variant's own.
func TestDecodeClassPrior_NeverPricesBelowAMeasuredRate(t *testing.T) {
	p := whatif.DecodePrior{Mu: whatif.FallbackBand{Factor: 1.711}}
	d := classPriorMu(whatif.DerivedMu{Rate: 1.0, TokenSec: 1000, OK: true}, &p)
	require.True(t, d.FloorAtMeasured)
	require.InDelta(t, 1/1.711, d.Rate, 1e-12, "premise: the band's safe end")

	assert.InDelta(t, 0.95, pricedDerivedRate(d, throughputReading{rate: 0.95, samples: 1}), 1e-12,
		"one own reading: the higher prices")
	assert.InDelta(t, 1/1.711, pricedDerivedRate(d, throughputReading{rate: 0.5, samples: 1}), 1e-12,
		"a reading under the prior does not lower it")
	assert.InDelta(t, 1/1.711, pricedDerivedRate(d, throughputReading{rate: 0.95, borrowed: true}), 1e-12,
		"a borrowed reading is not the variant's own")
	assert.InDelta(t, 1/1.711, pricedDerivedRate(d, throughputReading{}), 1e-12, "nothing measured: the band")

	off := whatif.DerivedMu{Rate: 0.5, OK: true}
	assert.InDelta(t, 0.5, pricedDerivedRate(off, throughputReading{rate: 0.95, samples: 1}), 1e-12,
		"a figure not on the prior is not floored")
}

// TestClosedLoopProbe_AClassPriorRestartBeforeALoadStepStaysUnderTheCeiling
// runs the restart before a load step (need 17) with the decode class prior
// on, at the default start and each measured one. The restarted process has
// no line, so the prior prices decode at its band's safe end (mu over 1.711
// for the probe's unknown class); the replicas' saturated rows and their
// first read at the batch cap measure the rate within a cycle, and the
// measurement, not the band, prices the step. Below learnertest.ColdStart
// the peak stays within the start probes' ceiling, 1.5 need + 1 (26.5).
//
// Measured: peak 26, 24 and 25 at the default, 15 s and 90 s start, and 27
// at 463 s, where the run with the prior off already ends over the bound
// (final 23) and the prior's run ends at need (final 17). Negative control,
// the figure not floored at the first read: 44, 31, 41 and 38.
func TestClosedLoopProbe_AClassPriorRestartBeforeALoadStepStaysUnderTheCeiling(t *testing.T) {
	run := func(t *testing.T, start time.Duration) {
		pc := restartStepCase(15*time.Minute, false, 0)
		if start > 0 {
			pc = decodeStepAt(pc, start)
		}
		pc.switches = map[string]bool{SwitchDecodeClassPrior: true}
		r := runProbe(t, pc)
		pc.switches = map[string]bool{SwitchDecodeClassPrior: false}
		control := runProbe(t, pc)
		ceiling := 1.5*float64(r.need) + 1
		t.Logf("class prior on: need %d, final %d, peak %d, under need %s; off: final %d, peak %d, under need %s; ceiling %.1f",
			r.need, r.final, r.peak, r.underFor, control.final, control.peak, control.underFor, ceiling)
		require.LessOrEqual(t, r.underFor, control.underFor+propCycle, "the prior costs no time under need")
		if start < learnertest.ColdStart {
			require.LessOrEqual(t, float64(r.peak), ceiling, "the band does not order past the ceiling")
			require.Empty(t, r.verdict())
			return
		}
		require.LessOrEqual(t, r.final, control.final, "at a cold start: ends no higher than with the prior off")
		require.LessOrEqual(t, r.peak, int(ceiling)+1, "at a cold start: at most one over the ceiling")
	}
	t.Run("default", func(t *testing.T) { run(t, 0) })
	learnertest.AtMeasuredStarts(t, run)
}
