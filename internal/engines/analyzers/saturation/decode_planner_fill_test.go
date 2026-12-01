package saturation

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/settle/settlerow"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// Audit row 4 (issue llm-d-incubation/llm-d-scaling-manager#169): with
// SwitchDecodeAtPlannerFill on, a decode replica is priced at the planner's
// fill, read through the planner's reader (whatif.RateForTPOT with a TPOT
// objective, whatif.KneeRate without), not at a learned k2 under it; k2
// itself is kept. The tests set the switch
// by its name, so they fail on a commit that predates it.

// tpotFillPolicy is a policy with a TPOT objective of target, the SLO
// analyzer listed.
func tpotFillPolicy(target time.Duration) *config.ScalingPolicy {
	cfg := &config.ScalingPolicy{KvCacheThreshold: 0.8, ScaleUpThreshold: 0.85, QueueLengthThreshold: 5}
	tpotPolicy(cfg, target)
	return cfg
}

// The fill is the planner's: 8 ms + 40 ms x k meets 32 ms at 0.6 under the
// band's top (whatif.RateForTPOT); a cap of 64 sequences holds the replica at
// 64 x 1250 / 376,480 = 0.2125, whatever the target allows; with no target
// it is the knee's, the band's top in whole requests, 240 x 1250 / 376,480;
// a target at or under the intercept is refused, as the planner refuses it.
func TestDecodeAtPlannerFill_TheFillIsThePlanners(t *testing.T) {
	line := itl.Model{A: 0.04, B: 0.008}
	cfg := tpotFillPolicy(32 * time.Millisecond)
	fill, ok := fillOn(plannerDecode(line, cfg, 376_480, 1250, 500, 256), 0.032)
	require.True(t, ok)
	assert.InDelta(t, 0.6, fill, 1e-9)

	lo, hi := cfg.ITLBand()
	want, ok := whatif.RateForTPOT(whatif.Decode{Line: line, Band: whatif.FillBand{Lo: lo, Hi: hi}, CapacityTokens: 376_480,
		KVPerRequest: 1250, OutputTokens: 500, ReplicaCap: 256, Replicas: 7},
		whatif.RateQuery{Target: whatif.TPOTTarget{Seconds: 0.032}, Headroom: 1}).(whatif.Answer)
	require.True(t, ok)
	assert.InDelta(t, want.Basis.Fill, fill, 1e-12, "the fill does not depend on the replicas")

	fill, ok = fillOn(plannerDecode(line, cfg, 376_480, 1250, 500, 64), 0.032)
	require.True(t, ok)
	assert.InDelta(t, 64*1250/376_480.0, fill, 1e-9, "the batch cap holds the fill")

	knee, ok := whatif.KneeRate(whatif.Decode{Line: line, Band: whatif.FillBand{Lo: lo, Hi: hi}, CapacityTokens: 376_480,
		KVPerRequest: 1250, OutputTokens: 500, ReplicaCap: 256, Replicas: 1}).(whatif.Answer)
	require.True(t, ok)
	fill, ok = fillOn(plannerDecode(line, cfg, 376_480, 1250, 500, 256), 0)
	require.True(t, ok)
	assert.InDelta(t, knee.Basis.Fill, fill, 1e-12, "no target: the knee's fill")
	assert.InDelta(t, 240*1250/376_480.0, fill, 1e-9)
	_, ok = fillOn(plannerDecode(line, cfg, 376_480, 1250, 500, 0), 0)
	assert.False(t, ok, "a zero cap is the reader's NoBatchCap")

	_, ok = fillOn(plannerDecode(line, cfg, 376_480, 1250, 500, 256), 0.008)
	assert.False(t, ok, "a target at the intercept is met at no fill")
	_, ok = fillOn(plannerDecode(itl.Model{}, cfg, 376_480, 1250, 500, 256), 0.032)
	assert.False(t, ok, "no line, no fill")
}

// tpotFillRow is itlSettleRow at fill k with queue waiting requests.
func tpotFillRow(pod string, k float64, queue int) domain.ReplicaMetrics {
	rm := itlSettleRow(pod, k)
	rm.QueueLength = queue
	return rm
}

// tpotFillRun runs the itl rig with sw: 40 cycles of three steady replicas
// on 8 ms + 40 ms x k, so v fits its own line, then saturated cycles with
// each replica queued at fill 0.1, which write a k2 of about 37,648 tokens,
// then one steady cycle. The TPOT objective is tpot throughout, none at 0.
// It returns v's capacity on the last cycle and the store's record of v.
func tpotFillRun(t *testing.T, sw map[string]bool, role string, tpot time.Duration) (domain.VariantCapacity, *capacity.Record) {
	t.Helper()
	r := itlRig(t, sw)
	r.a.capacityStore.Update("test-ns", "test-model", "v", capacity.Record{GpuCount: 1, EngineParams: deploymentParams(),
		LearnedFrom: "deployment"}, r.now)
	cycle := func(rows []domain.ReplicaMetrics) *domain.AnalyzerResult {
		states := decodeVariants("v")
		states[0].Role = role
		states[0].CurrentReplicas = len(rows)
		r.tr.Observe(settleModel("test-ns", "test-model"), settlerow.Of(rows, map[string]string{"v": role}), r.now)
		in := makeAnalyzerInput(rows, states)
		if tpot > 0 {
			tpotPolicy(in.Config.(*config.ScalingPolicy), tpot)
		}
		res, err := r.a.Analyze(context.Background(), in)
		require.NoError(t, err)
		r.now = r.now.Add(restartCycle)
		return res
	}
	for range 40 {
		cycle(itlSettleFleet())
	}
	for range 8 {
		cycle([]domain.ReplicaMetrics{tpotFillRow("p0", 0.1, 8), tpotFillRow("p1", 0.1, 8), tpotFillRow("p2", 0.1, 8)})
	}
	res := cycle(itlSettleFleet())
	require.Len(t, res.VariantCapacities, 1)
	return res.VariantCapacities[0], r.a.capacityStore.Get("test-ns", "test-model", "v")
}

// Through Analyze: the line meets 32 ms at 0.6, 225,888 of a replica's
// 376,480 tokens. On, v is priced there although a learned k2 sits at about
// 37,648; off (the negative control), the k2 prices it, as shipped. k2 itself
// is kept: the source, and the record the store keeps, are the same either
// way. With no objective, on prices v at the knee's fill, 300,000, under k1's
// 301,184.
func TestDecodeAtPlannerFill_ThroughAnalyze(t *testing.T) {
	const tpot = 32 * time.Millisecond
	off, offRec := tpotFillRun(t, map[string]bool{SwitchDecodeAtPlannerFill: false}, domain.RoleDecode, tpot)
	require.Equal(t, capacity.K2SrcHistorical.String(), off.K2Source, "premise: a learned k2 prices v: %+v", off)
	require.Less(t, off.PerReplicaCapacity, 60_000.0, "premise: the learned k2 is under the TPOT fill: %+v", off)

	on, onRec := tpotFillRun(t, map[string]bool{SwitchDecodeAtPlannerFill: true}, domain.RoleDecode, tpot)
	assert.InDelta(t, 0.6*376_480, on.PerReplicaCapacity, 1, "on, the TPOT fill prices v")
	assert.Equal(t, off.K2Source, on.K2Source, "k2 is the same learned figure")
	require.NotNil(t, offRec)
	require.NotNil(t, onRec)
	assert.Equal(t, offRec.EffectiveCapacity, onRec.EffectiveCapacity, "the store keeps min(k1, k2) either way")

	noneOff, _ := tpotFillRun(t, map[string]bool{SwitchDecodeAtPlannerFill: false}, domain.RoleDecode, 0)
	noneOn, _ := tpotFillRun(t, map[string]bool{SwitchDecodeAtPlannerFill: true}, domain.RoleDecode, 0)
	assert.Equal(t, off.PerReplicaCapacity, noneOff.PerReplicaCapacity, "off, the objective does not move a learned k2")
	assert.InDelta(t, 240*1250, noneOn.PerReplicaCapacity, 1, "no objective: the knee's fill")
}

// An aggregated variant is not priced at the fill: on and off agree.
func TestDecodeAtPlannerFill_OnlyDecode(t *testing.T) {
	off, _ := tpotFillRun(t, map[string]bool{SwitchDecodeAtPlannerFill: false}, domain.RoleBoth, 32*time.Millisecond)
	on, _ := tpotFillRun(t, map[string]bool{SwitchDecodeAtPlannerFill: true}, domain.RoleBoth, 32*time.Millisecond)
	assert.Equal(t, off.PerReplicaCapacity, on.PerReplicaCapacity)
}

// Both role-wise switches are off from the constructor, and a replay names
// them.
func TestRoleWiseSwitches_OffFromTheConstructor(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	assert.False(t, a.RoleWiseScaleDown())
	fields := a.switchFields()
	for _, name := range []string{SwitchRoleWiseScaleDown, SwitchDecodeAtPlannerFill} {
		require.Contains(t, ReplaySwitchNames(), name)
		assert.False(t, *fields[name], name)
	}
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchRoleWiseScaleDown: true}))
	assert.True(t, a.RoleWiseScaleDown())
}
