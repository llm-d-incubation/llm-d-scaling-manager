package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// A fleet held to the rate its decode pods served stably
// (Knobs.DecodeServed) reads decode's knee at least there, at that count and
// in proportion at another, flagged, on the decode priced and the one the
// TTFT is priced against (lab C3: knee 5.95 r/s where 7-8 was served, so
// every prefill count read Saturated). The decode's TPOT under the line's
// knee is the one priced without it.
func TestServeDecodeServedHoldsTheKnee(t *testing.T) {
	_, src := servedAPI(t)
	res, err := src.Resolve(context.Background(), whatifapi.InputsRequest{Model: "model-02",
		Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "ols-sweep.jsonl.gz"}})
	require.NoError(t, err)
	k := whatifapi.Knobs{Prefill: 2, Decode: 3, PromptTokens: 1024, OutputTokens: 1000, Headroom: 0.85}
	plain, err := res.Pricer.Fleet(k)
	require.NoError(t, err)
	knee, ok := plain.DecodeKnee().(whatif.Answer)
	require.True(t, ok, "decode's knee: %+v", plain.DecodeKnee())

	served := 1.26 * knee.Value
	k.DecodeServed = whatif.ServedRate{Replicas: 3, Rate: served}
	held, err := res.Pricer.Fleet(k)
	require.NoError(t, err)
	hk, ok := held.DecodeKnee().(whatif.Answer)
	require.True(t, ok, "held knee: %+v", held.DecodeKnee())
	assert.GreaterOrEqual(t, hk.Value, served*(1-1e-9), "the knee at the 3 pods that served %.4g r/s", served)
	assert.True(t, hk.HasFlag(whatif.DecodeServedFloor), "flags %v", hk.Flags)
	// The decode the TTFT is priced against holds it too (this recording
	// prices no V_P, so the TTFT itself is whatif's test).
	sf, ok := held.(*servedFleet)
	require.True(t, ok)
	if d := sf.pf.fleet.Decode; d != nil {
		assert.Equal(t, k.DecodeServed, d.Served, "the TTFT's decode")
	}
	assert.Equal(t, k.DecodeServed, sf.pv.decode.Served, "the decode priced")

	k5 := k
	k5.Decode = 5
	five, err := res.Pricer.Fleet(k5)
	require.NoError(t, err)
	fk, ok := five.DecodeKnee().(whatif.Answer)
	require.True(t, ok)
	assert.GreaterOrEqual(t, fk.Value, served*5/3*(1-1e-9), "5 pods hold 5/3 of what 3 served")

	for _, h := range []float64{0.3, 0.6, 0.9} {
		a, _ := plain.TPOTAt(h * knee.Value)
		b, _ := held.TPOTAt(h * knee.Value)
		av, aok := a.(whatif.Answer)
		bv, bok := b.(whatif.Answer)
		require.True(t, aok && bok, "TPOT at %.2f of the knee: %+v / %+v", h, a, b)
		assert.InDelta(t, av.Value, bv.Value, 1e-12, "TPOT at %.2f of the line's knee moved", h)
	}
}
