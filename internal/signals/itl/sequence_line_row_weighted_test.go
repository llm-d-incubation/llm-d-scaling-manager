package itl

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rowWeightedGroups is three busy groups of 500 readings each on
// ITL = 4.3 ms + 0.43 ms*n (n 3, 6 and 11), and two sparse end groups of
// BelowBandMinReadings readings off it: 3 ms at n 1 and 15 ms at n 20.
func rowWeightedGroups() *SequenceReadings {
	line := func(n float64) float64 { return 0.0043 + 0.00043*n }
	s := &SequenceReadings{}
	for _, g := range []struct {
		n, itl float64
		count  int
	}{
		{1, 0.0030, BelowBandMinReadings},
		{3, line(3), 500},
		{6, line(6), 500},
		{11, line(11), 500},
		{20, 0.0150, BelowBandMinReadings},
	} {
		for range g.count {
			s.Note(SequenceReading{Sequences: g.n, Fill: g.n * 1e-3, ITLSec: g.itl})
		}
	}
	return s
}

// The line by sequences under RowWeighted (saturation.SwitchITLLineRowWeighted)
// weights each group's mean by its readings: at the busy centre (n 6) it
// reads the busy groups' line within 1%. Unweighted (the negative control,
// as before), the two sparse end groups tilt it, and it reads 4% low there.
func TestSequenceLine_RowWeightedFollowsTheBusyGroups(t *testing.T) {
	want := 0.0043 + 0.00043*6
	on := rowWeightedGroups().Fit(true)
	off := rowWeightedGroups().Fit(false)
	require.True(t, on.Identified(), on.Why)
	require.True(t, off.Identified(), off.Why)
	assert.True(t, on.RowWeighted)
	assert.False(t, off.RowWeighted)
	assert.InEpsilon(t, want, on.Line.ITLAt(6), 0.01, "on: the busy centre")
	assert.Less(t, off.Line.ITLAt(6), 0.97*want, "off: the end groups pull the centre low")
	assert.Equal(t, on.Groups, off.Groups)
	assert.Equal(t, on.Readings, off.Readings)
}

// With every group of one count, the weighted line is the unweighted one.
func TestSequenceLine_RowWeightedOnEqualGroupsIsTheLine(t *testing.T) {
	build := func() *SequenceReadings {
		s := &SequenceReadings{}
		for i, n := range []float64{1, 2, 4, 8, 16, 32} {
			for j := range sequenceRepeats {
				noise := 1 + 0.01*float64((i*7+j*3)%5-2)
				s.Note(SequenceReading{Sequences: n * 1.1, Fill: n * 1e-3, ITLSec: (0.008 + 0.0003*n) * noise})
			}
		}
		return s
	}
	a, b := build().Fit(true), build().Fit(false)
	require.True(t, a.Identified(), a.Why)
	assert.InDelta(t, b.Line.A, a.Line.A, 1e-12)
	assert.InDelta(t, b.Line.B, a.Line.B, 1e-12)
}
