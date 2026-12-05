package whatifapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A TTFT the fallback priced goes on the wire with its estimate: the value,
// the fallback's source, the refusal it stands in for, and its band, the
// upper side widened past the served peak; the estimates' pass keeps it. The
// model's own TTFT has no such estimate.
func TestFigure_TTFTFallbackCarriesItsBand(t *testing.T) {
	b := whatif.TTFTFallbackBand
	tt := whatif.TTFT{Seconds: 2, Flags: []whatif.Flag{whatif.TTFTFallback, whatif.FallbackForNoPrefillCapacity},
		Fallback: &whatif.TTFTFallbackBasis{Refused: whatif.NoPrefillCapacity, Detail: "served only", Lo: 2 / b.Factor,
			Hi: 2 * b.Factor, HiFactor: b.Factor, Band: b}}
	f := figureOf(tt, unitSeconds, true)
	require.NotNil(t, f.Estimate)
	e := *f.Estimate
	assert.Equal(t, string(whatif.EstimateTTFTFallback), e.Source)
	assert.Equal(t, string(whatif.NoPrefillCapacity), e.ModelRefused)
	assert.Contains(t, e.Reason, "fallback: the TTFT model refused (NoPrefillCapacity: served only)")
	require.NotNil(t, e.Band)
	assert.InDelta(t, 2/b.Factor, e.Band.Lo, 1e-12)
	require.NotNil(t, e.Band.Hi)
	assert.InDelta(t, 2*b.Factor, *e.Band.Hi, 1e-12)
	require.NotNil(t, e.Band.Spread, "both sides at the factor: a point band")
	assert.Same(t, f.Estimate, fallbackKept(f), "the estimates' pass keeps it")
	assert.Contains(t, f.Flags, string(whatif.FallbackForNoPrefillCapacity), "the refusal is a flag")

	wide := tt
	basis := *tt.Fallback
	basis.HiFactor, basis.Hi = 1.5*b.Factor, 2*1.5*b.Factor
	wide.Fallback = &basis
	w := figureOf(wide, unitSeconds, true)
	require.NotNil(t, w.Estimate)
	assert.Nil(t, w.Estimate.Band.Spread, "a widened upper side is no symmetric spread")
	assert.InDelta(t, 1.5*b.Factor, w.Estimate.Band.Factor, 1e-12)

	own := figureOf(whatif.TTFT{Seconds: 2}, unitSeconds, true)
	assert.Nil(t, own.Estimate)
}
