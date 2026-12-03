package saturation

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// fillOK is plannerFill's answer with ok for no refusal.
func fillOK(fill, scale float64, refused whatif.Reason) (float64, float64, bool) {
	return fill, scale, refused == ""
}

// nearFloorCycle is a decode cycle on the production fleet's line, 14.8 ms
// + 7.9 ms x k, read below the band to its intercept, a mean TPOT objective
// of 15 ms and no headroom, the line's own error against its readings
// lineError seconds.
func nearFloorCycle(t *testing.T, lineError float64) *cycle {
	t.Helper()
	a := NewSaturationAnalyzer(capacity.NewStore())
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchDecodeAtPlannerFill: true}))
	cfg := tpotFillPolicy(15 * time.Millisecond)
	cfg.ScaleUpThreshold = 1
	return &cycle{a: a, input: domain.AnalyzerInput{Namespace: "ns", ModelID: "m"},
		cfg: cfg, rolesByVariant: map[string]string{"v": domain.RoleDecode},
		itlModels: map[string]itl.Model{"v": {A: 0.0079, B: 0.0148}}, itlDistrust: map[string]string{"v": ""},
		itlLineError: map[string]float64{"v": lineError},
		// Read below the band down to its floor, as the controller reads a
		// pinned line with a measured intercept (noteDecodeBelowBand).
		itlTier:       map[string]string{"v": itl.TierPinnedB},
		fillBelowBand: map[string]whatif.BelowBand{"v": {Read: true, LeastITL: 0.0145}}}
}

// A TPOT target the line's floor clears by less than the line's own error is
// refused (whatif.TargetNearFloor), and the replica stays on the k1/k2 path
// with its decision line saying why: inverted there, a nearly flat line
// priced a production decode replica at a small share of the KV it holds
// and asked 86-93 replicas where 11 met the target.
func TestDecodeAtPlannerFill_RefusesATargetWithinTheLinesErrorOfItsFloor(t *testing.T) {
	rm := fillGateRowAt(0.2)
	// Premise, and what the fill did before: with no error read, 15 ms is
	// 0.2 ms over the floor, met at a fill of 0.025.
	unread := nearFloorCycle(t, 0).decodePlannerPrice(rm, 1250, 500, deploymentParams())
	require.Empty(t, unread.heldBy)
	require.Positive(t, unread.capacity)
	assert.Less(t, float64(unread.capacity), 0.05*376_480, "premise: the flat line prices the replica at a few percent of its KV")

	// The line reads its readings within 1.2 ms: 0.2 ms over the floor is
	// inside it.
	got := nearFloorCycle(t, 0.0012).decodePlannerPrice(rm, 1250, 500, deploymentParams())
	assert.Zero(t, got.capacity, "the fill does not price the replica: the k1/k2 path stands")
	assert.Equal(t, boundTargetNearFloor, got.heldBy, "and its decision line names why")
}

// A target clear of the floor by more than the line's error is priced as
// before, whatever the error.
func TestDecodeAtPlannerFill_PricesATargetClearOfTheLinesError(t *testing.T) {
	c := nearFloorCycle(t, 0.0012)
	c.cfg = tpotFillPolicy(20 * time.Millisecond)
	c.cfg.ScaleUpThreshold = 1
	got := c.decodePlannerPrice(fillGateRowAt(0.2), 1250, 500, deploymentParams())
	assert.Empty(t, got.heldBy)
	assert.Positive(t, got.capacity, "20 ms clears the 14.8 ms floor by 5.2 ms, over the 1.2 ms error")
}
