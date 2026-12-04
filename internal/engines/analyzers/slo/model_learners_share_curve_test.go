package slo

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The TTFT learner asks its fit for v2's share profile at the load
// (whatif.RankMixtureSwitches.ShareLoadCurve) only with
// SwitchV2ShareLoadCurve, off from the constructor, so the controller keeps
// one profile at every load until it is flipped (#169); its other switches
// are the ones it always fitted with. The class table's switches carry it
// too, and the fit reads it for v2 only.
func TestModelLearners_TheShareLoadCurveSwitchReachesTheFit(t *testing.T) {
	assert.False(t, New(nil, nil).v2ShareLoadCurve, "off from the constructor")
	assert.False(t, modelMixtureSwitches.ShareLoadCurve)
	assert.Contains(t, ReplaySwitchNames(), SwitchV2ShareLoadCurve)
	t0 := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	for _, on := range []bool{false, true} {
		clk := clocktesting.NewFakePassiveClock(t0)
		a := tableOff(t, New(nil, nil).WithClock(clk).WithModelRefits(ModelRefitEvery, false))
		asked := emptyGateFits(v2FixesOff(t, a))
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchV2ShareLoadCurve: on}))
		refitWithAFitInUse(t, a, clk, t0)
		require.NotEmpty(t, *asked)
		want := modelMixtureSwitches
		want.ShareLoadCurve = on
		for _, sw := range *asked {
			assert.Equal(t, want, sw, "switch %v", on)
		}
		v2 := a.tableSwitches(string(whatif.QueueRankMixture), false)
		assert.Equal(t, on, v2.ShareLoadCurve, "switch %v", on)
		assert.Equal(t, on, v2.Options(4).ShareLoadCurve, "switch %v: v2's fit reads it", on)
		nl := a.tableSwitches(string(whatif.QueueRankMixtureNLLine), false)
		assert.False(t, nl.Options(4).ShareLoadCurve, "the variant reads its shares at the load already")
	}
}
