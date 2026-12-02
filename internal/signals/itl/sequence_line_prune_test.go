package itl

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agedSequenceReadings is an old shape's readings at t0, on 20 ms + 0.2 ms*n,
// and a new shape's 40 minutes later, on 8 ms + 0.3 ms*n, each n from 1 to
// 64 in 40 steps of sequenceRepeats readings.
func agedSequenceReadings(t0 time.Time) *SequenceReadings {
	var s SequenceReadings
	for _, sh := range []struct {
		b, an float64
		at    time.Time
	}{{0.020, 0.0002, t0}, {0.008, 0.0003, t0.Add(40 * time.Minute)}} {
		for i := range 40 {
			n := 1 + 63*float64(i)/39
			for range sequenceRepeats {
				s.Note(SequenceReading{Sequences: n, Fill: n * 1e-3, ITLSec: sh.b + sh.an*n, At: sh.at})
			}
		}
	}
	return &s
}

// Prune ages the line by sequences as Window.Prune ages the line by fill:
// past DefaultObservationMaxAge the old shape's readings are gone, and the
// line is the new shape's alone. Unpruned (the negative control), it mixes
// the two.
func TestSequenceReadings_PruneAgesTheOldShapeOut(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	now := t0.Add(40 * time.Minute)

	kept := agedSequenceReadings(t0)
	all := kept.Len()
	kept.Prune(now, DefaultObservationMaxAge)
	assert.Equal(t, all/2, kept.Len(), "the old shape's half is gone")
	l := kept.Fit(false)
	require.True(t, l.Identified(), l.Why)
	assert.InDelta(t, 0.008, l.Line.B, 1e-9)
	assert.InDelta(t, 0.0003, l.Line.A, 1e-12)

	mixed := agedSequenceReadings(t0).Fit(false)
	require.True(t, mixed.Identified(), mixed.Why)
	assert.Greater(t, mixed.Line.B, 0.010, "unpruned, the old shape lifts the intercept")

	// A reading inside the window stays.
	inside := agedSequenceReadings(t0)
	inside.Prune(t0.Add(DefaultObservationMaxAge), DefaultObservationMaxAge)
	assert.Equal(t, all, inside.Len(), "at the window's edge nothing ages out")
}
