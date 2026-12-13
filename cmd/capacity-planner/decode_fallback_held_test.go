package main

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// agedOutState is narrowFleetState at the end of a stretch below the
// band's floor: the readings that drew its fallback line aged out of the
// window (itl.DefaultObservationMaxAge) and none replaced them, as on the
// evening GLM-5.3 window after 18:00:30. held keeps the last line the
// replay read (learnreplay.FallbackHold); the class prior is on.
func agedOutState(held bool) *learnreplay.State {
	st := narrowFleetState(itl.Model{}, "", true)
	st.DecodeClassPrior = true
	d := &st.Variants[0]
	if held {
		d.FallbackHold = learnreplay.FallbackHold{Readings: d.Readings.All,
			Floor: itl.Observation{K: d.BelowBandFill, ITLSec: d.BelowBandITL}, At: time.Date(2026, 12, 13, 18, 28, 0, 0, time.UTC)}
	}
	d.Readings.All = nil
	return st
}

// When the readings that supported a decode fallback line age out, the last
// line stands, flagged held, as the prefill law holds its last
// (prefill.Law.Held), and the variant is not dropped to the class prior. On
// the evening window the fallback line priced the first half within 1.8%;
// at the window's end its readings were gone and the prior read 16.6% low.
func TestDecodeFallback_TheLastLineIsHeldWhenItsReadingsAgeOut(t *testing.T) {
	fresh, err := (&answerFlags{}).decodeVariants(narrowFleetState(itl.Model{}, "", true))
	require.NoError(t, err)
	require.NotNil(t, fresh[0].fallback, "premise: the readings give a fallback line")

	vs, err := (&answerFlags{}).decodeVariants(agedOutState(true))
	require.NoError(t, err)
	pv := vs[0]
	require.NotNil(t, pv.fallback, "the held line, not the class prior")
	assert.Nil(t, pv.prior)
	require.NotNil(t, pv.fallbackHeld)
	assert.Equal(t, fresh[0].decode.Line, pv.decode.Line, "the line the readings gave before they aged out")
	assert.True(t, slices.Contains(pv.flags, whatif.DecodeFallbackLine), "flags %v", pv.flags)
	assert.True(t, slices.Contains(pv.flags, whatif.DecodeFallbackHeld), "the figure says it is held: %v", pv.flags)
	assert.Contains(t, pv.fallbackWords(), "held from 18:28:00 UTC")
	a, ok := pv.qualify(rateAt(pv, 20)).(whatif.Answer)
	require.True(t, ok)
	b, ok := fresh[0].qualify(rateAt(fresh[0], 20)).(whatif.Answer)
	require.True(t, ok)
	assert.InDelta(t, b.Value, a.Value, 1e-9*b.Value, "priced as the line before its readings aged out")
	assert.True(t, slices.Contains(a.Flags, whatif.DecodeFallbackHeld), "%v", a.Flags)

	// With nothing held (a window that never read a line), the prior
	// prices it, as before.
	none, err := (&answerFlags{}).decodeVariants(agedOutState(false))
	require.NoError(t, err)
	assert.Nil(t, none[0].fallback)
	assert.Nil(t, none[0].fallbackHeld)
	assert.NotNil(t, none[0].prior)
}
