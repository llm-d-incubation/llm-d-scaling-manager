package saturation

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// fillGateCycle is a cycle of one variant v of role on 8 ms + 40 ms x k, a
// TPOT objective of 32 ms, with sw set on a fresh analyzer and distrust the
// variant's k2ITLDistrust entry (absent with ok false).
func fillGateCycle(t *testing.T, sw map[string]bool, role, distrust string, ok bool) *cycle {
	t.Helper()
	a := NewSaturationAnalyzer(capacity.NewStore())
	require.NoError(t, a.SetSwitchesForReplay(sw))
	c := &cycle{a: a, input: domain.AnalyzerInput{Namespace: "ns", ModelID: "m"},
		cfg: tpotFillPolicy(32 * time.Millisecond), rolesByVariant: map[string]string{"v": role},
		itlModels: map[string]itl.Model{"v": {A: 0.04, B: 0.008}}, itlDistrust: map[string]string{}}
	if ok {
		c.itlDistrust["v"] = distrust
	}
	return c
}

// fillGateRow is a replica of v holding 376,480 tokens of KV.
func fillGateRow() domain.ReplicaMetrics {
	return makeReplicaMetrics("p0", "v", 100_000, 376_480, 0, 1000, 500)
}

// mtpParams is a vLLM engine with MTP at k 3 and a step budget of 256
// tokens: its scheduler runs ceil(256 / 4) = 64 sequences, under its
// max_num_seqs of 256.
func mtpParams() *capacity.EngineParams {
	return &capacity.EngineParams{Engine: inferenceengine.EngineVLLM, BlockSize: 16, MaxNumSeqs: 256,
		EffectiveMaxBatchedTokens: 256, SpeculativeConfig: `{"num_speculative_tokens":3}`}
}

// The fill prices only a decode variant on a line it may be held at: the
// switch off, another role, a distrusted or absent line, or a per-step line
// on a speculating engine leave the k1/k2 path (0).
func TestDecodeAtPlannerFill_Gates(t *testing.T) {
	on := map[string]bool{SwitchDecodeAtPlannerFill: true}
	const want = 225_888 // 0.6 x 376,480: 8 ms + 40 ms x k meets 32 ms at 0.6
	rm := fillGateRow()

	assert.EqualValues(t, want, fillGateCycle(t, on, domain.RoleDecode, "", true).
		decodePlannerPrice(rm, 1250, 500, deploymentParams()).capacity, "premise: the fill prices a trusted decode line")
	assert.Zero(t, fillGateCycle(t, map[string]bool{SwitchDecodeAtPlannerFill: false}, domain.RoleDecode, "", true).
		decodePlannerPrice(rm, 1250, 500, deploymentParams()).capacity, "switch off")
	assert.Zero(t, fillGateCycle(t, on, domain.RolePrefill, "", true).
		decodePlannerPrice(rm, 1250, 500, deploymentParams()).capacity, "prefill")
	assert.Zero(t, fillGateCycle(t, on, domain.RoleBoth, "", true).
		decodePlannerPrice(rm, 1250, 500, deploymentParams()).capacity, "aggregated")
	for _, why := range []string{itlBoundBorrowed, itlBoundOneSided, itlBoundDefaultB, itlBoundAboveBand} {
		assert.Zero(t, fillGateCycle(t, on, domain.RoleDecode, why, true).
			decodePlannerPrice(rm, 1250, 500, deploymentParams()).capacity, why)
	}
	assert.Zero(t, fillGateCycle(t, on, domain.RoleDecode, "", false).
		decodePlannerPrice(rm, 1250, 500, deploymentParams()).capacity, "no line resolved")
	perStep := map[string]bool{SwitchDecodeAtPlannerFill: true, SwitchITLPerToken: false}
	assert.Zero(t, fillGateCycle(t, perStep, domain.RoleDecode, "", true).
		decodePlannerPrice(rm, 1250, 500, mtpParams()).capacity, "a per-step line on a speculating engine")
	noKV := rm
	noKV.TotalKvCapacityTokens = 0
	assert.Zero(t, fillGateCycle(t, on, domain.RoleDecode, "", true).
		decodePlannerPrice(noKV, 1250, 500, deploymentParams()).capacity, "no cache size")
}

// The batch cap the fill is held to is the step budget's, whatever the
// step-budget switches say: 64 sequences x 1,250 tokens, not the line's 0.6.
// The fill replaces k2, so it must not sell a batch the scheduler cannot run.
func TestDecodeAtPlannerFill_HeldToTheStepBudget(t *testing.T) {
	rm := fillGateRow()
	const atBudget = 64 * 1250
	for _, sw := range []map[string]bool{
		{SwitchDecodeAtPlannerFill: true},
		{SwitchDecodeAtPlannerFill: true, SwitchPlannerCapAtStepBudget: true},
		{SwitchDecodeAtPlannerFill: true, SwitchMuAtStepBudget: true},
	} {
		c := fillGateCycle(t, sw, domain.RoleDecode, "", true)
		assert.InDelta(t, atBudget, c.decodePlannerPrice(rm, 1250, 500, mtpParams()).capacity, 1, "%v", sw)
	}
}

// A cap read as the default where the flag was set and could not be parsed,
// and a warm-pool bridge, leave the k1/k2 path.
func TestDecodeAtPlannerFill_AnUnparsedCapAndABridgeLeaveTheK2(t *testing.T) {
	c := fillGateCycle(t, map[string]bool{SwitchDecodeAtPlannerFill: true}, domain.RoleDecode, "", true)
	unparsed := deploymentParams()
	unparsed.Unresolved = []string{"max_num_seqs"}
	require.True(t, unparsed.MaxNumSeqsUnresolved(), "premise")
	assert.Zero(t, c.decodePlannerPrice(fillGateRow(), 1250, 500, unparsed).capacity, "an unparsed cap")
	bridge := fillGateRow()
	bridge.FromWarmPool = true
	assert.Zero(t, c.decodePlannerPrice(bridge, 1250, 500, deploymentParams()).capacity, "a bridge")
}

// moeDPParams is a vLLM engine serving a MoE model with expert parallelism
// over two data-parallel ranks, whose line SwitchMoEBusiestRank reads at the
// busiest rank.
func moeDPParams() *capacity.EngineParams {
	p := deploymentParams()
	p.DataParallelSize, p.ExpertParallel = 2, true
	return p
}

// A data-parallel replica whose line is read at its busiest rank is priced
// there: two ranks with the busiest at 1.5 times the mean fill hold 376,480 /
// 1.5 tokens each at the fill, so the replica's figure is two thirds of the
// even split's, as the planner's busiestRankCapacity prices it. A line read
// on the mean (SwitchMoEBusiestRank off, as the planner's replay runs, or a
// dense engine) answers a mean fill, which the whole KV holds, and is not
// divided again.
func TestDecodeAtPlannerFill_TheBusiestRankPricesOnlyALineReadThere(t *testing.T) {
	even := fillGateRow()
	even.EngineRanks = 2
	busy := even
	busy.MaxRankKvCacheUsage = 1.5 * busy.KvCacheUsage
	r, ok := busy.BusiestRankFillRatio()
	require.True(t, ok, "premise: the ratio is read")
	require.InDelta(t, 1.5, r, 1e-9)

	atBusiest := fillGateCycle(t, map[string]bool{SwitchDecodeAtPlannerFill: true, SwitchMoEBusiestRank: true},
		domain.RoleDecode, "", true)
	require.True(t, atBusiest.a.BusiestRankFillFor(moeDPParams()), "premise: the line is read at the busiest rank")
	evenCap := atBusiest.decodePlannerPrice(even, 1250, 500, moeDPParams()).capacity
	require.Positive(t, evenCap)
	assert.InDelta(t, float64(evenCap)/1.5, float64(atBusiest.decodePlannerPrice(busy, 1250, 500, moeDPParams()).capacity), 2,
		"the busiest rank's share")

	onMean := fillGateCycle(t, map[string]bool{SwitchDecodeAtPlannerFill: true}, domain.RoleDecode, "", true)
	require.False(t, onMean.a.BusiestRankFillFor(moeDPParams()), "premise: the line is read on the mean")
	assert.Equal(t, onMean.decodePlannerPrice(even, 1250, 500, moeDPParams()).capacity,
		onMean.decodePlannerPrice(busy, 1250, 500, moeDPParams()).capacity, "a mean line: the whole KV")
	assert.Equal(t, atBusiest.decodePlannerPrice(even, 1250, 500, deploymentParams()).capacity,
		atBusiest.decodePlannerPrice(busy, 1250, 500, deploymentParams()).capacity, "a dense engine: the whole KV")
}

// A replica whose batch cap is unread (no engine parameters) is not priced at
// the fill: the planner refuses it (NoBatchCap), and the band's top alone
// would drop the bound a learned k2 carries, so k1/k2 prices it.
func TestDecodeAtPlannerFill_AnUnreadCapLeavesTheK2(t *testing.T) {
	c := fillGateCycle(t, map[string]bool{SwitchDecodeAtPlannerFill: true}, domain.RoleDecode, "", true)
	require.EqualValues(t, 225_888, c.decodePlannerPrice(fillGateRow(), 1250, 500, deploymentParams()).capacity,
		"premise: with a cap the fill prices it")
	assert.Zero(t, c.decodePlannerPrice(fillGateRow(), 1250, 500, nil).capacity)
}

// A replica the planner's fill priced reads idle against min(k1, k2), not
// against the fill: one at its k2 with no queue is busy, whatever it is sold
// at. Without PlannerFill the row reads as before.
func TestDecodeAtPlannerFill_IdleReadsTheK2(t *testing.T) {
	tn := tuning{AnalyzerTuning: tuningDefault.WithDefaults(), idleKvUsage: config.DefaultIdleKvUsage}
	rm := makeReplicaMetrics("p", "v", 50_000, 1_000_000, 0, 1000, 500)
	rm.Ready = true
	require.True(t, tn.replicaIdle(rm), "premise: the cache reads idle")
	rc := capacity.ReplicaCapacity{MemoryBoundCapacity: 800_000, ComputeBoundCapacity: 100_000,
		EffectiveCapacity: 600_000, PlannerFill: true}
	assert.False(t, tn.pricedIdle(rm, rc), "50,000 tokens is half its k2: busy")
	rc.PlannerFill = false
	assert.True(t, tn.pricedIdle(rm, rc), "the same row priced at 600,000 without the fill reads idle, as before")
}

// replica-capacity-summary names the planner's fill where it priced the
// replica, rather than the k2 the row still carries.
func TestDecodeAtPlannerFill_TheSummarySaysSo(t *testing.T) {
	rc := capacity.ReplicaCapacity{PodName: "p", MemoryBoundCapacity: 100, ComputeBoundCapacity: 40,
		EffectiveCapacity: 80, K2Priority: capacity.K2SrcHistorical, PlannerFill: true}
	assert.Equal(t, "p=80/planner-fill/P2-hist", replicaSummary(rc, ""))
}
