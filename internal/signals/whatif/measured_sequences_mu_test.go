package whatif

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The ceiling the planner and the controller read from one place
// (MeasuredSequencesOn): a line of the variant's own (no band) carries
// none, one on the prior or the fallback line carries the most measured
// times that line's band.
func TestMeasuredSequencesOn_OnlyALineNotTheVariantsOwn(t *testing.T) {
	assert.Equal(t, MeasuredSequences{}, MeasuredSequencesOn(8.8066, nil))
	assert.Equal(t, MeasuredSequences{Most: 8.8066, Band: 1.152}, MeasuredSequencesOn(8.8066, &FallbackBand{Factor: 1.152}))
}

// The controller's mu on the evening decode's prior, priced at the batch
// cap (256 sequences a replica), is held to the rate one replica carries at
// the ceiling, a tenth of the fleet's 62.8 r/s at ten (RateForTPOT, the
// planner's figure on the same line), at the ceiling's 10 sequences. A mu
// already under the ceiling's rate, or a decode with no ceiling, is left
// as it is.
func TestMuAtMeasuredSequences_TheControllerStopsWhereThePlannerDoes(t *testing.T) {
	d := eveningDecode(10)
	open := DerivedMu{Rate: 256 / 0.0121 / 202, Seqs: 256, TokenSec: 256 / 0.0121, OK: true}
	held := MuAtMeasuredSequences(open, d)
	assert.True(t, held.AtMeasuredSequences)
	assert.InDelta(t, eveningCeiling/10, held.Rate, 0.001)
	assert.InDelta(t, 10, held.Seqs, 1e-9)
	assert.InDelta(t, held.Rate*202, held.TokenSec, 1e-9)

	under := DerivedMu{Rate: 1, Seqs: 2, TokenSec: 202, OK: true}
	assert.Equal(t, under, MuAtMeasuredSequences(under, d))
	none := d
	none.Measured = MeasuredSequences{}
	assert.Equal(t, open, MuAtMeasuredSequences(open, none))
	assert.Equal(t, DerivedMu{Why: "no-line"}, MuAtMeasuredSequences(DerivedMu{Why: "no-line"}, d))
}
