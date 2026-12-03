package learnreplay

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// A decode variant that fitted no line still carries its own window's
// readings, under no pricing key: the decode fallback line is read from them
// (saturation.SwitchDecodeFallbackLine). Over the staircase's cycles, a
// decode with no line and readings in its window is seen, and every such
// variant names no pricing key.
func TestState_ADecodeWithNoLineCarriesItsWindow(t *testing.T) {
	last, early, err := StatesFrom(context.Background(), BytesSource(readGoldenRecording(t, "ttft-staircase-b-off")), Options{}, StateQuery{},
		func(n int) []int {
			var out []int
			for c := 2; c < n; c += 2 {
				out = append(out, c)
			}
			return out
		})
	require.NoError(t, err)
	seen := 0
	for _, st := range append([]*State{last}, mapValues(early)...) {
		for _, v := range st.Variants {
			if domain.CanonicalRole(v.Role) != domain.RoleDecode || !v.Line.IsZero() {
				continue
			}
			assert.Empty(t, v.PricingKey, "cycle %d: nothing was priced under a key", st.Cycle)
			if len(v.Readings.All) > 0 {
				seen++
			}
		}
	}
	assert.Positive(t, seen, "a decode with no line carries the readings of its window")
}

// mapValues is m's values, in no order.
func mapValues(m map[int]*State) []*State {
	out := make([]*State, 0, len(m))
	for _, s := range m {
		out = append(out, s)
	}
	return out
}
