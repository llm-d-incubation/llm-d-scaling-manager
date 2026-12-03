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
