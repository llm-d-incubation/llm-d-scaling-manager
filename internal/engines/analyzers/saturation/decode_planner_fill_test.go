package saturation

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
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
	fill, scale, ok := fillOK(plannerFill(fillDecode(line, cfg, 376_480, 1250, 500, 256), 0.032, 1))
	require.True(t, ok)
	assert.InDelta(t, 0.6, fill, 1e-9)
	assert.Equal(t, 1.0, scale, "a headroom of 1: no operating point")

	lo, hi := cfg.ITLBand()
	want, ok := whatif.RateForTPOT(whatif.Decode{Line: line, Band: whatif.FillBand{Lo: lo, Hi: hi}, CapacityTokens: 376_480,
		KVPerRequest: 1250, OutputTokens: 500, ReplicaCap: 256, Replicas: 7},
		whatif.RateQuery{Target: whatif.TPOTTarget{Seconds: 0.032}, Headroom: 1}).(whatif.Answer)
	require.True(t, ok)
	assert.InDelta(t, want.Basis.Fill, fill, 1e-12, "the fill does not depend on the replicas")

	fill, _, ok = fillOK(plannerFill(fillDecode(line, cfg, 376_480, 1250, 500, 64), 0.032, 1))
	require.True(t, ok)
	assert.InDelta(t, 64*1250/376_480.0, fill, 1e-9, "the batch cap holds the fill")

	knee, ok := whatif.KneeRate(whatif.Decode{Line: line, Band: whatif.FillBand{Lo: lo, Hi: hi}, CapacityTokens: 376_480,
		KVPerRequest: 1250, OutputTokens: 500, ReplicaCap: 256, Replicas: 1}).(whatif.Answer)
	require.True(t, ok)
	fill, _, ok = fillOK(plannerFill(fillDecode(line, cfg, 376_480, 1250, 500, 256), 0, 1))
	require.True(t, ok)
	assert.InDelta(t, knee.Basis.Fill, fill, 1e-12, "no target: the knee's fill")
	assert.InDelta(t, 240*1250/376_480.0, fill, 1e-9)
	_, _, ok = fillOK(plannerFill(fillDecode(line, cfg, 376_480, 1250, 500, 0), 0, 1))
	assert.False(t, ok, "a zero cap is the reader's NoBatchCap")

	_, _, ok = fillOK(plannerFill(fillDecode(line, cfg, 376_480, 1250, 500, 256), 0.008, 1))
	assert.False(t, ok, "a target at the intercept is met at no fill")
	_, _, ok = fillOK(plannerFill(fillDecode(itl.Model{}, cfg, 376_480, 1250, 500, 256), 0.032, 1))
	assert.False(t, ok, "no line, no fill")
}

// Where the knee sets the fill, a replica is priced at the knee's safe
// edge, never its point (kneeEdgeShare): on a line with an error of 4 ms
// against its readings, the knee read on the line raised by that error is
// 240 x 1250 / 376,480 again (the band's top: no line moves it), at a
// lower rate, 8 + 40 x 0.797 = 39.9 ms a step against 43.9; the replica
// is that share of the point's KV, with no target and where the operating
// point binds (headroom 0.85 under a loose 60 ms target). A target that
// sets the fill itself is not the knee's, and moves by nothing. Before,
// the knee's point priced the replica whatever the line's error: decode
// sized at a knee no reading supports, too few replicas.
func TestDecodeAtPlannerFill_TheKneeIsHeldAtItsSafeEdge(t *testing.T) {
	line := itl.Model{A: 0.04, B: 0.008}
	cfg := tpotFillPolicy(32 * time.Millisecond)
	const e = 0.004
	at := func(err, tpot, headroom float64) (fill, scale float64) {
		t.Helper()
		d := fillDecode(line, cfg, 376_480, 1250, 500, 256)
		d.FloorError = err
		fill, scale, ok := fillOK(plannerFill(d, tpot, headroom))
		require.True(t, ok)
		return fill, scale
	}
	lo, hi := cfg.ITLBand()
	d := whatif.Decode{Line: line, Band: whatif.FillBand{Lo: lo, Hi: hi}, CapacityTokens: 376_480, KVPerRequest: 1250, OutputTokens: 500,
		ReplicaCap: 256, Replicas: 1}
	point, ok := whatif.KneeRate(d).(whatif.Answer)
	require.True(t, ok)
	d.Line.B += e
	edge, ok := whatif.KneeRate(d).(whatif.Answer)
	require.True(t, ok)
	require.InDelta(t, point.Basis.Fill, edge.Basis.Fill, 1e-12, "no line moves the knee's fill")
	require.Less(t, edge.Value, point.Value, "the raised line reads a lower knee")
	share := edge.Value / point.Value
	for name, c := range map[string]struct{ tpot, headroom float64 }{
		"no target":                 {0, 1},
		"the operating point binds": {0.060, 0.85},
		"no target, headroom 0.85":  {0, 0.85},
	} {
		f0, s0 := at(0, c.tpot, c.headroom)
		f1, s1 := at(e, c.tpot, c.headroom)
		assert.InDelta(t, f0, f1, 1e-12, "%s: the knee's fill", name)
		assert.Less(t, f1*s1, f0*s0, "%s: the edge prices less KV than the point", name)
		assert.InDelta(t, share, (f1*s1)/(f0*s0), 1e-9, "%s: the edge's share of the point", name)
	}
	// 25 ms is met at fill 0.425, 10.24 r/s, under the edge's 10.93: the
	// target sets the fill and no knee is read.
	f0, s0 := at(0, 0.025, 1)
	f1, s1 := at(e, 0.025, 1)
	assert.Equal(t, f0*s0, f1*s1, "the target sets the fill: no knee is read")
}

// fillRate is the rate one replica of the fixture (376,480 tokens of KV,
// 1250 a request, 500 output tokens) carries where plannerFill priced it at
// fill and scale, after the threshold's headroom: headroom x scale x the
// rate the fill holds on line by Little's law. The replica's demand is
// divided by headroom x its priced KV, and residenceScale carries the KV to
// today's ITL on both sides, so this is the rate the controller sizes one
// replica for.
func fillRate(line itl.Model, headroom, fill, scale float64) float64 {
	return headroom * scale * fill * 376_480 / 1250 / (500 * line.ITLAt(fill))
}

// The controller's decode rate per replica rises with the TPOT target and
// never passes headroom x the knee's safe edge, the planner's hold
// (fleetRate). On 8 ms + 40 ms x k with a 4 ms error at headroom 0.85 the
// edge is 10.93 r/s and the hold 9.29; the operating point, headroom x the
// point, is 10.23. Before, a target whose rate fell between the two was
// read as the target's and priced as it stood: 21 to 24 ms sold 9.32 to
// 10.04 r/s a replica, up to 8% fewer replicas than the planner, and 25 ms,
// where the operating point binds, fell back to 9.29.
func TestDecodeAtPlannerFill_ATargetIsHeldAtTheKneesEdge(t *testing.T) {
	line := itl.Model{A: 0.04, B: 0.008}
	cfg := tpotFillPolicy(32 * time.Millisecond)
	const e, headroom = 0.004, 0.85
	d := fillDecode(line, cfg, 376_480, 1250, 500, 256)
	d.FloorError = e
	raised := d
	raised.Line.B += e
	edge, ok := whatif.KneeRate(raised).(whatif.Answer)
	require.True(t, ok)
	hold := headroom * edge.Value
	prev := 0.0
	held := 0
	for ms := 20.0; ms <= 26; ms += 0.5 {
		fill, scale, ok := fillOK(plannerFill(d, ms/1000, headroom))
		require.True(t, ok, "%g ms", ms)
		got := fillRate(line, headroom, fill, scale)
		assert.GreaterOrEqual(t, got, prev*(1-1e-12), "%g ms: %.4g r/s, under %.4g at a tighter target", ms, got, prev)
		assert.LessOrEqual(t, got, hold*(1+1e-9), "%g ms: %.4g r/s past the planner's hold %.4g", ms, got, hold)
		if math.Abs(got-hold) <= 1e-9*hold {
			held++
		}
		prev = got
	}
	got20, s20, ok := fillOK(plannerFill(d, 0.020, headroom))
	require.True(t, ok)
	assert.Less(t, fillRate(line, headroom, got20, s20), hold, "20 ms: the target binds under the edge")
	assert.Positive(t, held, "a target past the edge is held at it")
	// At a headroom of 1, a target past the knee itself is bound by the
	// knee (no operating point is named), and is held at the edge too.
	fill, scale, ok := fillOK(plannerFill(d, 0.060, 1))
	require.True(t, ok)
	assert.InDelta(t, edge.Value, fillRate(line, 1, fill, scale), 1e-9*edge.Value, "past the knee at headroom 1")
}

// noisyReadings is n cycles of two replicas' readings on line, k cycling
// over [lo, hi], each ITL off the line by noise of it, in alternating sign.
func noisyReadings(line itl.Model, n int, lo, hi, noise float64) itl.KeyReadings {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	out := make([]itl.Observation, 0, 2*n)
	for c := range n {
		at := t0.Add(time.Duration(c) * 15 * time.Second)
		for r, f := range []float64{float64(c%7) / 6, float64((c+3)%7) / 6} {
			k := lo + (hi-lo)*f
			sign := 1.0
			if (c+r)%2 == 1 {
				sign = -1
			}
			out = append(out, itl.Observation{K: k, ITLSec: line.ITLAt(k) * (1 + sign*noise), Timestamp: at})
		}
	}
	return itl.KeyReadings{All: out, Steady: out}
}

// On the same readings, the controller's knee edge (the line raised by its
// own error, kneeEdgeShare) is at or under the planner's (the knee banded
// over the line's block-bootstrap resamples, read at its safe edge by
// whatif.KneeEdge, the hold fleetRate reads): the line's error is the
// readings' spread about it, wider than the spread of the line's own fit,
// so the controller never sizes decode for more than the planner holds.
func TestDecodeAtPlannerFill_TheEdgeIsNoHigherThanThePlanners(t *testing.T) {
	line := itl.Model{A: 0.04, B: 0.008}
	cfg := tpotFillPolicy(32 * time.Millisecond)
	for _, noise := range []float64{0.02, 0.05, 0.10} {
		readings := noisyReadings(line, 40, 0.2, 0.8, noise)
		d := fillDecode(line, cfg, 376_480, 1250, 500, 256)
		d.FloorError = itl.LineError(readings.All, line)
		require.Positive(t, d.FloorError, "noise %g: the line's error is read", noise)
		point, ok := whatif.KneeRate(d).(whatif.Answer)
		require.True(t, ok)
		rs := whatif.BootstrapLines(readings, whatif.Refit{Tier: whatif.TierOLS, Line: line, Baseline: line.B}, whatif.DefaultResampling())
		require.NotEmpty(t, rs.Lines, "noise %g: the resamples fit", noise)
		banded := whatif.BandAnswer(point, rs, func(l itl.Model) (float64, bool) {
			r := d
			r.Line = l
			a, ok := whatif.KneeRate(r).(whatif.Answer)
			return a.Value, ok
		})
		require.NotNil(t, banded.Band, "noise %g: the knee is banded", noise)
		planner := whatif.KneeEdge(banded, 0, false)
		require.True(t, planner.HoldsRate(), "noise %g", noise)
		require.Less(t, planner.Edge, point.Value, "noise %g: the planner's edge is under the point", noise)
		fill, scale, ok := fillOK(plannerFill(d, 0, 1))
		require.True(t, ok)
		got := fillRate(line, 1, fill, scale)
		assert.LessOrEqual(t, got, planner.Edge*(1+1e-9), "noise %g: the controller's edge %.4g r/s, the planner's %.4g", noise, got, planner.Edge)
	}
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
// then steady cycles for quiet, then one steady cycle. The TPOT objective is
// tpot throughout, none at 0. It returns v's capacity on the last cycle, the
// store's record of v, and the boundBy of each replica-capacity-decision
// line the last cycle logged.
func tpotFillRun(t *testing.T, sw map[string]bool, role string, tpot, quiet time.Duration) (domain.VariantCapacity, *capacity.Record, []string) {
	t.Helper()
	r := itlRig(t, sw)
	r.a.capacityStore.Update("test-ns", "test-model", "v", capacity.Record{GpuCount: 1, EngineParams: deploymentParams(),
		LearnedFrom: "deployment"}, r.now)
	cycle := func(ctx context.Context, rows []domain.ReplicaMetrics) *domain.AnalyzerResult {
		states := decodeVariants("v")
		states[0].Role = role
		states[0].CurrentReplicas = len(rows)
		r.tr.Observe(settleModel("test-ns", "test-model"), settlerow.Of(rows, map[string]string{"v": role}), r.now)
		in := makeAnalyzerInput(rows, states)
		if tpot > 0 {
			tpotPolicy(in.Config.(*config.ScalingPolicy), tpot)
		}
		res, err := r.a.Analyze(ctx, in)
		require.NoError(t, err)
		r.now = r.now.Add(restartCycle)
		return res
	}
	for range 40 {
		cycle(context.Background(), itlSettleFleet())
	}
	for range 8 {
		cycle(context.Background(), []domain.ReplicaMetrics{tpotFillRow("p0", 0.1, 8), tpotFillRow("p1", 0.1, 8), tpotFillRow("p2", 0.1, 8)})
	}
	for end := r.now.Add(quiet); r.now.Before(end); {
		cycle(context.Background(), itlSettleFleet())
	}
	var bounds []string
	logger := funcr.New(func(_, args string) {
		if strings.Contains(args, `"replica-capacity-decision"`) {
			if _, rest, ok := strings.Cut(args, `"boundBy"="`); ok {
				bound, _, _ := strings.Cut(rest, `"`)
				bounds = append(bounds, bound)
			}
		}
	}, funcr.Options{Verbosity: perReplicaLogLevel})
	res := cycle(logr.NewContext(context.Background(), logger), itlSettleFleet())
	require.Len(t, res.VariantCapacities, 1)
	return res.VariantCapacities[0], r.a.capacityStore.Get("test-ns", "test-model", "v"), bounds
}

// pastTheWindow is a quiet stretch longer than the default recent-saturation
// window, so the guard no longer holds the fill: 31 minutes.
const pastTheWindow = time.Duration(config.DefaultPlannerFillRecentSaturation) + time.Minute

// Through Analyze, with decode's saturation 31 minutes back: the line meets
// 32 ms at 0.6, which carries more than 0.85 x the knee, so the planner's
// rate is the operating point's and the replica is priced at the knee's
// fill, 300,000 of its 376,480 tokens, the threshold taking the 0.85
// (plannerFill). On, v is priced there although a learned k2 sits at about
// 37,648; off (the negative control), the k2 prices it, as shipped. Each
// replica is priced in the KV its requests hold at today's ITL
// (residenceScale): the median replica, at fill 0.45, steps at 26 ms against
// 39.9 ms at the knee. k2 itself is kept: the source, and the record the store keeps,
// are the same either way. With no objective, on prices v at the knee's
// fill, 300,000 tokens at 0.7969, held the same way.
func TestDecodeAtPlannerFill_ThroughAnalyze(t *testing.T) {
	const tpot = 32 * time.Millisecond
	off, offRec, _ := tpotFillRun(t, map[string]bool{SwitchDecodeAtPlannerFill: false}, domain.RoleDecode, tpot, pastTheWindow)
	require.Equal(t, capacity.K2SrcHistorical.String(), off.K2Source, "premise: a learned k2 prices v: %+v", off)
	require.Less(t, off.PerReplicaCapacity, 60_000.0, "premise: the learned k2 is under the TPOT fill: %+v", off)

	on, onRec, bounds := tpotFillRun(t, map[string]bool{SwitchDecodeAtPlannerFill: true}, domain.RoleDecode, tpot, pastTheWindow)
	knee := 240 * 1250 / 376_480.0
	assert.InDelta(t, 240*1250*0.026/(0.008+0.04*knee), on.PerReplicaCapacity, 1,
		"on, the operating point's fill prices v at today's residence")
	assert.Equal(t, []string{boundPlannerFill, boundPlannerFill, boundPlannerFill}, bounds)
	assert.Equal(t, boundPlannerFill, on.K2Source, "the variant names the fill that priced it, not the k2 under it")
	assert.NotEqual(t, boundPlannerFill, off.K2Source, "off: the k2 prices v")
	require.NotNil(t, offRec)
	require.NotNil(t, onRec)
	assert.Equal(t, offRec.EffectiveCapacity, onRec.EffectiveCapacity, "the store keeps min(k1, k2) either way")

	noneOff, _, _ := tpotFillRun(t, map[string]bool{SwitchDecodeAtPlannerFill: false}, domain.RoleDecode, 0, pastTheWindow)
	noneOn, _, _ := tpotFillRun(t, map[string]bool{SwitchDecodeAtPlannerFill: true}, domain.RoleDecode, 0, pastTheWindow)
	assert.Equal(t, off.PerReplicaCapacity, noneOff.PerReplicaCapacity, "off, the objective does not move a learned k2")
	assert.InDelta(t, 240*1250*0.026/(0.008+0.04*knee), noneOn.PerReplicaCapacity, 1, "no objective: the knee's fill")
}

// The planner prices decode by Little's law at the fill it answers: a rate
// holds rate x output x ITL(fill) requests there. The controller compares the
// KV its requests hold now with the KV a replica holds at that fill, so it
// must count the KV at today's ITL: a fleet at a quarter of the fill whose
// steps are twice as fast holds half the KV the same rate would hold at the
// fill. Priced at the fill's KV alone, the replica sold twice the rate the
// planner's reader gives it at the target, and the controller sized decode
// below the planner. A replica already at the fill is priced at it; one past
// it at more (its requests hold more KV today than they would there).
func TestDecodeAtPlannerFill_PricedAtTodaysResidence(t *testing.T) {
	line := itl.Model{A: 0.04, B: 0.008}
	assert.InDelta(t, 1.0, residenceScale(line, 0.6, 0.6), 1e-12, "at the fill: the fill's KV")
	assert.InDelta(t, 0.014/0.032, residenceScale(line, 0.15, 0.6), 1e-12, "below it: the KV the rate holds today")
	assert.InDelta(t, 0.036/0.032, residenceScale(line, 0.7, 0.6), 1e-12, "past it: more")
	assert.InDelta(t, 0.008/0.032, residenceScale(line, -1, 0.6), 1e-12, "a fill under 0 is read at 0")
	assert.InDelta(t, 0.048/0.032, residenceScale(line, 2, 0.6), 1e-12, "a fill over 1 is read at 1")
	assert.Equal(t, 1.0, residenceScale(itl.Model{}, 0.3, 0.6), "no line: unscaled")
	assert.Equal(t, 1.0, residenceScale(line, math.NaN(), 0.6), "no reading: unscaled")

	// Little's law on the planner's reader: the rate a replica holds at the
	// fill, priced as KV at today's ITL, is the KV that rate holds today: at
	// 36 ms, a fill of 0.7.
	const capTokens, kvReq, out = 376_480.0, 1250.0, 500.0
	cfg := tpotFillPolicy(36 * time.Millisecond)
	fill, _, ok := fillOK(plannerFill(fillDecode(line, cfg, capTokens, kvReq, out, 256), 0.036, 1))
	require.True(t, ok)
	require.InDelta(t, 0.7, fill, 1e-9, "premise")
	rate := fill * capTokens / kvReq / (out * line.ITLAt(fill))
	for _, now := range []float64{0.1, 0.3, 0.6} {
		heldToday := rate * out * line.ITLAt(now) * kvReq
		assert.InDelta(t, heldToday, fill*capTokens*residenceScale(line, now, fill), 1e-6, "fill now %v", now)
	}
}

// The k2 guard: while decode's saturation is recent (the saturated cycles
// just ended, or ended 29 minutes ago, inside the 30-minute window), the
// switch on prices v at the learned k2, exactly as off does, and the line
// says boundBy=k2-recent-saturation. The negative control is the 31-minute
// run in TestDecodeAtPlannerFill_ThroughAnalyze, which the fill prices.
func TestDecodeAtPlannerFill_RecentSaturationHoldsTheK2(t *testing.T) {
	const tpot = 32 * time.Millisecond
	for _, quiet := range []time.Duration{0, 29 * time.Minute} {
		off, _, offBounds := tpotFillRun(t, map[string]bool{SwitchDecodeAtPlannerFill: false}, domain.RoleDecode, tpot, quiet)
		require.Less(t, off.PerReplicaCapacity, 60_000.0, "premise: the learned k2 is under the TPOT fill: %+v", off)
		on, _, bounds := tpotFillRun(t, map[string]bool{SwitchDecodeAtPlannerFill: true}, domain.RoleDecode, tpot, quiet)
		assert.Equal(t, off.PerReplicaCapacity, on.PerReplicaCapacity, "quiet %v: priced at k2", quiet)
		assert.Equal(t, []string{boundK2RecentSaturation, boundK2RecentSaturation, boundK2RecentSaturation}, bounds,
			"quiet %v", quiet)
		assert.NotContains(t, offBounds, boundK2RecentSaturation, "off, the guard says nothing")
	}
}

// An aggregated variant is not priced at the fill: on and off agree.
func TestDecodeAtPlannerFill_OnlyDecode(t *testing.T) {
	off, _, _ := tpotFillRun(t, map[string]bool{SwitchDecodeAtPlannerFill: false}, domain.RoleBoth, 32*time.Millisecond, pastTheWindow)
	on, _, _ := tpotFillRun(t, map[string]bool{SwitchDecodeAtPlannerFill: true}, domain.RoleBoth, 32*time.Millisecond, pastTheWindow)
	assert.Equal(t, off.PerReplicaCapacity, on.PerReplicaCapacity)
}

// The guard's reading, a cycle at a time: no saturation, the fill prices v
// (none: planner fill); a busiest-rank queue at the threshold, or a
// preemption rate above zero, holds v at k1/k2 for the window and no longer,
// and only v, not a sibling decode variant; with the switch off nothing is
// recorded. The window is the policy's.
func TestDecodeAtPlannerFill_RecentDecodeSaturation(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	a := NewSaturationAnalyzer(capacity.NewStore())
	a.now = func() time.Time { return now }
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchDecodeAtPlannerFill: true}))
	cfg := tpotFillPolicy(32 * time.Millisecond)
	roles := map[string]string{"v": domain.RoleDecode, "w": domain.RoleDecode, "p": domain.RolePrefill}
	row := func(variant string, queue int, preempt float64) domain.ReplicaMetrics {
		rm := makeReplicaMetrics("p0", variant, 100_000, 376_480, 0, 1000, 500)
		rm.Ready = true
		rm.QueueLength = queue
		rm.PreemptionRate, rm.PreemptionRateKnown = preempt, true
		return rm
	}
	held := func(rows ...domain.ReplicaMetrics) map[string]bool {
		return a.recentDecodeSaturation("ns", "m", rows, roles, cfg)
	}

	assert.Empty(t, held(row("v", 4, 0), row("w", 0, 0)), "none: under the threshold, no preemption")
	c := fillGateCycle(t, map[string]bool{SwitchDecodeAtPlannerFill: true}, domain.RoleDecode, "", true)
	c.fillHeld = held(row("v", 0, 0))
	assert.Equal(t, plannerFillPrice{capacity: 225_888}, c.decodePlannerPrice(fillGateRowAt(0.6), 1250, 500, deploymentParams()),
		"none: the planner's fill")

	assert.Equal(t, map[string]bool{"v": true}, held(row("v", 5, 0), row("w", 0, 0)), "the queue at the threshold")
	c.fillHeld = held()
	assert.Equal(t, plannerFillPrice{heldBy: boundK2RecentSaturation},
		c.decodePlannerPrice(fillGateRow(), 1250, 500, deploymentParams()), "recent: k1/k2, and the line says why")
	assert.Equal(t, plannerFillPrice{}, c.decodePlannerPrice(fillGateRow(), 1250, 500, nil),
		"a replica the fill would not price is not labelled")
	now = now.Add(30 * time.Minute)
	assert.True(t, held()["v"], "30 minutes on: still inside the window")
	now = now.Add(time.Minute)
	assert.Empty(t, held(), "31 minutes on: past it")

	assert.Equal(t, map[string]bool{"w": true}, held(row("w", 0, 0.2)), "a preemption rate above zero")
	assert.NotContains(t, held(row("p", 50, 1)), "p", "prefill is not decode")
	notReady := row("v", 50, 1)
	notReady.Ready = false
	now = now.Add(time.Hour)
	assert.Empty(t, held(notReady), "a replica not Ready")

	short := *cfg
	short.AnalyzerTuning.PlannerRules.RecentSaturation = config.PolicyDuration(5 * time.Minute)
	a.recentDecodeSaturation("ns", "m", []domain.ReplicaMetrics{row("v", 5, 0)}, roles, &short)
	now = now.Add(6 * time.Minute)
	assert.Empty(t, a.recentDecodeSaturation("ns", "m", nil, roles, &short), "the policy's window")
	assert.True(t, a.recentDecodeSaturation("ns", "m", nil, roles, cfg)["v"], "the default window still holds it")

	off := NewSaturationAnalyzer(capacity.NewStore())
	assert.Nil(t, off.recentDecodeSaturation("ns", "m", []domain.ReplicaMetrics{row("v", 50, 1)}, roles, cfg))
	assert.Empty(t, off.decodeFillSaturatedAt, "switch off: nothing recorded")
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
