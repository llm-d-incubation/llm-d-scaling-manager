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

// spreadGateLine runs t with saturation.SwitchITLLineMeanFillSEGate off: the
// decode line gated on the fill's spread, as before the switch.
func spreadGateLine(t *testing.T) {
	t.Helper()
	lineSwitches(t, map[string]bool{saturation.SwitchITLLineMeanFillSEGate: false})
}

// lineSwitches runs t with the saturation replay switches set.
func lineSwitches(t *testing.T, set map[string]bool) {
	t.Helper()
	testReplaySwitches = map[string]map[string]bool{learnreplay.PackageSaturation: set}
	t.Cleanup(func() { testReplaySwitches = nil })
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
