package main

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
)

// sequenceAxis sets the sequence axis and the aggregated prefill share,
// both listed off in learnreplay.PlannerSwitches, for the rest of t.
func sequenceAxis(t *testing.T, on bool) {
	t.Helper()
	testReplaySwitches = map[string]map[string]bool{learnreplay.PackageSaturation: {
		saturation.SwitchITLSequenceAxis: on, saturation.SwitchITLAggregatedPrefillShare: on}}
	t.Cleanup(func() { testReplaySwitches = nil })
}

// The q32 warm-up as an aggregated fleet whose KV capacity is ten times its
// own (fill under 0.07, under the band's bottom): no line by fill is
// learned, and with the sequence axis turned on the planner prices the mean
// TPOT of every judged step from the line by running sequences, flagged
// ITLSequenceAxis, within 20% of measured at the median. The negative
// control is the switch off, the planner's default: no line by sequences,
// every step priced on the class prior instead
// (TestAggregatedBacktest_PricesTPOTOnThePriorWithNoLineByFill).
func TestSequenceAxis_PricesAnAggregatedFleetUnderTheBand(t *testing.T) {
	sequenceAxis(t, true)
	r := backtestOf(t, "--recording", aggregatedRecording(t, q32Recording, 0.1), "--split", "50%")
	var ratios []float64
	judged := 0
	for _, st := range r.Steps {
		if st.Excluded != "" {
			continue
		}
		judged++
		p := st.TPOT[0]
		require.NotNil(t, p.Predicted.Value, "the mean TPOT is priced: %+v", p.Predicted.Refused)
		assert.Contains(t, p.Predicted.Flags, string(itlSequenceAxis))
		if p.Ratio != nil {
			ratios = append(ratios, *p.Ratio)
		}
	}
	require.Positive(t, judged, "steps judged: %s", r.Excluded)
	require.GreaterOrEqual(t, len(ratios), 10, "mean TPOT steps scored")
	slices.Sort(ratios)
	med := ratios[len(ratios)/2]
	t.Logf("mean TPOT ratio median %.3f over %d steps", med, len(ratios))
	assert.InDelta(t, 1, med, 0.2)
}

// A dense KV-bound P/D fleet, whose fill spans the band and whose batch cap
// holds more than the band's bottom, is the fill axis: the q32 warm-up's
// backtest is the same, byte for byte, with the sequence axis on and off.
func TestSequenceAxis_LeavesAFillBoundFleetAsItWas(t *testing.T) {
	sequenceAxis(t, true)
	on, _ := runCmd(t, "backtest", "--recording", q32Recording, "--split", "50%", "-o", "json")
	sequenceAxis(t, false)
	off, _ := runCmd(t, "backtest", "--recording", q32Recording, "--split", "50%", "-o", "json")
	require.NotEmpty(t, off)
	assert.Equal(t, off, on)
	assert.NotContains(t, on, string(itlSequenceAxis))
}
