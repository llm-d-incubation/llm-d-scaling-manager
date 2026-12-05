package slo

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// SwitchTTFTFallbackBelowFloor is off from the constructor, a replay
// switch, and reaches the fleet's fallback when set.
func TestTTFT_TheFallbackBelowFloorOffFromTheConstructor(t *testing.T) {
	assert.False(t, New(nil, nil).ttftFallbackBelowFloor)
	assert.Contains(t, ReplaySwitchNames(), SwitchTTFTFallbackBelowFloor)
	a := New(nil, nil)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTTFTFallbackBelowFloor: true}))
	assert.True(t, a.ttftFallbackBelowFloor)

	for _, on := range []bool{false, true} {
		in := fallbackInputs(true)
		in.fallbackBelowFloor = on
		fl, _ := ttftFleet(in, in.pods)
		require.NotNil(t, fl.Fallback)
		assert.Equal(t, on, fl.Fallback.BelowFloor)
	}
}

// SwitchAlwaysAnswer is off from the constructor, a replay switch the
// analyzer holds for its name: the planner alone reads it.
func TestAlwaysAnswer_OffFromTheConstructor(t *testing.T) {
	assert.False(t, New(nil, nil).alwaysAnswer)
	assert.Contains(t, ReplaySwitchNames(), SwitchAlwaysAnswer)
	a := New(nil, nil)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchAlwaysAnswer: true}))
	assert.True(t, a.alwaysAnswer)
}
