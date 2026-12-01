package saturation

import (
	"context"
	"math"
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

// SwitchDecodeDemandAtFillResidence: a decode replica priced at the
// planner's fill is charged its mean resident KV carried to the fill's
// residence (Little's law), not its one-minute peak. Every test sets the
// switch by its name, so each fails on a commit that predates it.

// residenceDecode is the planner's Decode of the fill tests: 8 ms + 40 ms x k
// on a replica of 376,480 tokens, 1250 tokens a request, 500 out, 256 seqs.
func residenceDecode(cfg *config.ScalingPolicy) whatif.Decode {
	return plannerDecode(itl.Model{A: 0.04, B: 0.008}, cfg, 376_480, 1250, 500, 256)
}

// The ratio is the planner's residence at the fill over the residence now:
// at 32 ms the line's fill is 0.6, and at a fill of 0.3 it reads 20 ms, so a
// request stays 1.6 times as long. A measured step shorter than the line now
// raises the ratio (16 ms: 2); a longer one does not lower it (the line's
// 20 ms stands); a fill now above the fill's is never charged under its mean
// (1); a reading under the band is read at the band's bottom (0.15, 14 ms),
// and the measured step, where shorter, still wins. Each assert fails with its
// rule undone: no min (1.28 at 25 ms), no floor (0.89).
func TestDecodeDemandAtFillResidence_TheRatioIsThePlanners(t *testing.T) {
	cfg := tpotFillPolicy(32 * time.Millisecond)
	d := residenceDecode(cfg)
	fill, ok := fillOn(d, 0.032)
	require.True(t, ok)
	require.InDelta(t, 0.6, fill, 1e-9, "premise: the fill the line meets 32 ms at")

	want := d.ResidenceAt(0.032) / d.ResidenceAt(0.020)
	assert.InDelta(t, 1.6, want, 1e-9, "premise: 500 steps at 32 ms over 500 at 20 ms")
	assert.InDelta(t, want, residenceRatio(d, fill, 0.3, 0), 1e-9, "the line's residence now")
	assert.InDelta(t, 2.0, residenceRatio(d, fill, 0.3, 0.016), 1e-9, "a measured step shorter than the line")
	assert.InDelta(t, 1.6, residenceRatio(d, fill, 0.3, 0.025), 1e-9, "a measured step longer than the line")
	assert.InDelta(t, 1.6, residenceRatio(d, fill, 0.3, math.NaN()), 1e-9, "a NaN measured step is none")
	assert.InDelta(t, 1.0, residenceRatio(d, fill, 0.7, 0), 1e-9, "a fill now above the fill's: the mean")
	assert.InDelta(t, 0.032/0.014, residenceRatio(d, fill, 0.05, 0), 1e-9, "under the band: the band's bottom")
	assert.InDelta(t, 0.032/0.010, residenceRatio(d, fill, 0.05, 0.010), 1e-9, "under the band: the measured step")
	assert.Zero(t, residenceRatio(whatif.Decode{}, fill, 0.3, 0), "no residence, no ratio")

	// A tighter target meets the line at a lower fill, 0.4 at 24 ms: a
	// request there stays 1.2 times as long as at 0.3.
	tight := residenceDecode(tpotFillPolicy(24 * time.Millisecond))
	fill, ok = fillOn(tight, 0.024)
	require.True(t, ok)
	require.InDelta(t, 0.4, fill, 1e-9, "premise: the fill the line meets 24 ms at")
	assert.InDelta(t, 1.2, residenceRatio(tight, fill, 0.3, 0), 1e-9, "24 ms over 20 ms")
}

// residenceGateRow is fillGateRow at a mean fill of 0.3 over its ITL's
// minute, its peak 100,000 tokens.
func residenceGateRow() domain.ReplicaMetrics {
	rm := fillGateRow()
	rm.KvUsageMean, rm.KvUsageMeanKnown = 0.3, true
	return rm
}

// The ratio is read only where the fill prices the replica with a TPOT
// objective: both switches on (1.6, the premise), the residence switch off,
// the fill's off, no objective, or no fill read now give none (0). On a
// speculating engine the measured step is per step and is not read.
func TestDecodeDemandAtFillResidence_Gates(t *testing.T) {
	both := map[string]bool{SwitchDecodeAtPlannerFill: true, SwitchDecodeDemandAtFillResidence: true}
	rm := residenceGateRow()
	p := fillGateCycle(t, both, domain.RoleDecode, "", true).decodePlannerPrice(rm, 1250, 500, deploymentParams())
	require.EqualValues(t, 225_888, p.capacity, "premise: the fill prices the replica")
	assert.InDelta(t, 1.6, p.residence, 1e-9, "premise: both on, the ratio")

	off := fillGateCycle(t, map[string]bool{SwitchDecodeAtPlannerFill: true}, domain.RoleDecode, "", true).
		decodePlannerPrice(rm, 1250, 500, deploymentParams())
	assert.EqualValues(t, p.capacity, off.capacity, "the residence switch does not move the fill")
	assert.Zero(t, off.residence, "the residence switch off")

	assert.Zero(t, fillGateCycle(t, map[string]bool{SwitchDecodeDemandAtFillResidence: true}, domain.RoleDecode, "", true).
		decodePlannerPrice(rm, 1250, 500, deploymentParams()).residence, "the fill's switch off")

	noTPOT := fillGateCycle(t, both, domain.RoleDecode, "", true)
	noTPOT.cfg = &config.ScalingPolicy{KvCacheThreshold: 0.8, ScaleUpThreshold: 0.85, QueueLengthThreshold: 5}
	knee := noTPOT.decodePlannerPrice(rm, 1250, 500, deploymentParams())
	require.Positive(t, knee.capacity, "premise: the knee's fill prices it")
	assert.Zero(t, knee.residence, "no TPOT objective")

	unread := fillGateRow()
	assert.Zero(t, fillGateCycle(t, both, domain.RoleDecode, "", true).
		decodePlannerPrice(unread, 1250, 500, deploymentParams()).residence, "no fill read now")

	measured := residenceGateRow()
	measured.AvgITL, measured.AvgITLKnown = 0.016, true
	assert.InDelta(t, 2.0, fillGateCycle(t, both, domain.RoleDecode, "", true).
		decodePlannerPrice(measured, 1250, 500, deploymentParams()).residence, 1e-9, "a measured step shorter than the line")
	assert.Zero(t, measuredStep(measured, mtpParams()), "a speculating engine's step is per step")
	assert.InDelta(t, 0.016, measuredStep(measured, deploymentParams()), 1e-12)
}

// residenceRow is itlSettleRow with a mean fill of mean over its ITL's
// minute, a one-minute peak of peak, and queue waiting requests; its
// measured ITL is the line's at the mean.
func residenceRow(pod string, mean, peak float64, queue int) domain.ReplicaMetrics {
	rm := itlSettleRow(pod, peak)
	rm.KvUsageMean, rm.KvUsageMeanKnown = mean, true
	rm.AvgITL = 0.008 + 0.04*mean
	rm.QueueLength = queue
	return rm
}

// residenceRun runs the itl rig with sw and a TPOT objective of 32 ms: 40
// cycles of the steady fleet, so v fits its own line, then one cycle of
// three replicas at a mean fill of 0.3 and a peak of 0.45. It returns each
// replica's replica-capacity-decision line of the last cycle.
func residenceRun(t *testing.T, sw map[string]bool) []map[string]any {
	t.Helper()
	r := itlRig(t, sw)
	r.a.capacityStore.Update("test-ns", "test-model", "v", capacity.Record{GpuCount: 1, EngineParams: deploymentParams(),
		LearnedFrom: "deployment"}, r.now)
	cycle := func(ctx context.Context, rows []domain.ReplicaMetrics) {
		states := decodeVariants("v")
		states[0].CurrentReplicas = len(rows)
		r.tr.Observe(settleModel("test-ns", "test-model"), settlerow.Of(rows, map[string]string{"v": domain.RoleDecode}), r.now)
		in := makeAnalyzerInput(rows, states)
		tpotPolicy(in.Config.(*config.ScalingPolicy), 32*time.Millisecond)
		_, err := r.a.Analyze(ctx, in)
		require.NoError(t, err)
		r.now = r.now.Add(restartCycle)
	}
	for range 40 {
		cycle(context.Background(), itlSettleFleet())
	}
	ctx, logs := observedCtx(t)
	cycle(ctx, []domain.ReplicaMetrics{residenceRow("p0", 0.3, 0.45, 0), residenceRow("p1", 0.3, 0.45, 0),
		residenceRow("p2", 0.3, 0.45, 0)})
	decisions := logs.FilterMessage("replica-capacity-decision").All()
	out := make([]map[string]any, 0, len(decisions))
	for _, e := range decisions {
		out = append(out, e.ContextMap())
	}
	require.Len(t, out, 3)
	return out
}

// Through Analyze: v's line meets 32 ms at 0.6, and at its mean fill of 0.3
// it reads 20 ms, so each replica is charged 0.3 x 376,480 x 1.6 = 180,711
// tokens, the KV it holds at the fill by Little's law. Off (the negative
// control), its peak, 0.45 x 376,480 = 169,416, as shipped; a mean alone
// would be 112,944. The fill prices both the same.
func TestDecodeDemandAtFillResidence_ThroughAnalyze(t *testing.T) {
	off := residenceRun(t, map[string]bool{SwitchDecodeAtPlannerFill: true})
	on := residenceRun(t, map[string]bool{SwitchDecodeAtPlannerFill: true, SwitchDecodeDemandAtFillResidence: true})
	for i := range on {
		require.Equal(t, boundPlannerFill, off[i]["boundBy"], "premise: the fill prices the replica: %v", off[i])
		assert.EqualValues(t, 169_416, off[i]["residentDemand"], "off: the peak")
		assert.NotContains(t, off[i], "demandBy", "off: the line as shipped")
		assert.Equal(t, off[i]["effectiveCapacity"], on[i]["effectiveCapacity"], "the fill is the same")
		assert.EqualValues(t, 180_711, on[i]["residentDemand"], "on: the mean at the fill's residence")
		assert.Equal(t, demandByResidence, on[i]["demandBy"])
		assert.InDelta(t, 1.6, on[i]["residenceRatio"], 1e-9)
	}
}

// A replica whose busiest rank reads saturated is never charged under the
// charge as shipped: at a mean of 0.2 (16 ms, a ratio of 2) and a peak of
// 0.5 the residence charges 0.4 x C, under the peak, and the peak stands
// (saturated-held). The negative control is the same replica unqueued,
// charged 0.4 x C; and a rescaled charge above the peak is kept whether
// queued or not. A routing that charges the instant reading caps the
// rescaled charge as it caps the peak. With no ratio the charge is shipped.
func TestDecodeDemandAtFillResidence_SaturatedHoldsTheCharge(t *testing.T) {
	cfg := tpotFillPolicy(32 * time.Millisecond)
	p := plannerPrice{capacity: 225_888, fill: 0.6, decode: residenceDecode(cfg), residence: 2}
	const shipped = 188_240 // 0.5 x 376,480, the peak
	rescaled := int64(math.Ceil(0.2 * 376_480 * 2))

	queued := residenceRow("p0", 0.2, 0.5, 8)
	got, why := residenceCharge(queued, p, shipped, cfg, replicaRouting{})
	assert.EqualValues(t, shipped, got, "saturated: the peak stands")
	assert.Equal(t, demandBySaturated, why)

	unqueued := residenceRow("p0", 0.2, 0.5, 0)
	got, why = residenceCharge(unqueued, p, shipped, cfg, replicaRouting{})
	assert.EqualValues(t, rescaled, got, "negative control: unqueued, the rescaled charge")
	assert.Equal(t, demandByResidence, why)

	high := p
	high.residence = 3
	got, why = residenceCharge(queued, high, shipped, cfg, replicaRouting{})
	assert.EqualValues(t, int64(math.Ceil(0.2*376_480*3)), got, "saturated, a rescaled charge above the peak is kept")
	assert.Equal(t, demandByResidence, why)

	moved := residenceRow("p0", 0.2, 0.5, 0)
	moved.KvUsageInstant = 0.1
	got, _ = residenceCharge(moved, p, shipped, cfg, replicaRouting{kvFromInstant: true})
	assert.EqualValues(t, int64(math.Round(0.1*376_480)), got, "the instant reading caps it")

	got, why = residenceCharge(queued, plannerPrice{capacity: 225_888}, shipped, cfg, replicaRouting{})
	assert.EqualValues(t, shipped, got, "no ratio: as shipped")
	assert.Empty(t, why)
}
