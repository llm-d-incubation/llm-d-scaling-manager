package slo

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The planner's default TTFT recipe reaches the TTFT learner's fit only by
// its switches, each off from the constructor: SwitchV2NLLine fits the
// variant v2nl-line, SwitchV2KVHold and SwitchV2RemainderSpread its modes.
// With all three off the fit is asked exactly what it was before
// (modelMixtureSwitches), and each switch sets its one field.
//
// Negative control: on the parent commit the three names are unknown to
// SetSwitchesForReplay, and the test fails at its first require.
func TestModelLearners_ThePlannerRecipeReachesTheFit(t *testing.T) {
	a := New(nil, nil)
	assert.False(t, a.v2NLLine, "off from the constructor")
	assert.False(t, a.v2KVHold, "off from the constructor")
	assert.False(t, a.v2RemainderSpread, "off from the constructor")
	assert.Equal(t, modelMixtureSwitches, v2FixesOff(t, a).mixtureSwitches(), "every switch off: the fit as before")

	t0 := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		set  func(*whatif.RankMixtureSwitches)
	}{
		{SwitchV2NLLine, func(sw *whatif.RankMixtureSwitches) { sw.NLLine = true }},
		{SwitchV2KVHold, func(sw *whatif.RankMixtureSwitches) { sw.KVHold = true }},
		{SwitchV2RemainderSpread, func(sw *whatif.RankMixtureSwitches) { sw.RemainderSpread = true }},
	} {
		assert.Contains(t, ReplaySwitchNames(), tc.name)
		for _, on := range []bool{false, true} {
			clk := clocktesting.NewFakePassiveClock(t0)
			a := tableOff(t, New(nil, nil).WithClock(clk).WithModelRefits(ModelRefitEvery, false))
			asked := emptyGateFits(v2FixesOff(t, a))
			require.NoError(t, a.SetSwitchesForReplay(map[string]bool{tc.name: on}))
			refitWithAFitInUse(t, a, clk, t0)
			require.NotEmpty(t, *asked)
			want := modelMixtureSwitches
			if on {
				tc.set(&want)
			}
			for _, sw := range *asked {
				assert.Equal(t, want, sw, "%s %v", tc.name, on)
			}
		}
	}

	// All three on: the planner's default, as whatifapi.TTFTModelOptions
	// fits v2nl-line with both modes.
	a = New(nil, nil)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchV2NLLine: true, SwitchV2KVHold: true,
		SwitchV2RemainderSpread: true, SwitchV2HeldOutFoldSpread: true}))
	sw := a.mixtureSwitches()
	assert.Equal(t, whatif.QueueRankMixtureNLLine, sw.Model())
	assert.True(t, sw.KVHold && sw.RemainderSpread && sw.Stratified && sw.HeldOutFoldSpread)
}
