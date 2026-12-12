package main

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// A fleet held to a measured TPOT (Knobs.TPOTScale) prices decode's steps
// that many times as long: at a TPOT target s times the one asked, decode's
// limit is the unheld fleet's over s, and so is each side of its band. The
// negative control is the scale dropped by the server: the limit is the
// unheld fleet's, at a target s times looser, well above it.
func TestServeTPOTScaleHoldsDecodesSteps(t *testing.T) {
	_, src := servedAPI(t)
	res, err := src.Resolve(context.Background(), whatifapi.InputsRequest{Model: "model-02",
		Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "ols-sweep.jsonl.gz"}})
	require.NoError(t, err)
	k := whatifapi.Knobs{Prefill: 2, Decode: 3, PromptTokens: 1024, OutputTokens: 1000, Headroom: 0.85}
	plain, err := res.Pricer.Fleet(k)
	require.NoError(t, err)
	knee, ok := plain.DecodeKnee().(whatif.Answer)
	require.True(t, ok, "decode's knee: %+v", plain.DecodeKnee())
	mean, _ := plain.TPOTAt(0.9 * knee.Value)
	at, ok := mean.(whatif.Answer)
	require.True(t, ok, "the mean TPOT at 0.9 of the knee: %+v", mean)

	const s = 1.3
	k.TPOTScale = s
	held, err := res.Pricer.Fleet(k)
	require.NoError(t, err)
	want, _, _ := plain.PlainLimits(100, at.Value, 1)
	got, _, _ := held.PlainLimits(100, s*at.Value, 1)
	w, ok := want.(whatif.Answer)
	require.True(t, ok, "the unheld limit: %+v", want)
	g, ok := got.(whatif.Answer)
	require.True(t, ok, "the held limit: %+v", got)
	near := func(what string, got, want float64) {
		t.Helper()
		assert.LessOrEqual(t, math.Abs(got-want), 1e-9*want, "%s: %.6g r/s, want %.6g", what, got, want)
	}
	near("the held limit, uncapped", g.Basis.Uncapped, w.Basis.Uncapped/s)
	if w.Band != nil && g.Band != nil {
		near("the held band's low side", g.Band.Lo, w.Band.Lo/s)
		near("the held band's high side", g.Band.Hi, w.Band.Hi/s)
	}
}

// A fleet held to the router's R_q at the fleet that ran
// (Knobs.TPOTRatioAnchor) prices its TPOT percentile at its mean times
// that ratio, named as the router's, in place of the R_q learned over the
// window; an assumed R_q is the operator's and governs. The negative
// control is the anchor dropped by the server: the percentile is priced on
// the learned R_q, which a live P/D fleet read at the edge of the router's
// 10-15 ms bucket (1.43 against the 1.10 measured), so no decode count met
// the p90 measured at the 11 pods that ran.
func TestServeTPOTRatioAnchorPricesThePercentile(t *testing.T) {
	_, src := servedAPI(t)
	res, err := src.Resolve(context.Background(), whatifapi.InputsRequest{Model: "model-02",
		Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "ols-sweep.jsonl.gz"}})
	require.NoError(t, err)
	k := whatifapi.Knobs{Prefill: 2, Decode: 3, PromptTokens: 1024, OutputTokens: 1000, Headroom: 0.85, TPOTPercentile: 0.9}
	plain, err := res.Pricer.Fleet(k)
	require.NoError(t, err)
	knee, ok := plain.DecodeKnee().(whatif.Answer)
	require.True(t, ok, "decode's knee: %+v", plain.DecodeKnee())
	rate := 0.9 * knee.Value

	const r = 1.1
	k.TPOTRatioAnchor = r
	held, err := res.Pricer.Fleet(k)
	require.NoError(t, err)
	mean, pct := held.TPOTAt(rate)
	m, ok := mean.(whatif.Answer)
	require.True(t, ok, "the mean TPOT: %+v", mean)
	p, ok := pct.(whatif.Answer)
	require.True(t, ok, "the p90 TPOT on the router's ratio: %+v", pct)
	assert.InDelta(t, r*m.Value, p.Value, 1e-9*p.Value, "the p90 is the mean times the router's R_q")
	ratio := held.TPOTRatio()
	require.NotNil(t, ratio.Value)
	assert.InDelta(t, r, *ratio.Value, 1e-12)
	assert.Equal(t, sourceRouterAtFleet, ratio.Source)
	assert.NotEqual(t, sourceRouterAtFleet, plain.TPOTRatio().Source, "unheld, the ratio is the learned one")

	// Decode's limit at a p90 target is the mean's at the target over R.
	got, _, _ := held.PlainLimits(100, r*m.Value, 1)
	g, ok := got.(whatif.Answer)
	require.True(t, ok, "the held limit at the p90 target: %+v", got)
	assert.InDelta(t, rate, g.Basis.Uncapped, 0.01*rate, "the p90 the fleet prices at a rate is met up to that rate")

	assumed := 1.6
	k.Assume.TPOTRatio = &assumed
	op, err := res.Pricer.Fleet(k)
	require.NoError(t, err)
	v := op.TPOTRatio()
	require.NotNil(t, v.Value)
	assert.InDelta(t, assumed, *v.Value, 1e-12, "an assumed R_q governs")
}

// A TPOT anchor's scale over 1 slows the decode the TTFT prices its decode
// part on, as it slows the decode priced: that part reads the steps measured,
// not the faster ones learned, so the fleet's TTFT at a rate is never under
// the unscaled fleet's. Under 1 the TTFT keeps the unscaled steps, the
// slower ones. Before, the TTFT's decode was never scaled, and under a
// scale of 2 its decode part read twice as fast as decode's own figures.
func TestServeTPOTScaleSlowsTheTTFTsDecode(t *testing.T) {
	pricer := recordingPricer(t, "ttft-staircase-b-on")
	knobs := func(s float64) whatifapi.Knobs {
		return whatifapi.Knobs{Headroom: 0.85, Prefill: 400, Decode: 1, TPOTScale: s,
			Assume: whatifapi.Assume{A: fp(0.02), VP: fp(1e9)}}
	}
	sfOf := func(s float64) *servedFleet {
		fl, err := pricer.Fleet(knobs(s))
		require.NoError(t, err)
		sf, ok := fl.(*servedFleet)
		require.True(t, ok, "%T", fl)
		require.NotNil(t, sf.pf.fleet.Decode, "the TTFT prices decode's part")
		return sf
	}
	plain := sfOf(0)
	line := plain.pf.fleet.Decode.Line
	require.Positive(t, line.A, "a line with a slope to scale")
	fleets := map[float64]*servedFleet{}
	for _, s := range []float64{0.25, 2} {
		sf := sfOf(s)
		fleets[s] = sf
		// By hand: over 1 both coefficients s times the unscaled line's;
		// under 1 the unscaled line as it stands.
		want := line
		if s > 1 {
			want = itl.Model{A: s * line.A, B: s * line.B}
		}
		got := sf.pf.fleet.Decode.Line
		assert.InDelta(t, want.A, got.A, 1e-12*math.Abs(want.A), "scale %g: the TTFT's decode slope", s)
		assert.InDelta(t, want.B, got.B, 1e-12*math.Abs(want.B), "scale %g: the TTFT's decode intercept", s)
	}
	knee, ok := plain.DecodeKnee().(whatif.Answer)
	require.True(t, ok, "%+v", plain.DecodeKnee())
	// Under the scaled knee (half the unscaled one at a scale of 2).
	rate := 0.25 * knee.Value
	plainAt, scaledAt := plain.TTFTAt(rate), fleets[2].TTFTAt(rate)
	at, ok := plainAt.(whatif.TTFT)
	require.True(t, ok, "%+v", plainAt)
	scaled, ok := scaledAt.(whatif.TTFT)
	require.True(t, ok, "%+v", scaledAt)
	assert.Greater(t, scaled.Seconds, at.Seconds, "the TTFT at %.4g r/s under a scale of 2", rate)
}
