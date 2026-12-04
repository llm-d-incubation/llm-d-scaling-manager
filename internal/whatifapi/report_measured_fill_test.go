package whatifapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// fillSeries is cycles of fleets at 20 r/s and up: three of 4 decode
// replicas at mean fills 0.5, 0.6 and 0.7, one of 3 replicas at 0.9 and one
// of 5 at 0.3, which are other fleets, and one of 4 under the load.
func fillSeries() []SeriesSample {
	return []SeriesSample{
		kvCycle(20, 4, 0.6, 0.5), kvCycle(21, 4, 0.7, 0.6), kvCycle(22, 4, 0.8, 0.7),
		kvCycle(22, 3, 0.95, 0.9), kvCycle(22, 5, 0.35, 0.3), kvCycle(10, 4, 0.95, 0.95),
	}
}

// The measured fill at the load is the median of the mean fills of the
// cycles that load was read from, on the fleet judged alone.
func TestMeasuredDecodeFillAtLoad(t *testing.T) {
	m, ok := MeasuredDecodeFillAtLoad(fillSeries(), 4, LoadP95, 20)
	require.True(t, ok)
	assert.InDelta(t, 0.6, m, 1e-12, "0.5, 0.6 and 0.7: not the 3- or 5-replica cycles, nor the one under the load")
	_, ok = MeasuredDecodeFillAtLoad(fillSeries(), 6, LoadP95, 20)
	assert.False(t, ok, "no cycle ran 6 decode replicas")
	_, ok = MeasuredDecodeFillAtLoad(fillSeries(), 4, LoadP95, 0)
	assert.False(t, ok, "no load")
	_, ok = MeasuredDecodeFillAtLoad([]SeriesSample{{Rate: 30, Decode: 4}}, 4, LoadP95, 20)
	assert.False(t, ok, "a recording that kept no fill")
}

// fillReport is spreadReport at 4 decode replicas, its second shape asked.
func fillReport(priced float64) *ReportResponse {
	r := spreadReport()
	r.Fleet.Decode = 4
	r.Shapes[1].Source = shapeSourceAsked
	for i := range r.Shapes {
		r.Shapes[i].Utilization.Decode.KVFill = FigureOf(whatif.Answer{Value: priced}, "", false)
	}
	return r
}

// A priced fill under the one the fleet measured at the load is held to it,
// and flagged; a fill at or over it, a shape the question typed, a stated
// load and another fleet are left as they are. On the B-on staircase the
// slope-error gate's line priced fill 0.49 at a load the fleet ran at 0.78.
func TestHoldFillToMeasured_NeverEmptierThanMeasured(t *testing.T) {
	r := fillReport(0.42)
	r.HoldFillToMeasured(fillSeries())
	got := r.Shapes[0].Utilization.Decode.KVFill
	require.NotNil(t, got.Value)
	assert.InDelta(t, 0.6, *got.Value, 1e-12)
	assert.Contains(t, got.Flags, FlagMeasuredFillAbovePriced)
	assert.Contains(t, r.Shapes[0].Flags, FlagMeasuredFillAbovePriced)
	require.NotNil(t, r.Shapes[0].Utilization.Decode.SlotsOccupied.Value)
	assert.InDelta(t, 12*0.6/0.42, *r.Shapes[0].Utilization.Decode.SlotsOccupied.Value, 1e-9, "the sequences scale with the fill")
	assert.InDelta(t, 0.01, *r.Shapes[0].Utilization.Decode.WaitProbability.Value, 1e-12, "the wait stays the one priced")
	assert.InDelta(t, 0.42, *r.Shapes[1].Utilization.Decode.KVFill.Value, 1e-12, "a shape asked is other traffic")
	assert.NotContains(t, r.Shapes[1].Flags, FlagMeasuredFillAbovePriced)

	r = fillReport(0.65)
	r.HoldFillToMeasured(fillSeries())
	assert.InDelta(t, 0.65, *r.Shapes[0].Utilization.Decode.KVFill.Value, 1e-12, "priced above the measured: the price stands")
	assert.NotContains(t, r.Shapes[0].Flags, FlagMeasuredFillAbovePriced)

	r = fillReport(0.42)
	r.Load.Source = "stated"
	r.HoldFillToMeasured(fillSeries())
	assert.InDelta(t, 0.42, *r.Shapes[0].Utilization.Decode.KVFill.Value, 1e-12, "a stated load was not measured")

	r = fillReport(0.42)
	r.Fleet.Decode = 6
	r.HoldFillToMeasured(fillSeries())
	assert.InDelta(t, 0.42, *r.Shapes[0].Utilization.Decode.KVFill.Value, 1e-12, "no cycle ran the fleet judged")
}

// A fleet measured at or past the band's top at the load is saturated there:
// the fill, the slots and the wait are refused, whatever the line priced.
func TestHoldFillToMeasured_AtTheBandTopIsSaturated(t *testing.T) {
	r := fillReport(0.49)
	hot := []SeriesSample{kvCycle(41, 4, 0.82, 0.81), kvCycle(42, 4, 0.83, 0.82), kvCycle(43, 4, 0.82, 0.80)}
	r.HoldFillToMeasured(hot)
	u := r.Shapes[0].Utilization.Decode
	for name, f := range map[string]Figure{"fill": u.KVFill, "slots": u.SlotsOccupied, "wait": u.WaitProbability} {
		require.NotNil(t, f.Refused, name)
		assert.Equal(t, string(whatif.Saturated), f.Refused.Reason, name)
		assert.Nil(t, f.Value, name)
	}
	assert.Contains(t, u.KVFill.Refused.Detail, "0.810")
	assert.Contains(t, r.Shapes[0].Flags, FlagMeasuredFillAbovePriced)
}
