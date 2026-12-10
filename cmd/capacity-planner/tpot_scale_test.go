package main

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
