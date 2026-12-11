package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A scale under 1 moves the latency, never the knee, of the point line and
// of every resample the band reads: each resample is held to its own
// unscaled knee, not to the point's. The knee's band on the scaled variant
// is the band on the variant as read, edge for edge; held to the point's
// knee, the resamples steeper than the point would sit at the point, and
// the band's lower edge, the one a fleet is held under, would rise.
func TestScaledBandHoldsEachResampleToItsOwnKnee(t *testing.T) {
	line := itl.Model{A: 0.004438, B: 0.001557}
	pv := pricedVariant{decode: whatif.Decode{Line: line, Band: whatif.DefaultBand(), CapacityTokens: 131072,
		KVPerRequest: 1500, OutputTokens: 1000, ReplicaCap: 64, Replicas: 2, Tier: whatif.TierOLS}}
	for _, f := range []float64{0.5, 0.7, 0.9, 1, 1.1, 1.3, 1.6} {
		pv.lines.Lines = append(pv.lines.Lines, whatif.Resample{Line: itl.Model{A: f * line.A, B: line.B}})
	}
	pv.lines.Drawn = len(pv.lines.Lines)
	band := func(pv pricedVariant) whatif.Answer {
		t.Helper()
		a, ok := pv.band(whatif.KneeRate(pv.decode), whatif.KneeRate).(whatif.Answer)
		require.True(t, ok)
		require.NotNil(t, a.Band)
		return a
	}
	read := band(pv)
	require.Less(t, read.Band.Lo, read.Value, "the steep resamples read a lower knee")
	for _, s := range []float64{0.25, 0.5} {
		got := band(pv.scaled(s))
		assert.InDelta(t, read.Value, got.Value, 1e-9*read.Value, "scale %g: the point's knee", s)
		assert.InDelta(t, read.Band.Lo, got.Band.Lo, 1e-9*read.Band.Lo, "scale %g: the band's lower edge", s)
		assert.InDelta(t, read.Band.Hi, got.Band.Hi, 1e-9*read.Band.Hi, "scale %g: the band's upper edge", s)
	}
	// A scale over 1 lowers the knee and each edge with it.
	got := band(pv.scaled(2))
	assert.Less(t, got.Value, read.Value)
	assert.Less(t, got.Band.Lo, read.Band.Lo)
}
