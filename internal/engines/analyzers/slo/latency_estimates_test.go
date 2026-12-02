package slo

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The latency estimates are off from the constructor, so the controller
// keeps refusing and holding on a figure its model refused, and a replay
// turns them on.
func TestLatencyEstimates_OffFromTheConstructor(t *testing.T) {
	a := New(nil, nil)
	assert.False(t, a.latencyEstimates, "off from the constructor")
	assert.Contains(t, ReplaySwitchNames(), SwitchLatencyEstimates)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchLatencyEstimates: true}))
	assert.True(t, a.latencyEstimates, "a replay turns them on")
}
