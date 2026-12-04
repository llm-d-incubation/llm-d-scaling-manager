package slo

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A step priced as the mixture of its minutes is planner-only: off from the
// constructor, and a replay sets it by name.
func TestTTFTStepMinuteMixture_OffFromTheConstructor(t *testing.T) {
	a := New(nil, nil)
	assert.False(t, a.ttftStepMinuteMixture)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTTFTStepMinuteMixture: true}))
	assert.True(t, a.ttftStepMinuteMixture)
}
