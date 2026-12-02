package saturation

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// The sequence axis and the prefill share are planner-only: off from the
// constructor, so the controller never prices from them, and the analyzer
// takes them as replay switches.
func TestITLSequenceAxis_OffFromTheConstructor(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	fields := a.switchFields()
	for _, name := range []string{SwitchITLSequenceAxis, SwitchITLAggregatedPrefillShare} {
		require.Contains(t, fields, name)
		assert.False(t, *fields[name], "%s is planner-only: off from the constructor", name)
	}
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchITLSequenceAxis: true, SwitchITLAggregatedPrefillShare: true}))
}
