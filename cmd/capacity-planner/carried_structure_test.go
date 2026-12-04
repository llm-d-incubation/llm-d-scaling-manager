package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// carriedState is narrowFleetState's fleet on its own line, the prefill
// variant's V_P and share read.
func carriedState(line itl.Model, vp, share float64) *learnreplay.State {
	st := narrowFleetState(line, whatif.TierOLS, true)
	st.Variants[1] = learnreplay.VariantState{Variant: "p", Role: string(domain.RolePrefill)}
	st.Prefill = []learnreplay.PrefillState{{Variant: "p", Pods: 2, EstimateRead: true, RawShare: share,
		Estimate: prefill.Estimate{VP: vp, VPSamples: 10}}}
	return st
}

// A fit is priced on the structure carried across the fits: each fit's line,
// V_P and share weighted by its readings and halved every half-life. One
// half-life after the first fit, the second fit weighs twice the first.
func TestCarriedStructure_ForgetsByHalfLife(t *testing.T) {
	assert.Nil(t, newCarriedStructure(0), "no half-life: each fit on its own window")
	c := newCarriedStructure(6 * time.Hour)
	t0 := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	first, second := itl.Model{A: 0.03, B: 0.010}, itl.Model{A: 0.06, B: 0.016}

	res := &whatifapi.Resolved{Pricer: &servedState{st: carriedState(first, 1000, 0.6)}}
	c.fit(t0, res)
	ss := res.Pricer.(*servedState)
	assert.Equal(t, first, ss.carriedLines["d"], "one fit: its own line")

	orig := carriedState(second, 4000, 0.9)
	res = &whatifapi.Resolved{Pricer: &servedState{st: orig}}
	c.fit(t0.Add(6*time.Hour), res)
	ss = res.Pricer.(*servedState)
	line := ss.carriedLines["d"]
	assert.InDelta(t, (0.5*0.03+0.06)/1.5, line.A, 1e-12)
	assert.InDelta(t, (0.5*0.010+0.016)/1.5, line.B, 1e-12)
	assert.InDelta(t, (0.5*1000+4000)/1.5, ss.st.Prefill[0].Estimate.VP, 1e-9)
	assert.InDelta(t, (0.5*0.6+0.9)/1.5, ss.st.Prefill[0].RawShare, 1e-12)
	assert.Equal(t, 4000.0, orig.Prefill[0].Estimate.VP, "the fit's own state is not written")
	assert.Equal(t, 0.9, orig.Prefill[0].RawShare)
}

// A window that reads no line, or a refused V_P, teaches nothing and is not
// priced on the carried figure: it stays as the window says.
func TestCarriedStructure_OnlyWhatTheWindowRead(t *testing.T) {
	c := newCarriedStructure(6 * time.Hour)
	t0 := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	c.fit(t0, &whatifapi.Resolved{Pricer: &servedState{st: carriedState(itl.Model{A: 0.03, B: 0.010}, 1000, 0.6)}})

	st := carriedState(itl.Model{A: 0.03, B: 0.010}, 4000, 0.9)
	st.Variants[0].Readings.All = nil
	st.Prefill[0].Estimate.VPRefused = "refused"
	res := &whatifapi.Resolved{Pricer: &servedState{st: st}}
	c.fit(t0.Add(time.Hour), res)
	ss := res.Pricer.(*servedState)
	assert.InDelta(t, 0.03, ss.carriedLines["d"].A, 1e-15, "a line read from no readings adds nothing")
	assert.InDelta(t, 0.010, ss.carriedLines["d"].B, 1e-15)
	assert.Equal(t, 4000.0, ss.st.Prefill[0].Estimate.VP, "a refused V_P stays the window's")
	w := c.lines["d"].a.weight
	assert.InDelta(t, 10*0.8908987181403393, w, 1e-9, "the first fit's 10 readings, an hour of a 6 h half-life later")
}

// The window's level, the carried line: a decode variant is priced on its
// carried line where its window prices one, its tier the window's.
func TestCarriedStructure_DecodePricedOnTheCarriedLine(t *testing.T) {
	carried := itl.Model{A: 0.05, B: 0.012}
	f := &answerFlags{carriedLines: map[string]itl.Model{"d": carried}}
	vs, err := f.decodeVariants(narrowFleetState(itl.Model{A: 0.03, B: 0.010}, whatif.TierOLS, true))
	require.NoError(t, err)
	assert.Equal(t, carried, vs[0].decode.Line)
	assert.Equal(t, whatif.TierOLS, vs[0].decode.Tier)

	vs, err = f.decodeVariants(narrowFleetState(itl.Model{}, "", false))
	require.NoError(t, err)
	assert.True(t, vs[0].decode.Line.IsZero(), "a window that prices no line stays refused")

	vs, err = f.decodeVariants(narrowFleetState(itl.Model{}, "", true))
	require.NoError(t, err)
	assert.Equal(t, carried, vs[0].decode.Line, "the fallback line is the window's: the carried one prices it")
	assert.Equal(t, whatif.TierFallback, vs[0].decode.Tier, "and the tier says it is provisional")
}
