package itl

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// ReadingsSpread is the fill the usable readings span; a reading with no
// fill or no ITL is not one of them.
func TestReadingsSpread_SpansTheUsableReadings(t *testing.T) {
	assert.Zero(t, ReadingsSpread(nil))
	assert.Zero(t, ReadingsSpread([]Observation{{K: 0.2, ITLSec: 0.01}}), "one reading spans nothing")
	rs := []Observation{{K: 0.20, ITLSec: 0.01}, {K: 0.05, ITLSec: 0.01}, {K: 0.31, ITLSec: 0.01}, {K: 0.9, ITLSec: 0}, {K: 0, ITLSec: 0.01}}
	assert.InDelta(t, 0.26, ReadingsSpread(rs), 1e-12)
	assert.InDelta(t, DefaultMinKSpread/6, FallbackStackedSpread, 1e-12)
}
