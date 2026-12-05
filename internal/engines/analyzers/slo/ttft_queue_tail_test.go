package slo

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The measured prompt sizes' queue is planner-only: off from the
// constructor, and a replay sets it by name.
func TestTTFTPrefillQueueTail_OffFromTheConstructor(t *testing.T) {
	a := New(nil, nil)
	assert.False(t, a.ttftPrefillQueueTail)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTTFTPrefillQueueTail: true}))
	assert.True(t, a.ttftPrefillQueueTail)
}

// The prefill side's v3 parts are planner-only: off from the constructor,
// and a replay sets them by name.
func TestTTFTPrefillV3_OffFromTheConstructor(t *testing.T) {
	a := New(nil, nil)
	assert.False(t, a.ttftPrefillV3)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTTFTPrefillV3: true}))
	assert.True(t, a.ttftPrefillV3)
}
