package learnreplay

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
)

// The stream split is on for the planner and reaches the decode term the
// replay hands it; a recording with no streaming="false" series and no
// coordinator learns no mix, so nothing is priced apart on it.
func TestStateAt_TheStreamSplitSwitchReachesTheTerm(t *testing.T) {
	gz, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "cmd", "capacity-planner", "testdata", "staircase-q32", "warmup.jsonl.gz"))
	require.NoError(t, err)
	raw, err := gunzip(gz)
	require.NoError(t, err)
	assert.True(t, PlannerSwitches()[PackageSLO][slo.SwitchTTFTStreamSplit], "on for the planner")
	for _, on := range []bool{false, true} {
		opts := Options{Switches: map[string]map[string]bool{PackageSLO: {slo.SwitchTTFTStreamSplit: on}}}
		st, err := StateAt(context.Background(), raw, opts, StateQuery{})
		require.NoError(t, err)
		i := slices.IndexFunc(st.Variants, func(v VariantState) bool { return domain.CanonicalRole(v.Role) == domain.RoleDecode })
		require.GreaterOrEqual(t, i, 0)
		term := st.Variants[i].DecodeTTFT.Term
		assert.Equal(t, on, term.StreamSplit)
		assert.False(t, term.StreamMix.Set(), "no mix on a recording with neither series: %+v", term.StreamMix)
	}
}
