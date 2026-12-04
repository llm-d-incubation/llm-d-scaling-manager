package slo

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchTTFTFallbackBand is off from the constructor, and a replay can turn
// it on.
func TestTTFT_TheFallbackBandOffFromTheConstructor(t *testing.T) {
	assert.False(t, New(nil, nil).ttftFallbackBand)
	assert.Contains(t, ReplaySwitchNames(), SwitchTTFTFallbackBand)
	a := New(nil, nil)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTTFTFallbackBand: true}))
	assert.True(t, a.ttftFallbackBand)
}

// fallbackInputs is a prefill variant of 2 Ready pods whose estimate has no
// a (no low-load minute, the engine-timing fit refused) but a law.
func fallbackInputs(on bool) ttftInputs {
	law := prefill.Law{S0: 0.25, Slope: 55e-6, Prompt: 3000, PromptLow: 1500, PromptHigh: 6000, Ranks: 4, Minutes: 900}
	law.VP = 4 * law.Prompt / (law.S0 + law.Slope*law.Prompt)
	est := prefill.Estimate{VP: 16000, VPSource: prefill.SourcePeakUnderQueue, ARefused: prefill.TooFewLowLoadMinutes,
		FByPods: map[int]float64{2: 1.1}, Law: &law}
	return ttftInputs{fallback: on, est: est, pods: 2, percent: 90, prompt: 3000,
		spread: whatif.PromptSpread{CV: 1}, flow: whatif.FlowControl{State: whatif.FlowControlNoSeries}}
}

// Off, an estimate with no a is refused NoFixedLatency, as before; on, the
// fallback prices it, flagged, and the figure carries the refusal and its
// band.
func TestTTFT_TheFallbackBandPricesARefusedEstimate(t *testing.T) {
	target := whatif.TTFTTarget{Seconds: 5, Percentile: 0.9}
	off := gateOrPrice(ptrInputs(fallbackInputs(false)), true, 1, target)
	require.NotNil(t, off.rateRefused)
	assert.Equal(t, whatif.NoFixedLatency, off.rateRefused.Reason)
	assert.True(t, math.IsNaN(off.predicted))

	on := gateOrPrice(ptrInputs(fallbackInputs(true)), true, 1, target)
	require.NotNil(t, on.rate, "%+v", on.rateRefused)
	assert.True(t, on.rate.HasFlag(whatif.TTFTFallback))
	assert.True(t, on.rate.HasFlag(whatif.FallbackForNoFixedLatency))
	require.NotNil(t, on.at)
	require.NotNil(t, on.at.Fallback)
	assert.Equal(t, whatif.NoFixedLatency, on.at.Fallback.Refused)
	assert.Greater(t, on.at.Fallback.Hi, on.at.Seconds)
}

// ptrInputs is in by address, as gateOrPrice takes it.
func ptrInputs(in ttftInputs) *ttftInputs { return &in }
