package learnreplay

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/fleet"
)

// The planner's measured D pools its cycles by fleet.OutputPool, the pool a
// backtest step's own D reads too (whatifapi's
// TestParity_TheStepsSpreadIsThePlannersPool): each cycle weighted by its
// share of the requests. The planner's pool leaves a cycle that read no
// E[O^2] out; the step's, its option, reads no D at all then.
func TestParity_TheMeasuredSpreadIsTheSharedPool(t *testing.T) {
	samples := []shapeSample{
		{cycle: 1, il: 1000, ol: 100, squared: 2e4, req: 6},
		{cycle: 2, il: 1000, ol: 300, squared: 1.5e5, req: 3},
		{cycle: 3, il: 1000, ol: 200, req: 1},
	}
	got := shapeOf(samples)
	cycles := []fleet.OutputCycle{{Weight: 0.6, Mean: 100, Squared: 2e4}, {Weight: 0.3, Mean: 300, Squared: 1.5e5},
		{Weight: 0.1, Mean: 200}}
	want, ok := fleet.OutputPool{}.Dispersion(cycles)
	require.True(t, ok)
	assert.Equal(t, want, got.OutputDispersion, "the shared pool, byte for byte")
	// The read cycles: E[O] (60+90)/0.9, E[O^2] (12000+45000)/0.9.
	assert.InDelta(t, (57000/0.9)/((150/0.9)*(150/0.9)), got.OutputDispersion, 1e-12)
	_, ok = fleet.OutputPool{EveryCycleRead: true}.Dispersion(cycles)
	assert.False(t, ok, "the step's option: one unread cycle, no D")

	assert.Zero(t, shapeOf(samples[2:]).OutputDispersion, "no cycle read E[O^2]")
}
