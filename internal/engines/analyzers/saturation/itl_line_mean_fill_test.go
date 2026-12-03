package saturation

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/settle/settlerow"
)

// itlOnlyKey is the one key the rig's tracker holds a window for.
func itlOnlyKey(t *testing.T, r *restartRig) string {
	t.Helper()
	lens := r.a.itlTracker.WindowLens()
	require.Len(t, lens, 1, "one ITL window")
	for k := range lens {
		return k
	}
	return ""
}

// itlCycleUnder is itlCycle with the policy's ITL band floor stated at
// floor, or left unstated at zero.
func itlCycleUnder(t *testing.T, r *restartRig, rows []domain.ReplicaMetrics, floor float64) map[learn.Reason]int64 {
	t.Helper()
	states := decodeVariants("v")
	roles := map[string]string{"v": domain.RoleDecode}
	r.tr.Observe(settleModel("test-ns", "test-model"), settlerow.Of(rows, roles), r.now)
	in := makeAnalyzerInput(rows, states)
	p, ok := in.Config.(*config.ScalingPolicy)
	require.True(t, ok)
	p.AnalyzerTuning.ITLBand.MinObservableK = floor
	_, err := r.a.Analyze(context.Background(), in)
	require.NoError(t, err)
	r.now = r.now.Add(restartCycle)
	reports := reportsOf(r.a.LearnerReports()["test-ns|test-model"], learn.ITL)
	require.Len(t, reports, 1, "one ITL report for the one decode variant")
	return reports[0].Counts
}

// On (SwitchITLLineMeanFillSEGate), a decode group of four engines is one
// reading, at its row's mean fill, in a window made under the slope's error
// gate; off (the negative control, and the constructor's default) each
// engine is a reading at its own fill, in the spread-gated window.
func TestITLLineMeanFillSEGate_AGroupIsOneReading(t *testing.T) {
	run := func(sw map[string]bool) (map[learn.Reason]int64, itl.KeyReadings) {
		r := itlRig(t, sw)
		var counts map[learn.Reason]int64
		for range 2 * itlSettleCycles {
			counts = itlCycle(t, r, itlGroupFleet()[:1])
		}
		return counts, r.a.itlTracker.Readings(itlOnlyKey(t, r))
	}
	onCounts, on := run(map[string]bool{SwitchITLLineMeanFillSEGate: true})
	offCounts, off := run(map[string]bool{SwitchITLLineMeanFillSEGate: false})
	ctorCounts, ctor := run(nil)
	assert.Equal(t, int64(1), onCounts["offered"], "on: the group's row, once")
	assert.Equal(t, int64(4), offCounts["offered"], "off: each of the four engines")
	require.NotEmpty(t, on.All)
	for _, o := range on.All {
		assert.InDelta(t, 0.45, o.K, 1e-9, "on: the group's mean fill")
	}
	assert.True(t, on.SlopeSEGate, "on: the window is the gate's")
	assert.False(t, off.SlopeSEGate, "off: the spread's window")
	assert.Equal(t, offCounts, ctorCounts, "the constructor's default is off")
	assert.Len(t, ctor.All, len(off.All), "the constructor's default is off")
}

// On, the band's floor is the gate's where the policy states none, and the
// policy's where it states one of its own: a group at a mean fill of 0.10 is
// a reading under no stated floor and under the default 0.15 written out (a
// recorded policy carries its defaults), and below the band under a stated
// 0.12. Off (the negative control) the default floor of 0.15 leaves every
// engine below it.
func TestITLLineMeanFillSEGate_TheFloorIsTheGatesUnlessStated(t *testing.T) {
	run := func(sw map[string]bool, floor float64) map[learn.Reason]int64 {
		r := itlRig(t, sw)
		var counts map[learn.Reason]int64
		for range 2 * itlSettleCycles {
			counts = itlCycleUnder(t, r, []domain.ReplicaMetrics{itlGroupAt("g0", 0.08, 0.10, 0.10, 0.12)}, floor)
		}
		return counts
	}
	on := map[string]bool{SwitchITLLineMeanFillSEGate: true}
	assert.Equal(t, int64(1), run(on, 0)["offered"], "on, no floor stated: 0.10 is in the band")
	assert.Equal(t, int64(1), run(on, config.DefaultITLMinObservableK)["offered"],
		"on, the default floor written out: 0.10 is in the band")
	assert.Equal(t, int64(1), run(on, 0.12)["below-band"], "on, a floor of 0.12 stated: below it")
	assert.Equal(t, int64(4), run(map[string]bool{SwitchITLLineMeanFillSEGate: false}, 0)["below-band"],
		"off: every engine below the default floor")
}
