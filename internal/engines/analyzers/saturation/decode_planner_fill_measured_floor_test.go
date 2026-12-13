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

// measuredFloorCycle is a decode cycle with SwitchDecodeAtPlannerFill on, on
// a live P/D bucket's line and floor below the band, read by count as the
// planner reads it: 11.12 ms from 3.02 sequences a replica, the floor by
// count 7.92 ms + 0.52 ms a sequence, the line's own error 0.42 ms, and a
// mean TPOT objective of target at no headroom.
func measuredFloorCycle(t *testing.T, target time.Duration) *cycle {
	t.Helper()
	a := NewSaturationAnalyzer(capacity.NewStore())
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchDecodeAtPlannerFill: true}))
	cfg := tpotFillPolicy(target)
	cfg.ScaleUpThreshold = 1
	return &cycle{a: a, input: domain.AnalyzerInput{Namespace: "ns", ModelID: "m"},
		cfg: cfg, rolesByVariant: map[string]string{"v": domain.RoleDecode},
		itlModels:    map[string]itl.Model{"v": {A: 0.040283503032260616, B: 0.010258042447938914}},
		itlDistrust:  map[string]string{"v": ""},
		itlLineError: map[string]float64{"v": 0.00042357781513366045},
		itlTier:      map[string]string{"v": itl.TierPinnedB},
		fillBelowBand: map[string]whatif.BelowBand{"v": {Read: true, LeastITL: 0.011120676510009286,
			LeastSequences: 3.0238164017735345, MostSequences: 15.94523535092348,
			ByCount: itl.Model{A: 0.000524760800168587, B: 0.007919697670966166}}}}
}

// The controller prices a TPOT target within the line's error under the
// floor measured by count as the planner does, through the same
// whatif.RateForTPOT: between the floor's price and the price of the floor
// extended below the counts it saw at the error's far edge (10.70 ms),
// tighter targets pricing less, never held on the k1/k2 path. A target
// past the error, by the floor extended to no sequences (10.5 ms), is held
// there as before. The negative control is the parent, 8fdd01aab: every
// target in the error priced the floor's own capacity.
func TestDecodeAtPlannerFill_ATargetWithinTheFloorsErrorIsPricedBetween(t *testing.T) {
	rm := fillGateRowAt(0.2)
	price := func(us int) plannerFillPrice {
		t.Helper()
		return measuredFloorCycle(t, time.Duration(us)*time.Microsecond).decodePlannerPrice(rm, 1250, 500, deploymentParams())
	}
	floor := price(11130)
	require.Empty(t, floor.heldBy, "premise: the floor itself is priced")
	require.Positive(t, floor.capacity, "premise: the floor itself is priced")
	prev := floor
	for _, us := range []int{11000, 10850, 10700} {
		got := price(us)
		require.Empty(t, got.heldBy, "%d us: priced, not held on the k1/k2 path", us)
		assert.Less(t, got.capacity, prev.capacity, "%d us: under the looser target's price", us)
		prev = got
	}
	assert.Positive(t, prev.capacity, "10.70 ms: the extended floor's price")
	assert.NotEmpty(t, price(10500).heldBy, "10.5 ms is within the error of the floor at no sequences: held")
	assert.GreaterOrEqual(t, price(12000).capacity, floor.capacity, "12 ms clears the floor: at least the floor's price")
}
