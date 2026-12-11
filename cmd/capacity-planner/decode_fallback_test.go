package main

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// fallbackOff runs t with saturation.SwitchDecodeFallbackLine off: a test
// of what a decode with no full fit answers without the fallback line, the
// refusal it falls back to and the hints it gives, which the fallback
// leaves standing where it cannot read a line.
func fallbackOff(t *testing.T) {
	t.Helper()
	lineSwitches(t, map[string]bool{saturation.SwitchDecodeFallbackLine: false})
}

// pinnedLineOff is fallbackOff with saturation.SwitchITLLineMeanFillSEGate
// off too: a test of what a decode pinned on the default intercept
// (PinnedDefaultB) answers. Its recordings (ttft-three-pods and the
// staircases) are pinned by the gate on the fill's spread; the gate on the
// slope's error, which the planner runs, forms each a line of its own, so
// the premise needs the spread gate.
func pinnedLineOff(t *testing.T) {
	t.Helper()
	lineSwitches(t, map[string]bool{saturation.SwitchDecodeFallbackLine: false, saturation.SwitchITLLineMeanFillSEGate: false})
}

// pinnedLineNoPrior is pinnedLineOff with saturation.SwitchDecodeClassPrior
// off too: a test of the refusal a decode pinned on the default intercept
// gives with no prior to price it on, the path the --assume-itl-b workflow
// and the PinnedDefaultB hint rest on. With the prior on, the same decode is
// priced on the prior (applyFallbackLine).
func pinnedLineNoPrior(t *testing.T) {
	t.Helper()
	lineSwitches(t, map[string]bool{saturation.SwitchDecodeFallbackLine: false, saturation.SwitchITLLineMeanFillSEGate: false,
		saturation.SwitchDecodeClassPrior: false})
}

// spreadGateLine runs t with saturation.SwitchITLLineMeanFillSEGate off: the
// decode line gated on the fill's spread, as before the switch.
func spreadGateLine(t *testing.T) {
	t.Helper()
	lineSwitches(t, map[string]bool{saturation.SwitchITLLineMeanFillSEGate: false})
}

// lineSwitches runs t with the saturation replay switches set, and restores
// the switches t found when it ends.
func lineSwitches(t *testing.T, set map[string]bool) {
	t.Helper()
	saved := testReplaySwitches
	testReplaySwitches = map[string]map[string]bool{learnreplay.PackageSaturation: set}
	t.Cleanup(func() { testReplaySwitches = saved })
}

// narrowFleetState is a P/D decode held at fills 0.16 to 0.27 on a true line
// of 10 ms + 30 ms x k, its floor read below the band at fill 0.08: no full
// fit, and the line the tracker kept is line (zero for none, else on the
// default intercept). on is saturation.SwitchDecodeFallbackLine.
func narrowFleetState(line itl.Model, tier string, on bool) *learnreplay.State {
	truth := itl.Model{A: 0.03, B: 0.010}
	rs := make([]itl.Observation, 0, 10)
	for i := range 10 {
		k := 0.16 + 0.11*float64(i)/9
		rs = append(rs, itl.Observation{K: k, ITLSec: truth.ITLAt(k)})
	}
	d := learnreplay.VariantState{Variant: "d", Role: string(domain.RoleDecode), Replicas: 11,
		Line: line, Tier: tier, CapacityTokens: 6e6, BatchCap: 64, Ranks: 4,
		Shape:        learnreplay.MeasuredShape{InputTokens: 20000, OutputTokens: 400},
		BelowBandITL: truth.ITLAt(0.08), BelowBandFill: 0.08}
	d.Readings.All = rs
	return &learnreplay.State{DecodeFallbackLine: on, Variants: []learnreplay.VariantState{d,
		{Variant: "p", Role: string(domain.RolePrefill)}}}
}

// rateAt is decode's rate at a mean TPOT of ms milliseconds, headroom 1.
func rateAt(pv pricedVariant, ms float64) whatif.Result {
	return whatif.RateForTPOT(pv.decode, whatif.RateQuery{Target: whatif.TPOTTarget{Seconds: ms / 1000}, Headroom: 1})
}

// With saturation.SwitchDecodeFallbackLine, a decode with no full fit is
// priced on the line through its floor and its readings, flagged
// DecodeFallbackLine; off, it stays refused, as before. Both the variant
// that learned no line and the one on the default intercept are priced.
func TestDecodeFallback_PricesADecodeWithNoFullFit(t *testing.T) {
	for name, c := range map[string]struct {
		line   itl.Model
		tier   string
		reason whatif.Reason
	}{
		"no line":           {reason: whatif.NoLine},
		"default intercept": {line: itl.Model{A: 0.05, B: itl.DefaultBaselineSec}, tier: whatif.TierPinnedB, reason: whatif.PinnedDefaultB},
	} {
		t.Run(name, func(t *testing.T) {
			off, err := (&answerFlags{}).decodeVariants(narrowFleetState(c.line, c.tier, false))
			require.NoError(t, err)
			require.Len(t, off, 1)
			u, refused := rateAt(off[0], 20).(whatif.Unanswerable)
			require.True(t, refused, "premise: off, decode is not priced")
			assert.Equal(t, c.reason, u.Reason)
			assert.Nil(t, off[0].fallback)

			on, err := (&answerFlags{}).decodeVariants(narrowFleetState(c.line, c.tier, true))
			require.NoError(t, err)
			pv := on[0]
			require.NotNil(t, pv.fallback)
			assert.Equal(t, whatif.TierFallback, pv.decode.Tier)
			assert.InDelta(t, 0.03, pv.decode.Line.A, 1e-9, "the true line, through the floor")
			assert.InDelta(t, 0.010, pv.decode.Line.B, 1e-12)
			assert.True(t, slices.Contains(pv.flags, whatif.DecodeFallbackLine), "flags %v", pv.flags)
			a, priced := pv.qualify(rateAt(pv, 20)).(whatif.Answer)
			require.True(t, priced, "on, decode is priced")
			assert.Positive(t, a.Value)
			assert.True(t, slices.Contains(a.Flags, whatif.DecodeFallbackLine), "the figure says so: %v", a.Flags)
			assert.Contains(t, pv.fallbackWords(), "provisional")
		})
	}
}

// A line the tracker fitted is priced on its own with the switch on, and an
// aggregated variant is left as it is.
func TestDecodeFallback_LeavesAFittedOrStatedLineAlone(t *testing.T) {
	own := itl.Model{A: 0.03, B: 0.010}
	vs, err := (&answerFlags{}).decodeVariants(narrowFleetState(own, whatif.TierOLS, true))
	require.NoError(t, err)
	assert.Nil(t, vs[0].fallback)
	assert.Equal(t, whatif.TierOLS, vs[0].decode.Tier)

	agg := narrowFleetState(itl.Model{}, "", true)
	agg.Variants[0].Role = string(domain.RoleBoth)
	vs, err = (&answerFlags{}).decodeVariants(agg)
	require.NoError(t, err)
	assert.Nil(t, vs[0].fallback, "an aggregated variant's line carries its prefill: left as it is")
}

// classTables runs t with the per-class fallback bands and the class
// priors set.
func classTables(t *testing.T, bands []whatif.FallbackBand, priors []whatif.DecodePrior) {
	t.Helper()
	ob, op := whatif.DecodeFallbackBands, whatif.DecodeClassPriors
	whatif.DecodeFallbackBands, whatif.DecodeClassPriors = bands, priors
	t.Cleanup(func() { whatif.DecodeFallbackBands, whatif.DecodeClassPriors = ob, op })
}

// With saturation.SwitchDecodeFallbackBandByClass, a fallback figure carries
// its class's band on its basis (the wire reads it); off, none, and the
// wire reads whatif.DecodeFallbackBand as before.
func TestDecodeFallback_TheBandIsTheClasses(t *testing.T) {
	classTables(t, []whatif.FallbackBand{{Cell: "", Factor: 1.9, Coverage: 0.9, Figures: 50, Recordings: 7, Clusters: 7,
		Calibration: whatif.EstimateCalibratedPooled}}, nil)
	for _, byClass := range []bool{false, true} {
		st := narrowFleetState(itl.Model{}, "", true)
		st.DecodeFallbackBandByClass = byClass
		vs, err := (&answerFlags{}).decodeVariants(st)
		require.NoError(t, err)
		pv := vs[0]
		require.NotNil(t, pv.fallback)
		a, ok := pv.qualify(rateAt(pv, 30)).(whatif.Answer)
		require.True(t, ok)
		if !byClass {
			assert.Nil(t, a.Basis.DecodeBand, "off, the basis names no class band")
			continue
		}
		require.NotNil(t, a.Basis.DecodeBand)
		assert.InDelta(t, 1.9, a.Basis.DecodeBand.Factor, 0)
		assert.Contains(t, pv.fallbackWords(), "1.90")
	}
}

// With saturation.SwitchDecodeClassPrior, a decode the fallback line cannot
// price (two readings, under itl.FallbackMinReadings) is priced on its
// class's prior through its latest readings, flagged DecodeClassPrior with
// the prior's rate band; off, it stays refused.
func TestDecodeFallback_TheClassPriorWhereTheFallbackRefuses(t *testing.T) {
	classTables(t, nil, []whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 2.2, Coverage: 0.9,
		Clusters: 6, Source: whatif.EstimateDecodeClassPrior}, Mu: whatif.FallbackBand{Factor: 1.4, Clusters: 6}}})
	for _, prior := range []bool{false, true} {
		st := narrowFleetState(itl.Model{}, "", true)
		st.Variants[0].Readings.All = st.Variants[0].Readings.All[:2]
		st.DecodeClassPrior = prior
		vs, err := (&answerFlags{}).decodeVariants(st)
		require.NoError(t, err)
		pv := vs[0]
		assert.Nil(t, pv.fallback, "premise: the fallback refuses two readings")
		r := pv.qualify(rateAt(pv, 20))
		if !prior {
			_, refused := r.(whatif.Unanswerable)
			assert.True(t, refused, "off, the decode stays refused")
			assert.Nil(t, pv.prior)
			continue
		}
		require.NotNil(t, pv.prior)
		assert.InDelta(t, 3, pv.decode.Line.A/pv.decode.Line.B, 1e-9, "the class's ratio")
		a, ok := r.(whatif.Answer)
		require.True(t, ok, "on, decode is priced")
		assert.True(t, slices.Contains(a.Flags, whatif.DecodeClassPrior), "flags %v", a.Flags)
		require.NotNil(t, a.Basis.DecodeBand)
		assert.Equal(t, whatif.EstimateDecodeClassPrior, a.Basis.DecodeBand.EstimateSourceOf())
		assert.Contains(t, pv.fallbackWords(), "class prior")
	}
}

// Enough readings that give no line with a positive slope (a flat window)
// are priced on the class prior through them, flagged DecodeClassPrior,
// with the prior on: a refusal answered at the bound sizes nothing. The
// words name the real reason, the fallback line giving none from its ten
// readings, not too few of them; with the fallback line off, that it is
// off. With the prior off (saturation.SwitchDecodeClassPrior) the window
// stays refused, as before.
func TestDecodeFallback_ThePriorPricesAFlatWindow(t *testing.T) {
	classTables(t, nil, []whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 2.2, Clusters: 6}}})
	flat := func(fallback, prior bool) pricedVariant {
		st := narrowFleetState(itl.Model{}, "", fallback)
		st.DecodeClassPrior = prior
		d := &st.Variants[0]
		d.BelowBandITL, d.BelowBandFill = 0, 0
		for i := range d.Readings.All {
			d.Readings.All[i].ITLSec = 0.02
		}
		vs, err := (&answerFlags{}).decodeVariants(st)
		require.NoError(t, err)
		return vs[0]
	}
	pv := flat(true, true)
	assert.Nil(t, pv.fallback, "premise: a flat window gives no fallback line")
	require.NotNil(t, pv.prior, "a flat window of ten readings is priced on the prior")
	assert.False(t, pv.priorStacked)
	assert.InDelta(t, 3, pv.decode.Line.A/pv.decode.Line.B, 1e-9, "the class's ratio")
	a, ok := pv.qualify(rateAt(pv, 20)).(whatif.Answer)
	require.True(t, ok, "decode is priced")
	assert.Contains(t, a.Flags, whatif.DecodeClassPrior)
	words := pv.fallbackWords()
	assert.Contains(t, words, "the fallback line gave none from its 10 readings")
	assert.NotContains(t, words, "too few readings")

	off := flat(false, true)
	require.NotNil(t, off.prior)
	assert.Contains(t, off.fallbackWords(), "no line of its own prices from its 10 readings, and the fallback line is off")

	none := flat(true, false)
	assert.Nil(t, none.prior, "the prior off")
	_, refused := none.qualify(rateAt(none, 20)).(whatif.Unanswerable)
	assert.True(t, refused, "the prior off: refused, as before")
}
