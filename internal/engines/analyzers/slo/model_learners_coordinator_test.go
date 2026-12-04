package slo

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	clocktesting "k8s.io/utils/clock/testing"
)

// SwitchV2CoordinatorParts is off from the constructor and reaches the fit
// only where it is set, as the planner's backtest switch does.
func TestModelLearners_TheCoordinatorPartsSwitchReachesTheFit(t *testing.T) {
	assert.False(t, New(nil, nil).v2CoordinatorParts, "off from the constructor")
	assert.False(t, modelMixtureSwitches.CoordinatorParts)
	assert.Contains(t, ReplaySwitchNames(), SwitchV2CoordinatorParts)
	t0 := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	for _, on := range []bool{false, true} {
		clk := clocktesting.NewFakePassiveClock(t0)
		a := tableOff(t, New(nil, nil).WithClock(clk).WithModelRefits(ModelRefitEvery, false))
		asked := emptyGateFits(v2FixesOff(t, a))
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchV2CoordinatorParts: on}))
		refitWithAFitInUse(t, a, clk, t0)
		require.NotEmpty(t, *asked)
		want := modelMixtureSwitches
		want.CoordinatorParts = on
		for _, sw := range *asked {
			assert.Equal(t, want, sw, "switch %v", on)
			assert.Equal(t, on, sw.Options(4).CoordinatorParts, "switch %v", on)
		}
	}
}
