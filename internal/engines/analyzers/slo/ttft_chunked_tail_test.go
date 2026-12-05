package slo

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The prompt body at the step budget is planner-only: off from the
// constructor, and a replay sets it by name.
func TestTTFTChunkedTailPS_OffFromTheConstructor(t *testing.T) {
	a := New(nil, nil)
	assert.False(t, a.ttftChunkedTailPS)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTTFTChunkedTailPS: true}))
	assert.True(t, a.ttftChunkedTailPS)
}
