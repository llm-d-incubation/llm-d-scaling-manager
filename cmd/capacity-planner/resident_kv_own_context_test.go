package main

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/shape"
)

// ownContextVariant is the decode variant of the MTP lab run's fit, priced at
// its 00:50 test step's lengths: a reading of 3022.7 tokens a request, taken
// on the long-prompt rows of the band (their own factor 1.0), and the window's
// shape over every row (351 in, 1307 out, context 1004).
func ownContextVariant(overhead float64) *pricedVariant {
	return &pricedVariant{
		state: learnreplay.VariantState{
			Shape:    learnreplay.MeasuredShape{InputTokens: 351, OutputTokens: 1307, OutputDispersion: 1},
			Resident: learnreplay.ResidentKV{PerRequest: 3022.7, Running: 128, Cycles: 16, Overhead: overhead},
		},
		shape:     shape.New(1040, 1597, 0),
		assumedIL: true, assumedOL: true,
	}
}

// With saturation.SwitchKVResidentOwnContext the asked shape is priced at the
// factor read on the reading's own rows (learnreplay.ResidentKV.Overhead):
// 1.0 x the asked context, 1040 + 1597/2. The parent scaled the reading by
// the window's context, a factor of 3.01, and priced the step's requests at
// 5532 tokens where its rows held about 700.
func TestResidentKV_AStatedShapeScalesByTheReadingsOwnRows(t *testing.T) {
	asked := shape.New(1040, 1597, 0).Context()
	pv := ownContextVariant(1.0)
	assert.InDelta(t, asked, pv.residentKV(), 1e-9)
	assert.Equal(t, kvMeasuredScaled, pv.kvSource)
}

// Off (no Overhead), the price is the parent's to the bit: the reading times
// the asked context over the window's.
func TestResidentKV_NoOwnContextIsTheParentsPrice(t *testing.T) {
	asked := shape.New(1040, 1597, 0).Context()
	window := shape.New(351, 1307, 0).WithOutputDispersion(1).KVreq
	pv := ownContextVariant(0)
	assert.Equal(t, 3022.7*asked/window, pv.residentKV())
	assert.Equal(t, kvMeasuredScaled+kvAboveContext, pv.kvSource)

	// An unscaled price never reads the factor.
	pv = ownContextVariant(1.0)
	pv.assumedIL, pv.assumedOL = false, false
	pv.shape = shape.New(351, 1307, 0)
	assert.Equal(t, 3022.7, pv.residentKV())
}
