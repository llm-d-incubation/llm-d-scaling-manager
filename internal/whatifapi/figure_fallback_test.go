package whatifapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A figure priced on the decode fallback line carries its estimate: its own
// value, the source, and the calibrated band either side; any other answer
// carries none from it.
func TestFigureOf_ADecodeFallbackFigureCarriesItsBand(t *testing.T) {
	f := figureOf(whatif.Answer{Value: 10, Flags: []whatif.Flag{whatif.DecodeFallbackLine}}, unitRate, false)
	require.NotNil(t, f.Estimate)
	e := f.Estimate
	assert.Equal(t, string(whatif.EstimateDecodeFallback), e.Source)
	require.NotNil(t, e.Value)
	assert.InDelta(t, 10, *e.Value, 0)
	require.NotNil(t, e.Band)
	b := whatif.DecodeFallbackBand
	assert.InDelta(t, 10/b.Factor, e.Band.Lo, 1e-12)
	require.NotNil(t, e.Band.Hi)
	assert.InDelta(t, 10*b.Factor, *e.Band.Hi, 1e-12)
	require.NotNil(t, e.Band.Spread)
	assert.InDelta(t, b.Factor-1, *e.Band.Spread, 1e-12)
	assert.Contains(t, e.Reason, "provisional")

	assert.Nil(t, figureOf(whatif.Answer{Value: 10}, unitRate, false).Estimate)
}

// A figure whose basis names a class band carries that band, its clusters
// and its wideness; a class-prior figure carries the prior's source.
func TestFigureOf_AClassBandAndThePrior(t *testing.T) {
	thin := whatif.FallbackBand{Cell: "moe-ep", Factor: 1.8, Coverage: 0.9, Figures: 40, Recordings: 3, Clusters: 3,
		Calibration: whatif.EstimateCalibratedClass}
	f := figureOf(whatif.Answer{Value: 10, Flags: []whatif.Flag{whatif.DecodeFallbackLine}, Basis: whatif.Basis{DecodeBand: &thin}}, unitRate, false)
	require.NotNil(t, f.Estimate)
	require.NotNil(t, f.Estimate.Band)
	assert.InDelta(t, 10/1.8, f.Estimate.Band.Lo, 1e-12)
	assert.True(t, f.Estimate.Band.Wide, "three clusters: wide")
	assert.Equal(t, 3, f.Estimate.Band.Clusters)
	assert.Equal(t, string(whatif.EstimateDecodeFallback), f.Estimate.Source)

	prior := whatif.FallbackBand{Factor: 2.2, Coverage: 0.9, Clusters: 8, Source: whatif.EstimateDecodeClassPrior}
	p := figureOf(whatif.Answer{Value: 10, Flags: []whatif.Flag{whatif.DecodeClassPrior}, Basis: whatif.Basis{DecodeBand: &prior}}, unitRate, false)
	require.NotNil(t, p.Estimate)
	assert.Equal(t, string(whatif.EstimateDecodeClassPrior), p.Estimate.Source)
	assert.Contains(t, p.Estimate.Reason, "class prior")
	assert.False(t, p.Estimate.Band.Wide)
}
