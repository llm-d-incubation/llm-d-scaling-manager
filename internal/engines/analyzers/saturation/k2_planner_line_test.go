package saturation

import (
	"context"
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

// plannerLineRun runs the itl rig with sw: 40 cycles of three steady replicas
// on 8 ms + 40 ms x k, so v fits its own line and never saturates, then one
// logged cycle. The TPOT objective is tpot, none at 0. It returns v's
// capacity on the last cycle and the boundBy of each
// replica-capacity-decision line that cycle logged.
func plannerLineRun(t *testing.T, sw map[string]bool, tpot time.Duration) (domain.VariantCapacity, []string) {
	t.Helper()
	r := itlRig(t, sw)
	r.a.capacityStore.Update("test-ns", "test-model", "v", capacity.Record{GpuCount: 1, EngineParams: deploymentParams(),
		LearnedFrom: "deployment"}, r.now)
	cycle := func(ctx context.Context, rows []domain.ReplicaMetrics) *domain.AnalyzerResult {
		states := decodeVariants("v")
		states[0].CurrentReplicas = len(rows)
		r.tr.Observe(settleModel("test-ns", "test-model"), settlerow.Of(rows, map[string]string{"v": domain.RoleDecode}), r.now)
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
	return res.VariantCapacities[0], bounds
}

// On the variant's own line, the hold is the planner's fill as
// SwitchDecodeAtPlannerFill reads it, and it only lowers: v is priced at
// min(the k1/k2 price, the fill's KV). The k2's own ITL bound
// (SwitchK2BatchAtITLTarget) is off here, so the k1/k2 price is the derived
// k2 unbounded: at 16 ms the planner's fill is under it and holds every
// replica, boundBy=planner-line; at 48 ms the hold changes nothing. With no
// TPOT objective there is no hold. Off (the negative control) is the k1/k2
// price. With the ITL bound on, as shipped, the bound already holds v at
// or under the planner's fill on a line of its own, and the hold is the
// minimum of the two.
func TestK2BatchAtPlannerLine_HoldsAtThePlannersFill(t *testing.T) {
	for _, bounded := range []bool{false, true} {
		for _, tpot := range []time.Duration{16 * time.Millisecond, 48 * time.Millisecond, 0} {
			sw := func(fill, hold bool) map[string]bool {
				return map[string]bool{SwitchK2BatchAtITLTarget: bounded, SwitchDecodeAtPlannerFill: fill, SwitchK2BatchAtPlannerLine: hold}
			}
			off, offBounds := plannerLineRun(t, sw(false, false), tpot)
			fill, _ := plannerLineRun(t, sw(true, false), tpot)
			held, heldBounds := plannerLineRun(t, sw(false, true), tpot)
			assert.NotContains(t, offBounds, boundPlannerLine, "bounded %v tpot %v: off holds nothing", bounded, tpot)
			if tpot == 0 {
				assert.Equal(t, off.PerReplicaCapacity, held.PerReplicaCapacity, "no objective: no hold")
				continue
			}
			assert.InDelta(t, min(off.PerReplicaCapacity, fill.PerReplicaCapacity), held.PerReplicaCapacity, 1,
				"bounded %v tpot %v: min(k1/k2, the planner's fill)", bounded, tpot)
			assert.LessOrEqual(t, held.PerReplicaCapacity, off.PerReplicaCapacity, "bounded %v tpot %v: never raised", bounded, tpot)
			if !bounded && tpot == 16*time.Millisecond {
				require.Less(t, fill.PerReplicaCapacity, off.PerReplicaCapacity, "premise: the fill is under the k1/k2 price")
				assert.Equal(t, []string{boundPlannerLine, boundPlannerLine, boundPlannerLine}, heldBounds)
			}
		}
	}
}

// With SwitchDecodeAtPlannerFill on as well, that switch prices the replica
// as it does alone: the hold adds nothing.
func TestK2BatchAtPlannerLine_TheFillSwitchWins(t *testing.T) {
	fill, _ := plannerLineRun(t, map[string]bool{SwitchDecodeAtPlannerFill: true}, 48*time.Millisecond)
	both, _ := plannerLineRun(t, map[string]bool{SwitchDecodeAtPlannerFill: true, SwitchK2BatchAtPlannerLine: true}, 48*time.Millisecond)
	assert.Equal(t, fill.PerReplicaCapacity, both.PerReplicaCapacity)
}

// lineCycle is a cycle of a decode variant v with a TPOT objective of tpot.
func lineCycle(a *SaturationAnalyzer, tpot time.Duration) *cycle {
	in := makeAnalyzerInput(nil, decodeVariants("v"))
	cfg := in.Config.(*config.ScalingPolicy)
	if tpot > 0 {
		tpotPolicy(cfg, tpot)
	}
	return &cycle{a: a, cfg: cfg, input: in, rolesByVariant: map[string]string{"v": domain.RoleDecode}}
}

// narrowReadings are readings on 8 ms + 40 ms x k over a fill too narrow
// for the full fit (0.16 to 0.22), as a production decode reads.
func narrowReadings() []itl.Observation {
	out := make([]itl.Observation, 0, 12)
	for i := range 12 {
		k := 0.16 + 0.005*float64(i)
		out = append(out, itl.Observation{K: k, ITLSec: 0.008 + 0.04*k})
	}
	return out
}

// Which line the hold reads: the variant's own where k2 may be held at it;
// the planner's fallback line where it fitted none, or one on the default
// intercept; none for a line the controller distrusts for another reason, for
// a role other than decode, or with no TPOT objective.
func TestK2BatchAtPlannerLine_TheLineIsThePlanners(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchK2BatchAtPlannerLine: true}))
	readings := narrowReadings()
	own := itl.Model{A: 0.04, B: 0.008}

	c := lineCycle(a, 20*time.Millisecond)
	c.notePlannerLine("v", own, itl.Reading{Model: own, Tier: itl.TierOLS}, readings)
	require.Contains(t, c.plannerLines, "v")
	assert.Equal(t, own, c.plannerLines["v"].model, "a trusted line of its own")
	assert.Equal(t, whatif.TierOLS, c.plannerLines["v"].tier)

	want, ok := itl.FallbackLine(itl.Observation{}, readings)
	require.True(t, ok, "premise: the readings give a fallback line")
	c = lineCycle(a, 20*time.Millisecond)
	c.notePlannerLine("v", itl.Model{}, itl.Reading{}, readings)
	require.Contains(t, c.plannerLines, "v")
	assert.Equal(t, want.Model, c.plannerLines["v"].model, "no line of its own: the fallback line")
	assert.Equal(t, whatif.TierFallback, c.plannerLines["v"].tier)
	assert.Equal(t, itl.LineError(readings, want.Model), c.plannerLines["v"].floorErr)

	onDefault := itl.Model{A: 0.04, B: itl.DefaultBaselineSec}
	c = lineCycle(a, 20*time.Millisecond)
	c.notePlannerLine("v", onDefault, itl.Reading{Model: onDefault, Tier: itl.TierPinnedB}, readings)
	assert.Equal(t, whatif.TierFallback, c.plannerLines["v"].tier, "a line on the default intercept: the fallback")

	c = lineCycle(a, 20*time.Millisecond)
	c.notePlannerLine("v", own, itl.Reading{Model: own, Tier: itl.TierOLS, AboveBandFit: true}, readings)
	assert.NotContains(t, c.plannerLines, "v", "a line distrusted for another reason: no hold")

	c = lineCycle(a, 20*time.Millisecond)
	c.notePlannerLine("v", itl.Model{}, itl.Reading{}, readings[:1])
	assert.NotContains(t, c.plannerLines, "v", "too few readings for a fallback: no hold")

	c = lineCycle(a, 0)
	c.notePlannerLine("v", own, itl.Reading{Model: own, Tier: itl.TierOLS}, readings)
	assert.NotContains(t, c.plannerLines, "v", "no TPOT objective: no hold")

	c = lineCycle(a, 20*time.Millisecond)
	c.rolesByVariant["v"] = domain.RolePrefill
	c.notePlannerLine("v", own, itl.Reading{Model: own, Tier: itl.TierOLS}, readings)
	assert.NotContains(t, c.plannerLines, "v", "not decode")

	off := NewSaturationAnalyzer(capacity.NewStore())
	c = lineCycle(off, 20*time.Millisecond)
	c.notePlannerLine("v", own, itl.Reading{Model: own, Tier: itl.TierOLS}, readings)
	assert.Nil(t, c.plannerLines, "off: nothing kept")
}

// The hold only lowers.
func TestK2BatchAtPlannerLine_OnlyLowers(t *testing.T) {
	c, b := heldAtPlannerLine(1000, "k1-memory", plannerFillPrice{capacity: 400, hold: true})
	assert.Equal(t, int64(400), c)
	assert.Equal(t, boundPlannerLine, b)
	c, b = heldAtPlannerLine(1000, "k1-memory", plannerFillPrice{capacity: 4000, hold: true})
	assert.Equal(t, int64(1000), c, "above the price: no change")
	assert.Equal(t, "k1-memory", b)
	c, _ = heldAtPlannerLine(1000, "k1-memory", plannerFillPrice{capacity: 0, hold: true})
	assert.Equal(t, int64(1000), c, "no fill: no change")
	c, _ = heldAtPlannerLine(1000, "k1-memory", plannerFillPrice{capacity: 400})
	assert.Equal(t, int64(1000), c, "not a hold")
}

// The switch is off from the constructor.
func TestK2BatchAtPlannerLine_OffFromTheConstructor(t *testing.T) {
	fields := NewSaturationAnalyzer(capacity.NewStore()).switchFields()
	require.Contains(t, fields, SwitchK2BatchAtPlannerLine)
	assert.False(t, *fields[SwitchK2BatchAtPlannerLine])
}
