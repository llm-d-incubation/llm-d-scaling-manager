package allocation

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// growingPrefillRequest is the client day's 10:49 cycle in miniature: prefill
// at 5 asks for one more replica, while decode at 11 has spare for 7, each
// replica priced at 10,000 tokens. roleWise is the request's
// RoleWiseScaleDown (saturation.SwitchRoleWiseScaleDown).
func growingPrefillRequest(roleWise bool) ModelScalingRequest {
	return growingPrefillRequestOn(roleWise, "H200")
}

// growingPrefillRequestOn is growingPrefillRequest with prefill on
// accelerator prefillAccel.
func growingPrefillRequestOn(roleWise bool, prefillAccel string) ModelScalingRequest {
	return growingPrefillRequestAt(roleWise, prefillAccel, 11, 7)
}

// growingPrefillRequestAt is growingPrefillRequestOn with decode at
// decodeReplicas and spare for decodeSpare of them.
func growingPrefillRequestAt(roleWise bool, prefillAccel string, decodeReplicas, decodeSpare int) ModelScalingRequest {
	spare := float64(decodeSpare) * 10000
	r := &satEntryFixture{
		ModelID:          "m",
		Namespace:        "ns",
		RequiredCapacity: 10000,
		SpareCapacity:    spare,
		VariantCapacities: []vcFixture{
			{VariantName: "prefill", Role: domain.RolePrefill, AcceleratorName: prefillAccel, Cost: 8, ReplicaCount: 5, PerReplicaCapacity: 10000},
			{VariantName: "decode", Role: domain.RoleDecode, AcceleratorName: "H200", Cost: 1, ReplicaCount: decodeReplicas, PerReplicaCapacity: 10000},
		},
		RoleCapacities: map[string]domain.RoleCapacity{
			domain.RolePrefill: {Role: domain.RolePrefill, RequiredCapacity: 10000},
			domain.RoleDecode:  {Role: domain.RoleDecode, SpareCapacity: spare},
		},
	}
	return withSatEntry(r, ModelScalingRequest{
		ModelID: "m", Namespace: "ns", Disaggregated: true, RoleWiseScaleDown: roleWise,
		VariantStates: []domain.VariantReplicaState{
			{VariantName: "prefill", Role: domain.RolePrefill, AcceleratorName: prefillAccel, CurrentReplicas: 5, GPUsPerReplica: 1},
			{VariantName: "decode", Role: domain.RoleDecode, AcceleratorName: "H200", CurrentReplicas: decodeReplicas, GPUsPerReplica: 1},
		},
	})
}

// unbounded is req with the shed bound off: the whole spare in one cycle.
func unbounded(req ModelScalingRequest) ModelScalingRequest {
	req.RoleWiseShedFraction = 1
	return req
}

// With RoleWiseScaleDown, decode releases its spare in the cycle prefill
// grows, half of it a cycle: prefill 5 -> 6, decode 11 -> 7, the
// ceil(7 / 2) = 4 of the 7 replicas its spare pays for.
func TestRoleWiseScaleDown_DecodeReleasesWhilePrefillGrows(t *testing.T) {
	dm := decisionMap(NewCostAwareOptimizer().Optimize(context.Background(),
		[]ModelScalingRequest{growingPrefillRequest(true)}, nil))
	require.Contains(t, dm, "prefill")
	require.Contains(t, dm, "decode")
	assert.Equal(t, 6, dm["prefill"].TargetReplicas, "the paired scale-up is placed")
	assert.Equal(t, 7, dm["decode"].TargetReplicas, "decode sheds ceil(7 / 2) of the 7 replicas its spare pays for")
	assert.Equal(t, domain.ActionScaleDown, dm["decode"].Action)
}

// The negative control for the bound: unbounded (a shed fraction of 1),
// decode sheds its whole spare in one cycle, 11 -> 4.
func TestRoleWiseScaleDown_UnboundedShedsTheWholeSpare(t *testing.T) {
	dm := decisionMap(NewCostAwareOptimizer().Optimize(context.Background(),
		[]ModelScalingRequest{unbounded(growingPrefillRequest(true))}, nil))
	assert.Equal(t, 6, dm["prefill"].TargetReplicas)
	assert.Equal(t, 4, dm["decode"].TargetReplicas, "unbounded, the whole spare goes at once")
}

// The bound is ceil(spare x fraction), at least 1 and at most the spare.
func TestRoleWiseShedLimit(t *testing.T) {
	for _, c := range []struct {
		spare    int
		fraction float64
		want     int
	}{
		{0, 0.5, 0}, {1, 0.5, 1}, {2, 0.5, 1}, {3, 0.5, 2}, {7, 0.5, 4}, {7, 1, 7},
		{7, 0.01, 1}, {7, 0, 4}, {7, -1, 4}, {7, 2, 4},
	} {
		assert.Equal(t, c.want, roleWiseShedLimit(c.spare, c.fraction), "spare %d, fraction %v", c.spare, c.fraction)
	}
}

// Cycle after cycle, the bounded shed converges on the replicas the demand
// needs (4), halving what is left of the spare each cycle: 11 -> 7 -> 5 ->
// 4, then holds. Each cycle's decode starts where the last one's ended, its
// spare what is left. With a floor of 6 it converges on the floor: 11 -> 8
// -> 7 -> 6, the spare it sheds the part above the floor.
func TestRoleWiseScaleDown_RepeatedCyclesConverge(t *testing.T) {
	floor := 6
	for _, c := range []struct {
		name  string
		floor *int
		want  []int
	}{
		{"no floor", nil, []int{7, 5, 4, 4}},
		{"floor 6", &floor, []int{8, 7, 6, 6}},
	} {
		for name, opt := range map[string]ScalingOptimizer{"cost-aware": NewCostAwareOptimizer(), "greedy": NewGreedyByScoreOptimizer()} {
			decode, got := 11, make([]int, 0, len(c.want))
			for range c.want {
				req := growingPrefillRequestAt(true, "H200", decode, decode-4)
				req.VariantStates[1].MinReplicas = c.floor
				constraints := []*ResourceConstraints{{Pools: map[string]ResourcePool{"H200": {Limit: 64}}}}
				dm := decisionMap(opt.Optimize(context.Background(), []ModelScalingRequest{req}, constraints))
				decode = dm["decode"].TargetReplicas
				got = append(got, decode)
			}
			assert.Equal(t, c.want, got, "%s, %s", c.name, name)
		}
	}
}

// The negative control: off, as shipped, a growing prefill holds every decode
// replica (anyRoleNeedsScaleUp sends the model down the scale-up path alone).
func TestRoleWiseScaleDown_OffTheCouplingHoldsDecode(t *testing.T) {
	dm := decisionMap(NewCostAwareOptimizer().Optimize(context.Background(),
		[]ModelScalingRequest{growingPrefillRequest(false)}, nil))
	assert.Equal(t, 6, dm["prefill"].TargetReplicas)
	assert.Equal(t, 11, dm["decode"].TargetReplicas, "off, decode's spare is not released while prefill grows")
	assert.Equal(t, domain.ActionNoChange, dm["decode"].Action)
}

// With no role growing, the model's scale-down is the shipped one, which the
// bound does not touch: decode sheds its whole spare, on or off.
func TestRoleWiseScaleDown_NoRoleGrowingIsUnbounded(t *testing.T) {
	for _, on := range []bool{true, false} {
		req := growingPrefillRequest(on)
		pc := req.CompositeSignal.RoleCapacities[domain.RolePrefill]
		pc.RequiredCapacity = 0
		req.CompositeSignal.RoleCapacities[domain.RolePrefill] = pc
		req.CompositeSignal.RequiredCapacity = 0
		dm := decisionMap(NewCostAwareOptimizer().Optimize(context.Background(), []ModelScalingRequest{req}, nil))
		assert.Equal(t, 5, dm["prefill"].TargetReplicas, "on=%v", on)
		assert.Equal(t, 4, dm["decode"].TargetReplicas, "on=%v: the shipped scale-down sheds the whole spare", on)
	}
}

// A role that grows is never shed in the same cycle, whatever spare it
// reports, and a role with no spare is not touched: the switch changes only
// which cycles a role's own scale-down runs in.
func TestRoleWiseScaleDown_AGrowingRoleIsNotShed(t *testing.T) {
	req := growingPrefillRequest(true)
	rc := req.CompositeSignal.RoleCapacities[domain.RolePrefill]
	rc.SpareCapacity = 30000
	req.CompositeSignal.RoleCapacities[domain.RolePrefill] = rc
	dc := req.CompositeSignal.RoleCapacities[domain.RoleDecode]
	dc.SpareCapacity = 0
	req.CompositeSignal.RoleCapacities[domain.RoleDecode] = dc
	dm := decisionMap(NewCostAwareOptimizer().Optimize(context.Background(), []ModelScalingRequest{req}, nil))
	assert.Equal(t, 6, dm["prefill"].TargetReplicas, "grown, not shed")
	assert.Equal(t, 11, dm["decode"].TargetReplicas, "no spare, nothing shed")
}

// The GPU-limited optimizer takes the same rule: decode releases half its
// spare once the fair share has placed prefill's replica, all of it
// unbounded; off, it holds.
func TestRoleWiseScaleDown_TheGreedyOptimizerToo(t *testing.T) {
	run := func(req ModelScalingRequest) map[string]domain.VariantDecision {
		constraints := []*ResourceConstraints{{Pools: map[string]ResourcePool{"H200": {Limit: 64}}}}
		return decisionMap(NewGreedyByScoreOptimizer().Optimize(context.Background(),
			[]ModelScalingRequest{req}, constraints))
	}
	on, all, off := run(growingPrefillRequest(true)), run(unbounded(growingPrefillRequest(true))), run(growingPrefillRequest(false))
	assert.Equal(t, 6, on["prefill"].TargetReplicas)
	assert.Equal(t, 7, on["decode"].TargetReplicas)
	assert.Equal(t, 4, all["decode"].TargetReplicas)
	assert.Equal(t, 6, off["prefill"].TargetReplicas)
	assert.Equal(t, 11, off["decode"].TargetReplicas)
}

// The shed keeps the role's minReplicas floor, as the scale-down it reuses
// does: decode at a floor of 6 stops there, not at the 4 its spare pays for,
// unbounded; bounded, it sheds ceil(5 / 2) of the 5 above the floor.
func TestRoleWiseScaleDown_KeepsTheFloor(t *testing.T) {
	floor := 6
	for name, opt := range map[string]ScalingOptimizer{"cost-aware": NewCostAwareOptimizer(), "greedy": NewGreedyByScoreOptimizer()} {
		for _, c := range []struct {
			fraction float64
			want     int
		}{{1, 6}, {0, 8}} {
			req := growingPrefillRequest(true)
			req.RoleWiseShedFraction = c.fraction
			req.VariantStates[1].MinReplicas = &floor
			constraints := []*ResourceConstraints{{Pools: map[string]ResourcePool{"H200": {Limit: 64}}}}
			dm := decisionMap(opt.Optimize(context.Background(), []ModelScalingRequest{req}, constraints))
			assert.Equal(t, 6, dm["prefill"].TargetReplicas, name)
			assert.Equal(t, c.want, dm["decode"].TargetReplicas, "%s, fraction %v: the floor holds", name, c.fraction)
		}
	}
}

// Both roles asking for replicas: neither is shed, whatever spare either
// reports, and both grow.
func TestRoleWiseScaleDown_BothGrowingNothingShed(t *testing.T) {
	req := growingPrefillRequest(true)
	dc := req.CompositeSignal.RoleCapacities[domain.RoleDecode]
	dc.RequiredCapacity = 10000
	req.CompositeSignal.RoleCapacities[domain.RoleDecode] = dc
	dm := decisionMap(NewCostAwareOptimizer().Optimize(context.Background(), []ModelScalingRequest{req}, nil))
	assert.Equal(t, 6, dm["prefill"].TargetReplicas)
	assert.Equal(t, 12, dm["decode"].TargetReplicas, "decode grows, not shed")
}

// The GPU budget cuts prefill short (no GPU free on its accelerator): it
// asked to grow, so it is neither shed nor grown, while decode, which asked
// for nothing, still sheds half its spare, and only prefill is marked
// GPU-limited.
func TestRoleWiseScaleDown_GreedyScarcity(t *testing.T) {
	req := growingPrefillRequestOn(true, "B200")
	constraints := []*ResourceConstraints{{Pools: map[string]ResourcePool{
		"H200": {Limit: 64}, "B200": {Limit: 5, Used: 5}}}}
	dm := decisionMap(NewGreedyByScoreOptimizer().Optimize(context.Background(), []ModelScalingRequest{req}, constraints))
	require.Contains(t, dm, "prefill")
	assert.Equal(t, 5, dm["prefill"].TargetReplicas, "no GPU: prefill holds")
	assert.True(t, dm["prefill"].WasLimited, "prefill is the role the budget held")
	assert.Equal(t, 7, dm["decode"].TargetReplicas, "decode sheds half its spare")
	assert.False(t, dm["decode"].WasLimited)
}
