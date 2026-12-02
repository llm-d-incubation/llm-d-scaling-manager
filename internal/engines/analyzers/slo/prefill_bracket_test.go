package slo

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The prefill count bracket is off from the constructor, and a replay can
// turn it on.
func TestPrefillCountBracket_OffFromTheConstructor(t *testing.T) {
	a := New(nil, nil)
	assert.False(t, a.prefillCountBracket, "off from the constructor")
	assert.Contains(t, ReplaySwitchNames(), SwitchPrefillCountBracket)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchPrefillCountBracket: true}))
	assert.True(t, a.prefillCountBracket, "a replay turns it on")
}
