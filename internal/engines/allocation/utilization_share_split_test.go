package allocation

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The split claim of a growing queue (domain.AnalyzerResult.RoleSplitDemand,
// scarcitySplit): read only where the group's needs exceed its budget.

// splitGroup is run 10's arm 3, phase 3, in a budget of budget 1-GPU
// replicas: X and Y at the same arrival rate, about 3 replicas' worth each
// (P 1000). X holds 2 and its router pinned a growing queue on one pod: the
// floor charged it in full, 15.2 replicas, where the drain price with each
// engine queue capped read 4.1. Y holds 4 and has no queue, 3.3. With split
// false X publishes no split claim, as with the analyzer's switch off.
func splitGroup(t *testing.T, budget int, split bool) ShareGroup {
	t.Helper()
	return splitGroupOf(t, budget, 1, split)
}

// splitGroupOf is splitGroup on replicas of gpus GPUs each, budget in GPUs:
// every demand, and so every need, is gpus times splitGroup's, and a GPU
// serves what one of splitGroup's does.
func splitGroupOf(t *testing.T, budget, gpus int, split bool) ShareGroup {
	t.Helper()
	g := float64(gpus)
	x := shareReqOf("X", 15_200*g, 2, gpus)
	if split {
		x.CompositeSignal.Result.RoleSplitDemand = map[string]float64{domain.RoleBoth: 4_100 * g}
	}
	y := shareReqOf("Y", 3_300*g, 4, gpus)
	groups := BuildShareGroups([]ModelScalingRequest{x, y},
		[]*ResourceConstraints{{Pools: map[string]ResourcePool{"A100": {Limit: budget, Used: 6 * gpus}}}},
		ShareGroupOptions{ClusterIsQuota: true})
	require.Len(t, groups, 1)
	require.Len(t, groups[0].Roles, 2)
	return groups[0]
}

// shareReqOf is shareReq on replicas of gpus GPUs, each serving 1000 per GPU.
func shareReqOf(id string, demand float64, current, gpus int) ModelScalingRequest {
	v := id + "-v"
	req := withSatEntry(&satEntryFixture{
		ModelID:     id,
		Namespace:   "ns",
		TotalDemand: demand,
		VariantCapacities: []vcFixture{
			{VariantName: v, AcceleratorName: "A100", Cost: 5, ReplicaCount: current, PerReplicaCapacity: 1000 * float64(gpus)},
		},
	}, ModelScalingRequest{
		ModelID:   id,
		Namespace: "ns",
		VariantStates: []domain.VariantReplicaState{
			{VariantName: v, CurrentReplicas: current, GPUsPerReplica: gpus, MinReplicas: ptrInt(1)},
		},
	})
	req.CompositeSignal.ScaleUpThreshold = 0.8
	return req
}

// pdSplitGroup is a P/D model beside splitGroupOf's Y on 8-GPU replicas, in
// a budget of budget GPUs. Its prefill holds one replica and needs one (8
// GPUs). Its decode holds two and its router pinned a growing queue on one
// pod: charged in full, 19 replicas (152 GPUs); its split claim, the queues
// capped, 5.1 (41 GPUs). Only decode carries a claim, and only with split.
// Y holds four and needs 33 GPUs.
func pdSplitGroup(t *testing.T, budget int, split bool) ShareGroup {
	t.Helper()
	const prefill, decode = 6_400.0, 121_600.0
	pd := withSatEntry(&satEntryFixture{
		ModelID:     "PD",
		Namespace:   "ns",
		TotalDemand: prefill + decode,
		RoleDemand:  map[string]float64{domain.RolePrefill: prefill, domain.RoleDecode: decode},
		VariantCapacities: []vcFixture{
			{VariantName: "pd-p", AcceleratorName: "A100", Role: domain.RolePrefill, Cost: 5, ReplicaCount: 1, PerReplicaCapacity: 8000},
			{VariantName: "pd-d", AcceleratorName: "A100", Role: domain.RoleDecode, Cost: 5, ReplicaCount: 2, PerReplicaCapacity: 8000},
		},
		RoleCapacities: map[string]domain.RoleCapacity{
			domain.RolePrefill: {Role: domain.RolePrefill, TotalDemand: prefill},
			domain.RoleDecode:  {Role: domain.RoleDecode, TotalDemand: decode},
		},
	}, ModelScalingRequest{
		ModelID:       "PD",
		Namespace:     "ns",
		Disaggregated: true,
		VariantStates: []domain.VariantReplicaState{
			{VariantName: "pd-p", CurrentReplicas: 1, GPUsPerReplica: 8, Role: domain.RolePrefill, MinReplicas: ptrInt(1)},
			{VariantName: "pd-d", CurrentReplicas: 2, GPUsPerReplica: 8, Role: domain.RoleDecode, MinReplicas: ptrInt(1)},
		},
	})
	pd.CompositeSignal.ScaleUpThreshold = 0.8
	if split {
		pd.CompositeSignal.Result.RoleSplitDemand = map[string]float64{domain.RoleDecode: 32_800}
	}
	groups := BuildShareGroups([]ModelScalingRequest{pd, shareReqOf("Y", 3_300*8, 4, 8)},
		[]*ResourceConstraints{{Pools: map[string]ResourcePool{"A100": {Limit: budget, Used: 56}}}},
		ShareGroupOptions{ClusterIsQuota: true})
	require.Len(t, groups, 1)
	require.Len(t, groups[0].Roles, 3)
	return groups[0]
}

// roleKey is the key of model m's role in g.
func roleKey(t *testing.T, g ShareGroup, m, role string) string {
	t.Helper()
	for _, r := range g.Roles {
		if o := g.Origins[r.Key]; o.ModelID == m && o.Role == role {
			return r.Key
		}
	}
	t.Fatalf("no %s role of %s in %+v", role, m, g.Roles)
	return ""
}

// needOf is the Need of the role of model m in g.
func needOf(t *testing.T, g ShareGroup, m string) float64 {
	t.Helper()
	for _, r := range g.Roles {
		if g.Origins[r.Key].ModelID == m {
			return r.Need
		}
	}
	t.Fatalf("no role of %s in %+v", m, g.Roles)
	return 0
}

// targetOf is model m's whole-GPU target when g's budget is split.
func targetOf(t *testing.T, g ShareGroup, m string) int {
	t.Helper()
	targets := IntegerShareTargets(g.Roles, g.Budget)
	for k, n := range targets {
		if g.Origins[k].ModelID == m {
			return n
		}
	}
	t.Fatalf("no target of %s in %v", m, targets)
	return 0
}

// Under scarcity the split follows what each model's pods can drain, not the
// queue a router pinned. Six GPUs for two models at the same arrival rate:
// the lambda-proportional split is 3 and 3. On the full charge X needed 19
// GPUs to Y's 4.1 and took 5 of the 6; on its split claim, 5.1 to 4.1, it
// takes no more than one GPU over its arrival share.
func TestShareSplit_UnderScarcityFollowsTheArrivalsNotTheQueue(t *testing.T) {
	const arrivalShare = 3
	g := splitGroup(t, 6, true)
	assert.InDelta(t, 4_100/0.8/1000, needOf(t, g, "X"), 1e-9, "X is sized on its split claim")
	assert.InDelta(t, 3_300/0.8/1000, needOf(t, g, "Y"), 1e-9, "Y, with no split claim, is as it was")
	x, y := targetOf(t, g, "X"), targetOf(t, g, "Y")
	t.Logf("split claim: X %d, Y %d of %d", x, y, g.Budget)
	assert.LessOrEqual(t, x-arrivalShare, 1, "X within one replica of its arrival share")
	assert.GreaterOrEqual(t, y, arrivalShare-1, "Y within one replica of its arrival share")

	// Negative control: the full charge gives X most of the budget.
	g = splitGroup(t, 6, false)
	x, y = targetOf(t, g, "X"), targetOf(t, g, "Y")
	t.Logf("full charge: X %d, Y %d of %d", x, y, g.Budget)
	assert.Greater(t, x-arrivalShare, 1, "the control: the queued model takes more than one replica over its share")
}

// Inside the budget the full need stands: a growing queue is still ordered in
// full while there is room for it, and the group is as it is with no split
// claim at all.
func TestShareSplit_InsideTheBudgetTheFullNeedStands(t *testing.T) {
	on, off := splitGroup(t, 30, true), splitGroup(t, 30, false)
	assert.InDelta(t, 15_200/0.8/1000, needOf(t, on, "X"), 1e-9, "X keeps its full need")
	assert.Equal(t, off.Roles, on.Roles, "the roles are as with no split claim")
	assert.Equal(t, off.Budget, on.Budget)
	assert.Equal(t, IntegerShareTargets(off.Roles, off.Budget), IntegerShareTargets(on.Roles, on.Budget))
}

// A held role keeps what it holds and has no split claim: it is sized on its
// demand before the hold, as before.
func TestShareSplit_AHeldRoleHasNone(t *testing.T) {
	x := shareReq("X", "ns", 15_200, 2)
	x.CompositeSignal.Result.RoleSplitDemand = map[string]float64{domain.RoleBoth: 4_100}
	x.CompositeSignal.Result.RoleDemand = map[string]float64{domain.RoleBoth: 15_200}
	x.CompositeSignal.Result.HeldRoleDemand = map[string]float64{domain.RoleBoth: 15_200}
	groups := BuildShareGroups([]ModelScalingRequest{x, shareReq("Y", "ns", 3_300, 4)},
		[]*ResourceConstraints{{Pools: map[string]ResourcePool{"A100": {Limit: 6, Used: 6}}}},
		ShareGroupOptions{ClusterIsQuota: true})
	require.Len(t, groups, 1)
	assert.InDelta(t, 15_200/0.8/1000, needOf(t, groups[0], "X"), 1e-9)
}

// A split claim that is not under the demand, or not a finite number, is no
// claim.
func TestShareSplit_AClaimNotUnderTheDemandIsIgnored(t *testing.T) {
	for _, s := range []float64{15_200, 20_000, math.NaN(), math.Inf(-1)} {
		x := shareReq("X", "ns", 15_200, 2)
		x.CompositeSignal.Result.RoleSplitDemand = map[string]float64{domain.RoleBoth: s}
		groups := BuildShareGroups([]ModelScalingRequest{x, shareReq("Y", "ns", 3_300, 4)},
			[]*ResourceConstraints{{Pools: map[string]ResourcePool{"A100": {Limit: 6, Used: 6}}}},
			ShareGroupOptions{ClusterIsQuota: true})
		require.Len(t, groups, 1)
		assert.InDelta(t, 15_200/0.8/1000, needOf(t, groups[0], "X"), 1e-9, "split claim %v", s)
	}
}

// The scarcity test on whole nodes: splitGroup at 8 GPUs a replica, six
// nodes of budget. On, the split is X 3 nodes and Y 3, at their arrival
// shares; on the full charge X took 5 of the 6.
func TestShareSplit_WholeNodeUnderScarcityFollowsTheArrivals(t *testing.T) {
	const node, arrivalShare = 8, 3 * 8
	g := splitGroupOf(t, 48, node, true)
	x, y := targetOf(t, g, "X"), targetOf(t, g, "Y")
	t.Logf("split claim: X %d, Y %d of %d GPUs", x, y, g.Budget)
	assert.LessOrEqual(t, x-arrivalShare, 0, "X at most its arrival share")
	assert.GreaterOrEqual(t, y, arrivalShare, "Y at least its arrival share")

	// Negative control: the full charge gives X most of the nodes.
	g = splitGroupOf(t, 48, node, false)
	x, y = targetOf(t, g, "X"), targetOf(t, g, "Y")
	t.Logf("full charge: X %d, Y %d of %d GPUs", x, y, g.Budget)
	assert.Greater(t, x-arrivalShare, node, "the control: the queued model takes more than one node over its share")
}

// A P/D model where only decode carries a claim, on 8-GPU replicas, through
// shareRolesForRequest. Under scarcity (eight nodes against 193 GPUs of full
// need) decode is sized on its claim, 41 GPUs, and Y wins the node the
// queue took; prefill, with no claim, keeps its need. Inside the budget
// decode keeps its full need.
func TestShareSplit_PDOnlyDecodeCarriesAClaim(t *testing.T) {
	on, off := pdSplitGroup(t, 64, true), pdSplitGroup(t, 64, false)
	need := func(g ShareGroup, m, role string) float64 {
		k := roleKey(t, g, m, role)
		for _, r := range g.Roles {
			if r.Key == k {
				return r.Need
			}
		}
		return 0
	}
	assert.InDelta(t, 41, need(on, "PD", domain.RoleDecode), 1e-9, "decode on its claim")
	assert.InDelta(t, 152, need(off, "PD", domain.RoleDecode), 1e-9, "decode on its full charge")
	assert.InDelta(t, 8, need(on, "PD", domain.RolePrefill), 1e-9, "prefill has no claim")
	assert.InDelta(t, 8, need(off, "PD", domain.RolePrefill), 1e-9)
	assert.InDelta(t, 33, need(on, "Y", domain.RoleBoth), 1e-9)

	tOn, tOff := IntegerShareTargets(on.Roles, on.Budget), IntegerShareTargets(off.Roles, off.Budget)
	yOn, yOff := tOn[roleKey(t, on, "Y", domain.RoleBoth)], tOff[roleKey(t, off, "Y", domain.RoleBoth)]
	t.Logf("targets on %v, off %v", tOn, tOff)
	assert.Greater(t, yOn, yOff, "Y wins a node from the pinned decode queue")
	assert.Equal(t, tOn[roleKey(t, on, "PD", domain.RolePrefill)], tOff[roleKey(t, off, "PD", domain.RolePrefill)],
		"prefill's target does not move")

	roomy := pdSplitGroup(t, 200, true)
	assert.InDelta(t, 152, need(roomy, "PD", domain.RoleDecode), 1e-9, "inside the budget the full need stands")
}

// nodeGroup is splitGroupOf's X alone, or X and Y, on 8-GPU replicas, none
// held and none required (minReplicas 0), in a budget of budget GPUs, so a
// budget below one node places nothing. X's router pinned a growing queue:
// charged in full, 152 GPUs; its split claim 41. Y has no queue and needs
// 33.
func nodeGroup(t *testing.T, budget, models int, split bool) ShareGroup {
	t.Helper()
	const gpus = 8
	req := func(id string, demand float64) ModelScalingRequest {
		r := shareReqOf(id, demand, 0, gpus)
		r.VariantStates[0].MinReplicas = ptrInt(0)
		return r
	}
	x := req("X", 15_200*gpus)
	if split {
		x.CompositeSignal.Result.RoleSplitDemand = map[string]float64{domain.RoleBoth: 4_100 * gpus}
	}
	reqs := []ModelScalingRequest{x}
	if models == 2 {
		reqs = append(reqs, req("Y", 3_300*gpus))
	}
	groups := BuildShareGroups(reqs,
		[]*ResourceConstraints{{Pools: map[string]ResourcePool{"A100": {Limit: budget}}}},
		ShareGroupOptions{ClusterIsQuota: true})
	require.Len(t, groups, 1)
	require.Len(t, groups[0].Roles, models)
	return groups[0]
}

// A whole-node budget below one replica (7 GPUs) and of exactly one (8),
// with one model and with two. At 7 nothing is placed and at 8 one node is.
// Walking the budget one GPU at a time from none to past the full needs'
// sum (152 GPUs alone, 185 with Y), no role's target moves by more than one
// replica and the needs move by no more than the GPU of budget added: no
// cliff at the first node, nor where the budget crosses the needs' sums.
func TestShareSplit_WholeNodeBudgetAtOneReplica(t *testing.T) {
	const node, top = 8, 200
	for _, models := range []int{1, 2} {
		t.Run(map[int]string{1: "one-model", 2: "two-models"}[models], func(t *testing.T) {
			for _, b := range []int{node - 1, node} {
				g := nodeGroup(t, b, models, true)
				targets := IntegerShareTargets(g.Roles, g.Budget)
				placed := 0
				for _, n := range targets {
					placed += n
				}
				t.Logf("budget %d: targets %v", g.Budget, targets)
				assert.Equal(t, b/node*node, placed, "budget %d places its whole nodes", b)
			}
			prev := nodeGroup(t, 0, models, true)
			prevTargets := IntegerShareTargets(prev.Roles, prev.Budget)
			worst := 0
			for b := 1; b <= top; b++ {
				g := nodeGroup(t, b, models, true)
				require.Equal(t, b, g.Budget)
				targets := IntegerShareTargets(g.Roles, g.Budget)
				moved := 0.0
				for i, r := range g.Roles {
					p := prev.Roles[i]
					require.Equal(t, p.Key, r.Key)
					assert.GreaterOrEqual(t, r.Need, p.Need-1e-9, "budget %d: %s's need fell", b, r.Key)
					moved += r.Need - p.Need
					step := targets[r.Key] - prevTargets[r.Key]
					worst = max(worst, step, -step)
					assert.LessOrEqual(t, max(step, -step), node,
						"budget %d -> %d: %s's target %d -> %d", b-1, b, r.Key, prevTargets[r.Key], targets[r.Key])
				}
				assert.LessOrEqual(t, moved, 1+1e-9, "budget %d: the needs moved %.3f GPUs on one GPU of budget", b, moved)
				prev, prevTargets = g, targets
			}
			t.Logf("largest target step %d GPUs over budgets 0 to %d", worst, top)
			assert.LessOrEqual(t, worst, node, "the largest step is one replica")
		})
	}
}

// The scarcity cut is continuous in the budget (scarcitySplit). Walking the
// budget one GPU at a time across the whole range, from under the split
// needs' sum S to past the full needs' sum F:
//
//   - every role's Need is non-decreasing: a role with a claim keeps the
//     fraction (Budget - S) / (F - S) of its cut, which only rises;
//   - the needs together move by at most the GPU of budget added: they sum to
//     S below S, to the budget between S and F, and to F above it;
//   - so no role's whole-replica target moves by more than one replica.
//
// A cut taken whole once the needs exceed the budget moved X from its full
// need to its split one on one GPU of budget: 23 to 24 GPUs moved X from 13
// to 19 and Y from 10 to 5, and at 8 GPUs a replica one node moved six.
func TestShareSplit_ABudgetStepMovesTheSplitByAtMostOneReplica(t *testing.T) {
	for _, c := range []struct {
		name     string
		from, to int
		group    func(budget int) ShareGroup
	}{
		{"1-GPU", 6, 30, func(b int) ShareGroup { return splitGroupOf(t, b, 1, true) }},
		{"8-GPU", 48, 240, func(b int) ShareGroup { return splitGroupOf(t, b, 8, true) }},
		{"PD-8-GPU", 56, 240, func(b int) ShareGroup { return pdSplitGroup(t, b, true) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			prev := c.group(c.from)
			prevTargets := IntegerShareTargets(prev.Roles, prev.Budget)
			worst := 0
			for b := c.from + 1; b <= c.to; b++ {
				g := c.group(b)
				require.Equal(t, b, g.Budget)
				targets := IntegerShareTargets(g.Roles, g.Budget)
				moved := 0.0
				for i, r := range g.Roles {
					p := prev.Roles[i]
					require.Equal(t, p.Key, r.Key)
					assert.GreaterOrEqual(t, r.Need, p.Need-1e-9, "budget %d: %s's need fell", b, r.Key)
					moved += r.Need - p.Need
					step := targets[r.Key] - prevTargets[r.Key]
					worst = max(worst, step, -step)
					assert.LessOrEqual(t, max(step, -step), max(r.ReplicaGPUs, 1),
						"budget %d -> %d: %s's target %d -> %d", b-1, b, r.Key, prevTargets[r.Key], targets[r.Key])
				}
				assert.LessOrEqual(t, moved, 1+1e-9, "budget %d: the needs moved %.3f GPUs on one GPU of budget", b, moved)
				prev, prevTargets = g, targets
			}
			t.Logf("largest target step %d GPUs over budgets %d to %d", worst, c.from, c.to)
		})
	}
}
