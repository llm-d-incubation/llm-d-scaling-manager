package learnreplay

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// At every cycle a decode variant's FallbackHold is the last fallback line
// its readings gave on a new reading: a cycle whose readings give a line
// and hold a reading newer than the held line's holds its own; any other
// keeps the one held before, never a later or an older one, and a cycle
// before any holds nothing.
func TestState_TheLastFallbackLineIsHeld(t *testing.T) {
	last, early, err := StatesFrom(context.Background(), BytesSource(readGoldenRecording(t, "ttft-staircase-b-off")), Options{}, StateQuery{},
		func(n int) []int {
			out := make([]int, 0, n)
			for c := 1; c < n; c++ {
				out = append(out, c)
			}
			return out
		})
	require.NoError(t, err)
	states := append(mapValues(early), last)
	slices.SortFunc(states, func(a, b *State) int { return a.Cycle - b.Cycle })
	held := map[string]FallbackHold{}
	gave, kept := 0, 0
	for _, st := range states {
		for _, v := range st.Variants {
			if domain.CanonicalRole(v.Role) != domain.RoleDecode {
				continue
			}
			floor := itl.Observation{K: v.BelowBandFill, ITLSec: v.BelowBandITL}
			prev, had := held[v.Variant]
			_, gives := itl.FallbackLine(floor, v.Readings.All)
			if gives && (!had || newestOf(v.Readings.All).After(newestOf(prev.Readings))) {
				assert.Equal(t, st.At, v.FallbackHold.At, "cycle %d holds its own line", st.Cycle)
				assert.Equal(t, v.Readings.All, v.FallbackHold.Readings, "cycle %d", st.Cycle)
				gave++
			} else {
				assert.Equal(t, prev.At, v.FallbackHold.At, "cycle %d keeps the line held before", st.Cycle)
				if had {
					kept++
				}
			}
			if !v.FallbackHold.IsZero() {
				_, ok := itl.FallbackLine(v.FallbackHold.Floor, v.FallbackHold.Readings)
				assert.True(t, ok, "cycle %d: what is held gives a line", st.Cycle)
				held[v.Variant] = v.FallbackHold
			}
		}
	}
	t.Logf("cycles holding their own line %d, keeping an earlier one %d", gave, kept)
	assert.Positive(t, gave, "premise: the staircase's decode readings give a fallback line")
}
