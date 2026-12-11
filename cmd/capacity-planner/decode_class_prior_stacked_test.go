package main

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// stackedState is narrowFleetState with its ten readings stacked at fills
// 0.020 to 0.029, one ITL, and no floor below the band: the fallback line
// reads no slope from them.
func stackedState(stacked bool) *learnreplay.State {
	st := narrowFleetState(itl.Model{}, "", true)
	st.DecodeClassPrior, st.DecodeClassPriorStacked = true, stacked
	d := &st.Variants[0]
	d.BelowBandITL, d.BelowBandFill = 0, 0
	for i := range d.Readings.All {
		d.Readings.All[i] = itl.Observation{K: 0.020 + 0.001*float64(i), ITLSec: 0.0134}
	}
	return st
}

// With saturation.SwitchDecodeClassPriorStacked, readings stacked at one
// fill are no evidence against a line: the class prior stands in through
// their anchor, and says why. Off, the prior stands in too, as for any
// window whose fallback line gives none (with the prior on, such a decode
// is priced, not refused), but
// its words say the fallback line gave none, not that the readings stack;
// a window that spreads over the fill is not stacked, on or off.
func TestDecodeFallback_ThePriorStandsInForStackedReadings(t *testing.T) {
	classTables(t, nil, []whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 2.2, Clusters: 6}}})
	require.Less(t, 0.009, itl.FallbackStackedSpread, "premise: the readings stack")

	off, err := (&answerFlags{}).decodeVariants(stackedState(false))
	require.NoError(t, err)
	assert.Nil(t, off[0].fallback, "premise: no fallback line")
	require.NotNil(t, off[0].prior, "off: priced on the prior")
	assert.False(t, off[0].priorStacked, "off: not marked stacked")
	oa, ok := off[0].qualify(rateAt(off[0], 20)).(whatif.Answer)
	require.True(t, ok, "off, decode is priced")
	assert.True(t, slices.Contains(oa.Flags, whatif.DecodeClassPrior), "flags %v", oa.Flags)
	assert.NotContains(t, off[0].fallbackWords(), "stack at one fill")
	assert.Contains(t, off[0].fallbackWords(), "the fallback line gave none")

	on, err := (&answerFlags{}).decodeVariants(stackedState(true))
	require.NoError(t, err)
	pv := on[0]
	require.NotNil(t, pv.prior)
	assert.True(t, pv.priorStacked)
	assert.InDelta(t, 3, pv.decode.Line.A/pv.decode.Line.B, 1e-9, "the class's ratio")
	assert.InDelta(t, 0.0245, pv.priorAnchor.K, 1e-12, "through the readings' anchor")
	a, ok := pv.qualify(rateAt(pv, 20)).(whatif.Answer)
	require.True(t, ok, "on, decode is priced")
	assert.True(t, slices.Contains(a.Flags, whatif.DecodeClassPrior), "flags %v", a.Flags)
	assert.Contains(t, pv.fallbackWords(), "stack at one fill")

	// A flat window spread over the fill is not stacked, on too: priced on
	// the prior, not marked stacked.
	flat := narrowFleetState(itl.Model{}, "", true)
	flat.DecodeClassPrior, flat.DecodeClassPriorStacked = true, true
	d := &flat.Variants[0]
	d.BelowBandITL, d.BelowBandFill = 0, 0
	for i := range d.Readings.All {
		d.Readings.All[i].ITLSec = 0.02
	}
	vs, err := (&answerFlags{}).decodeVariants(flat)
	require.NoError(t, err)
	require.NotNil(t, vs[0].prior, "spread over %.2f of fill: priced on the prior", itl.ReadingsSpread(d.Readings.All))
	assert.False(t, vs[0].priorStacked, "spread over %.2f of fill: not stacked", itl.ReadingsSpread(d.Readings.All))
}

// Where no reading has a fill (a window that read decode's floor below the
// band and nothing else: NoLine), the prior is anchored on that floor, with
// the stacked switch on or off: decode is priced, flagged DecodeClassPrior,
// within the prior's band, and its words say it runs through the floor. The
// planner always answers.
func TestDecodeFallback_ThePriorAnchorsOnTheFloor(t *testing.T) {
	classTables(t, nil, []whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 2.2, Clusters: 6}}})
	for _, stacked := range []bool{false, true} {
		st := stackedState(stacked)
		d := &st.Variants[0]
		for i := range d.Readings.All {
			d.Readings.All[i].K = 0
		}
		d.BelowBandFill, d.BelowBandITL = 0.08, 0.0136
		vs, err := (&answerFlags{}).decodeVariants(st)
		require.NoError(t, err)
		pv := vs[0]
		require.NotNil(t, pv.prior, "stacked %v: the floor anchors the prior", stacked)
		assert.Equal(t, itl.Observation{K: 0.08, ITLSec: 0.0136}, pv.priorAnchor)
		assert.InDelta(t, 0.0136, pv.decode.Line.ITLAt(0.08), 1e-12, "the line runs through the floor")
		assert.InDelta(t, 3, pv.decode.Line.A/pv.decode.Line.B, 1e-9, "the class's ratio")
		a, ok := pv.qualify(rateAt(pv, 20)).(whatif.Answer)
		require.True(t, ok, "stacked %v: decode is priced", stacked)
		assert.True(t, slices.Contains(a.Flags, whatif.DecodeClassPrior), "flags %v", a.Flags)
		assert.Contains(t, pv.fallbackWords(), "through the floor read below the band")
	}
}

// A window that read no ITL at a fill at all, neither a reading nor a
// floor, but measured its requests' TPOT, is priced on the prior through
// that TPOT's floor put at fill 0, where its engine config was read: the
// line lies at or above the true one, its band widened by the line's rise
// to a full cache. With no engine config it stays unpriced (the day plan
// answers it at the bound).
func TestDecodeFallback_NoReadingPricesThePriorOnTheMeasuredTPOT(t *testing.T) {
	classTables(t, nil, []whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 2.2, Clusters: 6}}})
	state := func(params bool) *learnreplay.State {
		st := stackedState(false)
		d := &st.Variants[0]
		d.Readings.All = nil
		if params {
			d.Params = &capacity.EngineParams{}
		}
		// Twelve cycles' TPOT, 12 ms to 23 ms a token: the floor is the
		// second least, 13 ms (itl.BelowBandQuantile of twelve).
		for i := range 12 {
			st.TPOTWindows = append(st.TPOTWindows, whatif.TPOTWindow{Sum: float64(100 * (12 + i)), Count: 100 * 1000})
		}
		return st
	}
	require.InDelta(t, 0.013, measuredTPOTFloor(state(true)), 1e-12)

	none, err := (&answerFlags{}).decodeVariants(state(false))
	require.NoError(t, err)
	assert.Nil(t, none[0].prior, "no engine config: no class to read a prior for")
	_, refused := none[0].qualify(rateAt(none[0], 20)).(whatif.Unanswerable)
	assert.True(t, refused)

	vs, err := (&answerFlags{}).decodeVariants(state(true))
	require.NoError(t, err)
	pv := vs[0]
	require.NotNil(t, pv.prior)
	assert.True(t, pv.priorOnTPOT)
	assert.False(t, pv.priorOnFloor)
	assert.Equal(t, itl.Observation{ITLSec: 0.013}, pv.priorAnchor)
	assert.InDelta(t, 0.013, pv.decode.Line.B, 1e-12, "the measured floor at fill 0")
	assert.InDelta(t, 3, pv.decode.Line.A/pv.decode.Line.B, 1e-9, "the class's ratio")
	require.NotNil(t, pv.decodeBand)
	assert.InDelta(t, 2.2*4, pv.decodeBand.Factor, 1e-9, "widened by 1 + ratio")
	a, ok := pv.qualify(rateAt(pv, 20)).(whatif.Answer)
	require.True(t, ok, "decode is priced")
	assert.True(t, slices.Contains(a.Flags, whatif.DecodeClassPrior), "flags %v", a.Flags)
	assert.Contains(t, pv.fallbackWords(), "the measured TPOT's floor")
}

// An aggregated variant (its role both) whose engines read no ITL at a
// fill and publish no TPOT histogram is priced on its class prior through
// the floor of the mean ITL they measured (State.EngineITLMeans, the
// figure learnreplay.CycleLatency reads), flagged DecodeClassPrior, where it
// was left with no line and answered at the bound. With an ITL line of its
// own it is left as it is, and with no mean ITL read it stays unpriced.
func TestDecodeFallback_AnAggregatedVariantPricesOnItsMeasuredITL(t *testing.T) {
	classTables(t, nil, []whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 2.2, Clusters: 6}}})
	state := func(means int) *learnreplay.State {
		st := stackedState(false)
		d := &st.Variants[0]
		d.Role, d.Readings.All, d.Params = string(domain.RoleBoth), nil, &capacity.EngineParams{}
		d.BelowBandITL, d.BelowBandFill = 0, 0
		// Mean ITL 12 ms to 23 ms a cycle: the floor is the second least,
		// 13 ms (itl.BelowBandQuantile of twelve).
		for i := range means {
			st.EngineITLMeans = append(st.EngineITLMeans, 0.001*float64(12+i))
		}
		return st
	}
	require.InDelta(t, 0.013, measuredTPOTFloor(state(12)), 1e-12)

	vs, err := (&answerFlags{}).decodeVariants(state(12))
	require.NoError(t, err)
	pv := vs[0]
	require.NotNil(t, pv.prior, "an aggregated variant priced on its class prior")
	assert.Nil(t, pv.fallback, "no fallback line: an aggregated variant has no steps of decode's own")
	assert.True(t, pv.priorOnTPOT)
	assert.InDelta(t, 0.013, pv.decode.Line.B, 1e-12, "the measured mean ITL's floor at fill 0")
	assert.InDelta(t, 3, pv.decode.Line.A/pv.decode.Line.B, 1e-9)
	require.NotNil(t, pv.decodeBand)
	assert.InDelta(t, 2.2*4, pv.decodeBand.Factor, 1e-9, "widened by 1 + ratio")
	a, ok := pv.qualify(rateAt(pv, 20)).(whatif.Answer)
	require.True(t, ok, "decode is priced")
	assert.True(t, slices.Contains(a.Flags, whatif.DecodeClassPrior), "flags %v", a.Flags)

	none, err := (&answerFlags{}).decodeVariants(state(0))
	require.NoError(t, err)
	assert.Nil(t, none[0].prior, "no mean ITL read: nothing to anchor on")

	lined := state(12)
	lined.Variants[0].Line = itl.Model{A: 0.02, B: 0.01}
	vs, err = (&answerFlags{}).decodeVariants(lined)
	require.NoError(t, err)
	assert.Nil(t, vs[0].prior, "an aggregated line carries its prefill: left as it is")
	assert.InDelta(t, 0.01, vs[0].decode.Line.B, 1e-12)
}

// On the acceptance recording, model-01's one variant is aggregated, reads
// no ITL at a fill and publishes no TPOT histogram, but its engines' mean
// ITL is read every cycle (State.EngineITLMeans): it is priced on its
// class's prior through that floor, flagged, not answered at the bound.
func TestDecodeFallback_TheAcceptanceAggregatedFleetPricesOnItsMeasuredITL(t *testing.T) {
	f := answerFlags{recording: "../../internal/engines/analyzers/learnreplay/testdata/goldens/acceptance/recording.jsonl.gz",
		model: "model-01", cycle: "last", window: captureFlags{}}
	st, err := f.readState(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, st.Variants)
	assert.Empty(t, st.TPOTWindows)
	assert.Empty(t, st.EngineTPOTWindows)
	require.NotEmpty(t, st.EngineITLMeans, "the engines' mean ITL, as learnreplay.CycleLatency reads it")
	floor := measuredTPOTFloor(st)
	require.Positive(t, floor)
	vs, err := f.decodeVariants(st)
	require.NoError(t, err)
	require.NotEmpty(t, vs)
	pv := vs[0]
	assert.Equal(t, domain.RoleBoth, domain.CanonicalRole(pv.state.Role))
	require.NotNil(t, pv.prior, "priced on the class prior")
	assert.True(t, pv.priorOnTPOT)
	assert.InDelta(t, floor, pv.decode.Line.B, 1e-12)
}

// model-02's aggregated variant read its engines' mean ITL on 4 cycles,
// under the itl.BelowBandMinReadings a floor needs: it is priced on its
// class's prior through the largest of the 4, flagged, and says how few.
func TestDecodeFallback_TooFewMeanITLCyclesPriceOnTheirLargest(t *testing.T) {
	f := answerFlags{recording: "../../internal/engines/analyzers/learnreplay/testdata/goldens/acceptance/recording.jsonl.gz",
		model: "model-02", cycle: "last", window: captureFlags{}}
	st, err := f.readState(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, st.EngineITLMeans)
	require.Less(t, len(st.EngineITLMeans), itl.BelowBandMinReadings)
	require.Zero(t, measuredTPOTFloor(st), "too few for a floor")
	got := measuredTPOT(st)
	assert.Equal(t, len(st.EngineITLMeans), got.short)
	assert.InDelta(t, slices.Max(st.EngineITLMeans), got.sec, 1e-12)
	vs, err := f.decodeVariants(st)
	require.NoError(t, err)
	require.NotEmpty(t, vs)
	pv := vs[0]
	require.NotNil(t, pv.prior, "priced on the class prior")
	assert.True(t, pv.priorOnTPOT)
	assert.Equal(t, got.short, pv.priorTPOTShort)
	assert.InDelta(t, got.sec, pv.decode.Line.B, 1e-12)
	assert.Contains(t, pv.fallbackWords(), "under the 10 a floor needs")
}

// measuredTPOT: a floor where a source read enough cycles; else the largest
// of the source that read the most; else nothing.
func TestMeasuredTPOT_TheLargestOfTooFew(t *testing.T) {
	st := &learnreplay.State{EngineITLMeans: []float64{0.012, 0.015, 0.013}}
	assert.Equal(t, tpotFigure{sec: 0.015, short: 3}, measuredTPOT(st))
	st.TPOTWindows = []whatif.TPOTWindow{{Count: 2, Sum: 0.04}, {Count: 1, Sum: 0.03}, {Count: 4, Sum: 0.1}, {Count: 1, Sum: 0.02}}
	assert.Equal(t, tpotFigure{sec: 0.03, short: 4}, measuredTPOT(st), "the source that read the most")
	assert.Equal(t, tpotFigure{}, measuredTPOT(&learnreplay.State{}))
	for range 10 {
		st.EngineITLMeans = append(st.EngineITLMeans, 0.014)
	}
	assert.Equal(t, tpotFigure{sec: measuredTPOTFloor(st)}, measuredTPOT(st), "a floor where one is read")
	assert.Positive(t, measuredTPOT(st).sec)
}
