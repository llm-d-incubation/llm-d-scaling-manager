package itl

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// LineError is the root mean square of the residuals, unread under
// LineErrorMinReadings readings or on no line; a reading with no fill or no
// ITL is not one.
func TestLineError(t *testing.T) {
	m := Model{A: 0.03, B: 0.010}
	rs := make([]Observation, 0, 8)
	for i := range 8 {
		k := 0.1 + 0.2*float64(i)/7
		e := 0.001
		if i%2 == 1 {
			e = -0.001
		}
		rs = append(rs, Observation{K: k, ITLSec: m.ITLAt(k) + e})
	}
	assert.InDelta(t, 0.001, LineError(rs, m), 1e-12)
	assert.InDelta(t, 0.001, LineError(append(rs, Observation{K: 0, ITLSec: 0.5}, Observation{K: 0.2}), m), 1e-12,
		"unusable readings are left out")
	assert.Zero(t, LineError(rs[:2], m), "two readings")
	assert.Zero(t, LineError(rs, Model{}), "no line")
}
