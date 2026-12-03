package itl

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readingsOn is n readings of line m at fills from 0.16 to 0.27, a
// production decode's narrow range, each ITL moved by the matching entry of
// noise (cycled).
func readingsOn(m Model, n int, noise ...float64) []Observation {
	const lo, hi = 0.16, 0.27
	rs := make([]Observation, n)
	for i := range rs {
		k := lo + (hi-lo)*float64(i)/float64(n-1)
		e := 0.0
		if len(noise) > 0 {
			e = noise[i%len(noise)]
		}
		rs[i] = Observation{K: k, ITLSec: m.ITLAt(k) + e}
	}
	return rs
}

// Through the floor and readings of a true line over a fill range too
// narrow for the full fit, the fallback gives the line back.
func TestFallbackLine_ThroughTheFloorRecoversTheLine(t *testing.T) {
	truth := Model{A: 0.03, B: 0.010}
	floor := Observation{K: 0.08, ITLSec: truth.ITLAt(0.08)}
	f, ok := FallbackLine(floor, readingsOn(truth, 10))
	require.True(t, ok)
	assert.Equal(t, FallbackFromFloor, f.Source)
	assert.InDelta(t, truth.A, f.Model.A, 1e-9)
	assert.InDelta(t, truth.B, f.Model.B, 1e-12)
	assert.Equal(t, 10, f.Readings)
	assert.InDelta(t, 0.19, f.Spread, 1e-9, "from the floor's fill to the top reading")
	assert.InDelta(t, 0, f.SlopeError, 1e-12, "exact readings: no error")
}

// Scattered readings give a slope with its standard error, and the line
// still passes through the floor.
func TestFallbackLine_ReadsTheSlopeErrorOfScatteredReadings(t *testing.T) {
	truth := Model{A: 0.03, B: 0.010}
	floor := Observation{K: 0.08, ITLSec: truth.ITLAt(0.08)}
	f, ok := FallbackLine(floor, readingsOn(truth, 12, 0.001, -0.001, 0.0005, -0.0005))
	require.True(t, ok)
	assert.InDelta(t, floor.ITLSec, f.Model.ITLAt(floor.K), 1e-12, "through the floor")
	assert.Positive(t, f.SlopeError)
	assert.InDelta(t, truth.A, f.Model.A, 4*f.SlopeError)
}

// With no floor read, the readings' own least-squares line.
func TestFallbackLine_NoFloorIsTheReadingsLine(t *testing.T) {
	truth := Model{A: 0.03, B: 0.010}
	f, ok := FallbackLine(Observation{}, readingsOn(truth, 10))
	require.True(t, ok)
	assert.Equal(t, FallbackFromReadings, f.Source)
	assert.InDelta(t, truth.A, f.Model.A, 1e-9)
	assert.InDelta(t, truth.B, f.Model.B, 1e-9)
}

// A floor the readings sit under gives no slope through it: the readings'
// line stands where it is a line, and nothing where it is not.
func TestFallbackLine_RefusesWhatIsNoLine(t *testing.T) {
	truth := Model{A: 0.03, B: 0.010}
	high := Observation{K: 0.08, ITLSec: 0.05}
	f, ok := FallbackLine(high, readingsOn(truth, 10))
	require.True(t, ok)
	assert.Equal(t, FallbackFromReadings, f.Source, "a falling line through the floor is no line")

	_, ok = FallbackLine(Observation{}, readingsOn(Model{A: -0.01, B: 0.02}, 10))
	assert.False(t, ok, "a falling line")
	_, ok = FallbackLine(Observation{K: 0.08, ITLSec: 0.012}, readingsOn(truth, 2))
	assert.False(t, ok, "under FallbackMinReadings readings")
	_, ok = FallbackLine(Observation{}, []Observation{{K: math.NaN(), ITLSec: 0.01}, {K: 0.2, ITLSec: math.Inf(1)}, {K: 0, ITLSec: 0.01}})
	assert.False(t, ok, "no usable reading")
}
