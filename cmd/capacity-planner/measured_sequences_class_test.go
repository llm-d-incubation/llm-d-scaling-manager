package main

import (
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The edge does not move when a window switches between the fallback line
// and the prior. On a class with no row of its own the pooled prior's band
// (1.91) is wider than the class's fallback band (about 1.42). A dense
// window on the held fallback line read 11 sequences a replica at 8
// measured; the same window priced on the prior (the fallback refusing for
// a cycle) read 15. Both now read 11.
func TestMeasuredSequences_TheEdgeHoldsAcrossTheSwitchToThePrior(t *testing.T) {
	classTables(t, []whatif.FallbackBand{{Cell: "", Factor: 1.42, Coverage: 0.9, Clusters: 5}},
		[]whatif.DecodePrior{{Cell: "", Ratio: 3.3, Rate: whatif.FallbackBand{Factor: 1.91, Coverage: 0.9, Clusters: 5}}})
	priced := func(held bool) pricedVariant {
		st := agedOutState(held)
		st.DecodeFallbackBandByClass = true
		st.Variants[0].MeasuredSequences = 8
		vs, err := (&answerFlags{}).decodeVariants(st)
		require.NoError(t, err)
		return vs[0]
	}
	line, prior := priced(true), priced(false)
	require.NotNil(t, line.fallbackHeld, "premise: the held fallback line prices")
	require.NotNil(t, prior.prior, "premise: the prior prices")
	assert.InDelta(t, 11.0, line.decode.Measured.Ceiling(), 0, "on the fallback line: floor(8 x 1.42)")
	assert.InDelta(t, 11.0, prior.decode.Measured.Ceiling(), 0, "on the prior: 11 again, not floor(8 x 1.91) = 15")
	require.NotNil(t, prior.decodeBand)
	assert.InDelta(t, 1.91, prior.decodeBand.Factor, 0, "the prior's figures keep the prior's band")
}

// With the band by class off (saturation.SwitchDecodeFallbackBandByClass),
// a fallback line's figures carry the pooled band and no class band. Its
// line still stops at the class's edge. Without one it was read to the
// batch cap.
func TestMeasuredSequences_TheFallbackLineWithTheClassBandOffHasAnEdge(t *testing.T) {
	classTables(t, []whatif.FallbackBand{{Cell: "", Factor: 1.42, Coverage: 0.9, Clusters: 5}},
		[]whatif.DecodePrior{{Cell: "", Ratio: 3.3, Rate: whatif.FallbackBand{Factor: 1.91, Coverage: 0.9, Clusters: 5}}})
	st := agedOutState(true)
	st.DecodeFallbackBandByClass = false
	st.Variants[0].MeasuredSequences = 8
	vs, err := (&answerFlags{}).decodeVariants(st)
	require.NoError(t, err)
	pv := vs[0]
	require.NotNil(t, pv.fallbackHeld, "premise: the held fallback line prices")
	assert.Nil(t, pv.decodeBand, "off: the figures name no class band")
	assert.Equal(t, whatif.MeasuredSequences{Most: 8, Band: 1.42}, pv.decode.Measured, "the class's edge, not none")
	assert.InDelta(t, 11.0, pv.decode.Measured.Ceiling(), 0)
}

// The prior priced through the measured TPOT's floor (no ITL read at a fill)
// widens its figures' band by 1 + Ratio, the line's rise to a full cache.
// The edge reads neither that widened band nor the prior's alone. It reads
// the class's edge, the narrower fallback band here: 8 x 1.6 = 12 a
// replica, not 8 x 2.2 = 17, nor 8 x 8.8 = 70.
func TestMeasuredSequences_ThePriorOnTheMeasuredTPOTReadsTheClassEdge(t *testing.T) {
	classTables(t, []whatif.FallbackBand{{Cell: "", Factor: 1.6, Coverage: 0.9, Clusters: 5}},
		[]whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 2.2, Clusters: 6}}})
	st := stackedState(false)
	d := &st.Variants[0]
	d.Readings.All, d.Params, d.MeasuredSequences = nil, &capacity.EngineParams{}, 8
	for i := range 12 {
		st.TPOTWindows = append(st.TPOTWindows, whatif.TPOTWindow{Sum: float64(100 * (12 + i)), Count: 100 * 1000})
	}
	vs, err := (&answerFlags{}).decodeVariants(st)
	require.NoError(t, err)
	pv := vs[0]
	require.NotNil(t, pv.prior)
	require.True(t, pv.priorOnTPOT, "premise: the prior runs through the measured TPOT")
	require.NotNil(t, pv.decodeBand)
	assert.InDelta(t, 2.2*4, pv.decodeBand.Factor, 1e-9, "the figures' band is widened by 1 + ratio")
	assert.Equal(t, whatif.MeasuredSequences{Most: 8, Band: 1.6}, pv.decode.Measured, "the class's edge, not the widened or the prior's band")
	assert.InDelta(t, 12.0, pv.decode.Measured.Ceiling(), 0)
}

// The edge band each shipped class reads, on the fallback line and on the
// prior alike: moe-ep the prior's 1.152 (its fallback band is 1.39); unknown
// its fallback band 1.437 (its prior's is 1.917); dense and moe-tp, which
// have no rows of their own, the pooled fallback band 1.418 (the pooled
// prior's is 1.91).
func TestMeasuredSequences_TheShippedTablesEdges(t *testing.T) {
	for moe, want := range map[string]float64{"moe-ep": 1.152, whatif.ClassUnknown: 1.437, "dense": 1.418, "moe-tp": 1.418} {
		p, ok := whatif.DecodeClassPriorFor(moe)
		require.True(t, ok, moe)
		assert.InDelta(t, want, edgeBandFor(moe, whatif.DecodeFallbackBandFor(moe)).Factor, 0, "%s on the fallback line", moe)
		assert.InDelta(t, want, edgeBandFor(moe, p.Rate).Factor, 0, "%s on the prior", moe)
	}
	assert.Equal(t, "dense", whatif.MoEClassName(capacity.MoEDense), "premise: the class names read")
}

// At a small Most the edge is the band's, not the next whole sequence: a
// busiest cycle of 1.05 sequences a replica on a class edge of 1.152 holds
// the line at 1.21 a replica, on the prior and on the fallback line alike.
// ceil(1.05) = 2 read it 1.9 times past what ran, unflagged, where the
// controller holds its mu at the same edge.
func TestMeasuredSequences_ASmallMostStaysInTheBand(t *testing.T) {
	classTables(t, []whatif.FallbackBand{{Cell: "", Factor: 1.42, Coverage: 0.9, Clusters: 5}},
		[]whatif.DecodePrior{{Cell: "", Ratio: 3.3, Rate: whatif.FallbackBand{Factor: 1.152, Coverage: 0.9, Clusters: 5}}})
	for _, held := range []bool{true, false} {
		st := agedOutState(held)
		st.DecodeFallbackBandByClass = true
		st.Variants[0].MeasuredSequences = 1.05
		vs, err := (&answerFlags{}).decodeVariants(st)
		require.NoError(t, err)
		pv := vs[0]
		require.True(t, pv.fallback != nil || pv.prior != nil, "premise: a line not of its own prices")
		assert.InDelta(t, 1.05*1.152, pv.decode.Measured.Ceiling(), 1e-12, "held %v: 1.21 a replica, not ceil(1.05) = 2", held)
	}
}

// With no calibrated band left (a bad or overridden table), the edge stands
// at the most measured, and a fleet held there never moves it. The planner
// says so in the answer's assumptions, on the fallback line and on the
// prior alike; with a calibrated band it says nothing. The figure it names
// is the edge (Ceiling), one sequence at a Most of 0.5, not the Most.
func TestMeasuredSequences_AnUncalibratedEdgeIsSaid(t *testing.T) {
	assumedAt := func(fallback, prior float64, held bool, most float64) []string {
		classTables(t, []whatif.FallbackBand{{Cell: "", Factor: fallback, Coverage: 0.9, Clusters: 5}},
			[]whatif.DecodePrior{{Cell: "", Ratio: 3.3, Rate: whatif.FallbackBand{Factor: prior, Coverage: 0.9, Clusters: 5}}})
		st := agedOutState(held)
		st.DecodeFallbackBandByClass = true
		st.Variants[0].MeasuredSequences = most
		vs, err := (&answerFlags{}).decodeVariants(st)
		require.NoError(t, err)
		require.True(t, vs[0].fallback != nil || vs[0].prior != nil, "premise: a line not of its own prices")
		return (&answerFlags{}).readFleet(st, nil, ttftQuestion{q: 0.9}, &vs[0]).in.Assumed
	}
	assumed := func(fallback, prior float64, held bool) []string { return assumedAt(fallback, prior, held, 8) }
	said := func(as []string) bool {
		return slices.ContainsFunc(as, func(a string) bool { return strings.Contains(a, "check the class tables") })
	}
	for _, held := range []bool{true, false} {
		assert.True(t, said(assumed(math.NaN(), 1, held)), "held %v: no band calibrated, and nothing said", held)
		assert.False(t, said(assumed(1.42, 1.152, held)), "held %v: a calibrated edge is not flagged", held)
		at := assumedAt(math.NaN(), 1, held, 0.5)
		assert.True(t, slices.ContainsFunc(at, func(a string) bool { return strings.Contains(a, "decode edge at 1 sequences a replica") }),
			"held %v: the edge, 1, not the Most, 0.5: %q", held, at)
	}
}
