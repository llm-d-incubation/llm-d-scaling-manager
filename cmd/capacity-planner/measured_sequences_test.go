package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A decode priced on the class prior or the fallback line is not read past
// the most sequences a replica was measured to run, times the band it
// carries (whatif.Decode.Measured); one on its own line is held by FitTop,
// and carries none. Every decode knows the fleet its floor was read on.
func TestMeasuredSequences_ThePlannerSetsTheCeiling(t *testing.T) {
	classTables(t, []whatif.FallbackBand{{Cell: "", Factor: 1.9, Coverage: 0.9, Clusters: 7}},
		[]whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 2.2, Coverage: 0.9, Clusters: 6}}})
	priced := func(prior bool, line itl.Model, tier string) pricedVariant {
		st := narrowFleetState(line, tier, true)
		st.DecodeFallbackBandByClass = true
		if prior {
			st.Variants[0].Readings.All = st.Variants[0].Readings.All[:2]
			st.DecodeClassPrior = true
		}
		st.Variants[0].MeasuredSequences = 6.5
		vs, err := (&answerFlags{}).decodeVariants(st)
		require.NoError(t, err)
		return vs[0]
	}

	pv := priced(true, itl.Model{}, "")
	require.NotNil(t, pv.prior)
	assert.Equal(t, whatif.MeasuredSequences{Most: 6.5, Band: 2.2}, pv.decode.Measured, "the prior's band")
	assert.Equal(t, 11, pv.decode.BelowBand.Replicas)

	pv = priced(false, itl.Model{}, "")
	require.NotNil(t, pv.fallback)
	// The prior's band, not the fallback line's 1.9: the edge is the
	// fleet's (edgeBandFor).
	assert.Equal(t, whatif.MeasuredSequences{Most: 6.5, Band: 2.2}, pv.decode.Measured, "the class prior's band")

	own := priced(false, itl.Model{A: 0.03, B: 0.01}, whatif.TierOLS)
	require.Nil(t, own.fallback)
	require.Nil(t, own.prior)
	assert.Zero(t, own.decode.Measured, "an own line carries no ceiling")
	assert.Equal(t, 11, own.decode.BelowBand.Replicas)
}

// The measured-sequences ceiling is an edge of the fleet's data, so the line
// that prices the window does not move it. On the evening GLM-5.3 window the
// readings aged out after 18:00:30. Before the hold, the class prior priced
// the window, and its band of 1.152 put the edge at 10 sequences a replica.
// The held fallback line (learnreplay.FallbackHold) priced it at its own
// band of 1.39, so the edge rose to 12. The day plan then sized the
// short-prompt buckets 17:45 to 18:00 at two decode replicas fewer than the
// router's TPOT-by-sequences line, which meets 11 ms at 10.7 a replica. Here
// the fallback band (1.39) is wider than the prior's (1.152), as on class
// moe-ep. The held line and the prior carry the same ceiling, and the short-
// prompt rate it holds at 11 ms is the same. A class with no prior reads
// the line's own band.
func TestMeasuredSequences_TheEdgeDoesNotMoveWithTheLine(t *testing.T) {
	classTables(t, []whatif.FallbackBand{{Cell: "", Factor: 1.39, Coverage: 0.9, Clusters: 5}},
		[]whatif.DecodePrior{{Cell: "", Ratio: 3.3, Rate: whatif.FallbackBand{Factor: 1.152, Coverage: 0.9, Clusters: 5}}})
	const most = 8.807
	priced := func(held bool) pricedVariant {
		st := agedOutState(held)
		st.DecodeFallbackBandByClass = true
		st.Variants[0].MeasuredSequences = most
		vs, err := (&answerFlags{}).decodeVariants(st)
		require.NoError(t, err)
		return vs[0]
	}
	prior, held := priced(false), priced(true)
	require.NotNil(t, prior.prior, "premise: nothing held, the prior prices")
	require.NotNil(t, held.fallbackHeld, "premise: the held fallback line prices")
	require.NotNil(t, held.decodeBand)
	assert.InDelta(t, 1.39, held.decodeBand.Factor, 0, "the figures keep the fallback line's band")

	assert.InDelta(t, 10.0, prior.decode.Measured.Ceiling(), 0, "most x the prior's band: floor(8.807 x 1.152)")
	assert.InDelta(t, prior.decode.Measured.Ceiling(), held.decode.Measured.Ceiling(), 0,
		"the held line is read no further past the busiest cycle than the prior: 10 sequences a replica, not floor(8.807 x 1.39) = 12")
	// At 20 ms both lines carry more than the edge, so the edge holds the
	// rate. The held line held to 12 sequences carried 20% more (26.61
	// against 22.18 r/s): the fewer decode replicas the day plan asked.
	rate := func(pv pricedVariant) float64 {
		r, ok := rateAt(pv, 20).(whatif.Answer)
		require.True(t, ok, "%v", rateAt(pv, 20))
		return r.Value
	}
	lp, lh := rate(prior), rate(held)
	assert.InEpsilon(t, lp, lh, 1e-9, "the same edge holds the same rate: held %.4g r/s against the prior's %.4g", lh, lp)

	classTables(t, []whatif.FallbackBand{{Cell: "", Factor: 1.39, Coverage: 0.9, Clusters: 5}}, nil)
	none := priced(true)
	require.NotNil(t, none.fallbackHeld)
	assert.Equal(t, whatif.MeasuredSequences{Most: most, Band: 1.39}, none.decode.Measured, "no prior for the class: the line's own band")
}
