package learnreplay

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/shape"
)

// alternatingShapes is one cycle of a decode variant whose traffic alternates
// between two shapes, as the MTP lab run's levels do: a long-prompt pod in the
// ITL band (2000 in, 2000 out, its long-window means still the short shape's
// lag), and a short-prompt pod below it (100 in, 1200 out).
func alternatingShapes() domain.AnalyzerInput {
	long := residentRow("dec", 0.4, 128)
	long.TotalKvCapacityTokens = 1_200_000
	long.AvgInputTokens, long.AvgOutputTokens = 611, 1417
	long.AvgInputTokensRecent, long.AvgOutputTokensRecent = 2000, 2000
	short := residentRow("dec", 0.05, 32)
	short.TotalKvCapacityTokens = 1_200_000
	short.AvgInputTokens, short.AvgOutputTokens = 100, 1200
	short.AvgInputTokensRecent, short.AvgOutputTokensRecent = 100, 1200
	return domain.AnalyzerInput{Config: &config.ScalingPolicy{},
		VariantStates:  []domain.VariantReplicaState{{VariantName: "dec", Role: domain.RoleDecode}},
		ReplicaMetrics: []domain.ReplicaMetrics{long, short}}
}

// The window's shape over every row, which the parent scales the reading by:
// its long-window means mix both shapes.
var mixedWindow = MeasuredShape{InputTokens: 351, OutputTokens: 1307, OutputDispersion: 1}

// With saturation.SwitchKVResidentOwnContext the reading's overhead is read
// against the context of the rows it was read on: the long-prompt pod holds
// 0.4 x 1.2M / 128 = 3750 tokens a request against its own 2000 + 2000/2, a
// factor of 1.25. The window's context (351 + 1307/2) would read 3.73, a factor
// no engine holds, and the parent priced every asked shape at it. Off, there is
// no Overhead, and the planner keeps the parent's price.
func TestResidentOf_TheOverheadIsReadOnItsOwnRows(t *testing.T) {
	samples := map[string][]residentSample{}
	for c := 1; c <= 4; c++ {
		noteResident(samples, alternatingShapes(), c)
	}
	require.Len(t, samples["dec"], 4)

	on := residentOf(samples["dec"], mixedWindow, true)
	require.True(t, on.Read())
	assert.InDelta(t, 3750, on.PerRequest, 1e-6, "the reading is the in-band pod's alone")
	assert.InDelta(t, 1.25, on.Overhead, 1e-9, "the factor against the rows' own context")
	window := on.PerRequest / shape.New(mixedWindow.InputTokens, mixedWindow.OutputTokens, 0).
		WithOutputDispersion(mixedWindow.OutputDispersion).KVreq
	assert.Greater(t, window, 3.5, "the window's context reads the factor the fix removes")

	off := residentOf(samples["dec"], mixedWindow, false)
	assert.Equal(t, 0.0, off.Overhead, "off: no factor, the parent's price")
	off.Overhead = on.Overhead
	assert.Equal(t, on, off, "the switch moves Overhead alone")
}

// A row of the reading with no lengths read leaves no factor: a context of
// some of the requests is not the reading's. Its sample still reads
// PerRequest, as the parent does.
func TestResidentOf_NoOverheadWhereARowReadNoLengths(t *testing.T) {
	in := alternatingShapes()
	unread := residentRow("dec", 0.5, 16)
	unread.TotalKvCapacityTokens = 1_200_000
	in.ReplicaMetrics = append(in.ReplicaMetrics, unread)
	samples := map[string][]residentSample{}
	for c := 1; c <= 4; c++ {
		noteResident(samples, in, c)
	}
	got := residentOf(samples["dec"], mixedWindow, true)
	require.True(t, got.Read())
	assert.Equal(t, 0.0, got.Overhead)
}

// The planner reads the factor from its own rows by default, and StateAt's
// replay turns it on unless the caller sets it; the controller's constructor
// keeps it off (TestPlannerSwitches_OffFromTheConstructor).
func TestPlannerSwitches_TheResidentContextIsItsRows(t *testing.T) {
	on, set := PlannerSwitches()[PackageSaturation][saturation.SwitchKVResidentOwnContext]
	assert.True(t, set, "PlannerSwitches names the resident context")
	assert.True(t, on, "the planner scales the reading by its own rows' context")
	assert.True(t, withPlannerSwitches(nil)[PackageSaturation][saturation.SwitchKVResidentOwnContext])
}
