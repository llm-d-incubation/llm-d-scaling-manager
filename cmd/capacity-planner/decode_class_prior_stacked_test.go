package main

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// stackedState is narrowFleetState with its ten readings stacked at fills
// 0.020 to 0.029, one ITL, and no floor below the band: the fallback line
// reads no slope from them.
func stackedState(stacked bool) *learnreplay.State {
	st := narrowFleetState(itl.Model{}, "", true)
	st.DecodeClassPrior, st.DecodeClassPriorStacked = true, stacked
	d := &st.Variants[0]
	d.BelowBandITL, d.BelowBandFill = 0, 0
	for i := range d.Readings.All {
		d.Readings.All[i] = itl.Observation{K: 0.020 + 0.001*float64(i), ITLSec: 0.0134}
	}
	return st
}

// With saturation.SwitchDecodeClassPriorStacked, readings stacked at one
// fill are no evidence against a line: the class prior stands in through
// their anchor, and says why. Off, they stay refused, as a flat
// window does; a window that spreads over the fill stays refused either way.
func TestDecodeFallback_ThePriorStandsInForStackedReadings(t *testing.T) {
	classTables(t, nil, []whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 2.2, Clusters: 6}}})
	require.Less(t, 0.009, itl.FallbackStackedSpread, "premise: the readings stack")

	off, err := (&answerFlags{}).decodeVariants(stackedState(false))
	require.NoError(t, err)
	assert.Nil(t, off[0].fallback, "premise: no fallback line")
	assert.Nil(t, off[0].prior, "off: ten readings are evidence against a line")
	_, refused := off[0].qualify(rateAt(off[0], 20)).(whatif.Unanswerable)
	assert.True(t, refused)

	on, err := (&answerFlags{}).decodeVariants(stackedState(true))
	require.NoError(t, err)
	pv := on[0]
	require.NotNil(t, pv.prior)
	assert.True(t, pv.priorStacked)
	assert.InDelta(t, 3, pv.decode.Line.A/pv.decode.Line.B, 1e-9, "the class's ratio")
	assert.InDelta(t, 0.0245, pv.priorAnchor.K, 1e-12, "through the readings' anchor")
	a, ok := pv.qualify(rateAt(pv, 20)).(whatif.Answer)
	require.True(t, ok, "on, decode is priced")
	assert.True(t, slices.Contains(a.Flags, whatif.DecodeClassPrior), "flags %v", a.Flags)
	assert.Contains(t, pv.fallbackWords(), "stack at one fill")

	// A flat window spread over the fill is evidence against a line, on too.
	flat := narrowFleetState(itl.Model{}, "", true)
	flat.DecodeClassPrior, flat.DecodeClassPriorStacked = true, true
	d := &flat.Variants[0]
	d.BelowBandITL, d.BelowBandFill = 0, 0
	for i := range d.Readings.All {
		d.Readings.All[i].ITLSec = 0.02
	}
	vs, err := (&answerFlags{}).decodeVariants(flat)
	require.NoError(t, err)
	assert.Nil(t, vs[0].prior, "spread over %.2f of fill: not stacked", itl.ReadingsSpread(d.Readings.All))
}

// Where no reading has a fill, the stacked prior is anchored on the floor
// read below the band.
func TestDecodeFallback_TheStackedPriorAnchorsOnTheFloor(t *testing.T) {
	classTables(t, nil, []whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 2.2, Clusters: 6}}})
	for _, stacked := range []bool{false, true} {
		st := stackedState(stacked)
		d := &st.Variants[0]
		for i := range d.Readings.All {
			d.Readings.All[i].K = 0
		}
		d.BelowBandFill, d.BelowBandITL = 0.08, 0.0136
		vs, err := (&answerFlags{}).decodeVariants(st)
		require.NoError(t, err)
		if !stacked {
			assert.Nil(t, vs[0].prior, "off: no reading to anchor the prior on")
			continue
		}
		require.NotNil(t, vs[0].prior)
		assert.Equal(t, itl.Observation{K: 0.08, ITLSec: 0.0136}, vs[0].priorAnchor)
		assert.InDelta(t, 0.0136, vs[0].decode.Line.ITLAt(0.08), 1e-12, "the line runs through the floor")
	}
}
