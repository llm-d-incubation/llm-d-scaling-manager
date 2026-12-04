package learnreplay

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
)

// slo.SwitchTTFTFallbackBand reaches the planner through the prefill state:
// on among the planner's switches, and set exactly as the replay's options
// say.
func TestStateAt_TheFallbackBandSwitchReachesThePrefillState(t *testing.T) {
	assert.True(t, PlannerSwitches()[PackageSLO][slo.SwitchTTFTFallbackBand], "on in the planner")
	gz, err := os.ReadFile(filepath.Join(goldenDir, ttftSaturatedFixture, RecordingName))
	require.NoError(t, err)
	raw, err := gunzip(gz)
	require.NoError(t, err)
	for _, on := range []bool{false, true} {
		opts := Options{Switches: map[string]map[string]bool{PackageSLO: {slo.SwitchTTFTFallbackBand: on}}}
		st, err := StateAt(context.Background(), raw, opts, StateQuery{Cycle: 0})
		require.NoError(t, err)
		require.Len(t, st.Prefill, 1)
		assert.Equal(t, on, st.Prefill[0].TTFTFallback)
	}
}
