package saturation

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A fill priced as a ceiling (atMost: the knee's edge not read) prices the
// replica only where it is under the k1/k2 figure, and never in its place
// above it; a fill priced at the edge replaces k1/k2 under k1, as before.
func TestWithPlannerFill_ACeilingIsTheStricterFigure(t *testing.T) {
	const k1, k12 = int64(1000), int64(600)
	for name, c := range map[string]struct {
		planner    plannerFillPrice
		capacity   int64
		bound      string
		pricedFill bool
	}{
		"a ceiling under k1/k2":      {plannerFillPrice{capacity: 400, atMost: true}, 400, boundPlannerFill, true},
		"a ceiling over k1/k2":       {plannerFillPrice{capacity: 800, atMost: true}, k12, "k2", false},
		"a fill over k1/k2":          {plannerFillPrice{capacity: 800}, 800, boundPlannerFill, true},
		"a fill over k1":             {plannerFillPrice{capacity: 1200}, k1, boundPlannerFill, true},
		"held by a guard":            {plannerFillPrice{heldBy: boundK2RecentSaturation}, k12, boundK2RecentSaturation, false},
		"no fill":                    {plannerFillPrice{}, k12, "k2", false},
		"a ceiling with a guard too": {plannerFillPrice{capacity: 800, atMost: true, heldBy: "x"}, k12, "k2", false},
	} {
		got, by, priced := withPlannerFill(k1, k12, "k2", c.planner)
		assert.Equal(t, c.capacity, got, name)
		assert.Equal(t, c.bound, by, name)
		assert.Equal(t, c.pricedFill, priced, name)
	}
}

// Through the cycle: a decode replica whose line's edge cannot be read
// (edgeUnreadDecode's line, error and tier) is priced as a ceiling at the
// knee's point, not refused to k1/k2.
func TestDecodeAtPlannerFill_AnUnreadEdgeReachesTheReplicaAsACeiling(t *testing.T) {
	d := edgeUnreadDecode(t)
	a := NewSaturationAnalyzer(capacity.NewStore())
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchDecodeAtPlannerFill: true}))
	cfg := &config.ScalingPolicy{KvCacheThreshold: 0.8, ScaleUpThreshold: 0.85, QueueLengthThreshold: 5}
	c := &cycle{a: a, input: domain.AnalyzerInput{Namespace: "ns", ModelID: "m"},
		cfg: cfg, rolesByVariant: map[string]string{"v": domain.RoleDecode},
		itlModels: map[string]itl.Model{"v": d.Line}, itlDistrust: map[string]string{"v": ""},
		itlLineError: map[string]float64{"v": d.FloorError},
		itlTier:      map[string]string{"v": whatif.TierPinnedB}}
	got := c.decodePlannerPrice(fillGateRowAt(0.2), 1250, 500, deploymentParams())
	assert.True(t, got.atMost, "a ceiling on k1/k2")
	assert.Positive(t, got.capacity, "priced at the knee's point")
	assert.Empty(t, got.heldBy)
}
