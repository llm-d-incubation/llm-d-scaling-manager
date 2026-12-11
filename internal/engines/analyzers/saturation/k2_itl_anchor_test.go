package saturation

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// anchorCycle is fillGateCycle's decode line, 8 ms + 40 ms x k, with the
// TPOT bound on, two Ready replicas of v at a mean ITL fill of k0, and the
// router's mean TPOT measured at measured seconds (none at 0).
func anchorCycle(t *testing.T, k0, measured float64) *cycle {
	t.Helper()
	c := fillGateCycle(t, map[string]bool{SwitchK2BatchAtITLTarget: true}, domain.RoleDecode, "", true)
	for _, name := range []string{"p0", "p1"} {
		rm := fillGateRow()
		rm.PodName, rm.Ready = name, true
		rm.KvUsageMean, rm.KvUsageMeanKnown = k0, true
		rm.KvCacheUsage, rm.KvCacheUsageKnown = k0, true
		c.input.ReplicaMetrics = append(c.input.ReplicaMetrics, rm)
	}
	if measured > 0 {
		c.input.RouterLatency = &domain.RouterLatency{TPOTSumRate: 10 * measured, TPOTCountRate: 10}
	}
	return c
}

// At a TPOT target set to the router's measurement at the fleet that runs,
// the bound holds a replica at the fill that fleet runs at, whatever the
// line reads there: the controller asks for the fleet that met the target,
// as the planner does (whatifapi Knobs.TPOTScale). The line reads 28 ms at
// 0.5 where the router measured 24 ms; read as fitted it put the bound at
// 0.4, a quarter more replicas than met 24 ms. A fleet slower than its line
// (32 ms measured at 0.5) is held at 0.5 at a 32 ms target, under the 0.6
// the line gives.
func TestK2ITLBound_HeldToTheMeasurementAtTheFleetThatRuns(t *testing.T) {
	b := anchorCycle(t, 0.5, 0.024).k2ITLBoundAt("v", 0.024)
	require.True(t, b.applies(), "%+v", b)
	assert.InDelta(t, 0.5, b.fill, 1e-9, "the fill the fleet met 24 ms at")

	b = anchorCycle(t, 0.5, 0.032).k2ITLBoundAt("v", 0.032)
	require.True(t, b.applies(), "%+v", b)
	assert.InDelta(t, 0.5, b.fill, 1e-9, "a fleet slower than its line is held where it measures the target")

	// A looser target moves along the anchored line: 24 ms at 0.5 on
	// 8 ms + 40 ms x k scales it by 24/28, so 30 ms is met at
	// (30 x 28/24 - 8) / 40.
	b = anchorCycle(t, 0.5, 0.024).k2ITLBoundAt("v", 0.030)
	assert.InDelta(t, (0.030*28/24-0.008)/0.04, b.fill, 1e-9)
}

// The line stands as fitted where the measurement is not the line's: no
// router TPOT, a second decode variant serving (the router's TPOT is a
// blend), no fill an ITL reading pairs with, or a fill outside the band.
func TestK2ITLBound_AsFittedWhereTheMeasurementIsNotTheLines(t *testing.T) {
	const asFitted = 0.4 // (24 - 8) / 40
	at := func(c *cycle) float64 {
		b := c.k2ITLBoundAt("v", 0.024)
		require.True(t, b.applies(), "%+v", b)
		return b.fill
	}
	assert.InDelta(t, asFitted, at(anchorCycle(t, 0.5, 0)), 1e-9, "no router TPOT")

	c := anchorCycle(t, 0.5, 0.024)
	c.rolesByVariant["w"] = domain.RoleDecode
	w := fillGateRow()
	w.VariantName, w.PodName, w.Ready = "w", "q0", true
	c.input.ReplicaMetrics = append(c.input.ReplicaMetrics, w)
	assert.InDelta(t, asFitted, at(c), 1e-9, "a second decode variant serving")

	c = anchorCycle(t, 0.5, 0.024)
	for i := range c.input.ReplicaMetrics {
		c.input.ReplicaMetrics[i].KvUsageMeanKnown = false
	}
	assert.InDelta(t, asFitted, at(c), 1e-9, "no fill read")

	_, hi := c.cfg.ITLBand()
	assert.InDelta(t, asFitted, at(anchorCycle(t, min(hi+0.05, 1), 0.024)), 1e-9, "a fill over the band")
}

// The bound is set against demand charged at the minute's peak fill, and the
// line is read on the minute's mean: anchored, the KV a replica is allowed
// at the bound is the fill's times the fleet's peak over its mean, so a
// fleet at the measured TPOT is charged at the bound what it holds.
func TestK2ITLBound_AnchoredAtTheFillTheDemandIsCharged(t *testing.T) {
	c := anchorCycle(t, 0.5, 0.024)
	for i := range c.input.ReplicaMetrics {
		c.input.ReplicaMetrics[i].KvCacheUsage = 0.6
	}
	b := c.k2ITLBoundAt("v", 0.024)
	require.True(t, b.applies(), "%+v", b)
	assert.InDelta(t, 0.5, b.fill, 1e-9)
	assert.InDelta(t, 0.6*376_480, b.kvAt(376_480), 1e-6, "the KV the fleet is charged at its measured TPOT")

	// Read as fitted, the fill's own KV.
	b = anchorCycle(t, 0.5, 0).k2ITLBoundAt("v", 0.024)
	assert.InDelta(t, 0.4*376_480, b.kvAt(376_480), 1e-6)
}
