package learnreplay

import (
	"context"
	"reflect"
	"testing"

	gocmp "github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assertSameState holds two states equal field for field, a NaN equal to a
// NaN: a limit not seen holds NaN (whatif.NotSeen), as the shared knee's
// flow-control row's onset does, and reflect.DeepEqual never finds a NaN
// equal to itself, so assert.Equal fails on two identical states with an
// empty diff.
func assertSameState(t *testing.T, want, got any, msgAndArgs ...any) {
	t.Helper()
	d := gocmp.Diff(want, got, cmpopts.EquateNaNs(), gocmp.Exporter(func(reflect.Type) bool { return true }))
	assert.Empty(t, d, msgAndArgs...)
}

// The states StatesFrom reads at earlier cycles, in its one replay, are the
// states StateFrom reads at each of them, field for field: a self-check
// fits on them as the planner would on a recording cut there.
func TestStatesFromEqualsStateAtEachCycle(t *testing.T) {
	for _, fixture := range []string{"ttft-staircase-b-on", "ols-sweep", "pd-restart"} {
		t.Run(fixture, func(t *testing.T) {
			rec := readGoldenRecording(t, fixture)
			src := BytesSource(rec)
			whole, err := StateFrom(context.Background(), src, Options{}, StateQuery{})
			require.NoError(t, err)
			also := []int{whole.Cycles / 2, whole.Cycles * 3 / 4, 0, whole.Cycles + 5}
			last, early, err := StatesFrom(context.Background(), src, Options{}, StateQuery{}, func(c int) []int {
				assert.Equal(t, whole.Cycles, c, "the cycle answered at")
				return also
			})
			require.NoError(t, err)
			assertSameState(t, whole, last, "the last state")
			require.Len(t, early, 2, "the cycles before the last, once each")
			for _, c := range also[:2] {
				want, err := StateFrom(context.Background(), src, Options{}, StateQuery{Cycle: c})
				require.NoError(t, err)
				assertSameState(t, want, early[c], "cycle %d", c)
			}
		})
	}
}
