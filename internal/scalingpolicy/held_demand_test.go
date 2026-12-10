package scalingpolicy

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The figures are a decode variant of a P/D window replayed passive (the
// panel's controller replay): 11 replicas running, 5 published, a per-replica
// capacity of 7.9M tokens, and a load of 29.6M. A shape change then floors
// the role's demand at the scale-down boundary of the running supply,
// 0.70 x 11 x 7.9M = 60.9M, which prices a fresh target of 11.
const (
	pdCapacity = 7.9e6
	pdLoad     = 29.6e6
	pdRunning  = 11
)

// pdHeld is the decision of a cycle whose role demand a hold raised from
// load to the running count's floor.
func pdHeld(load float64) domain.VariantDecision {
	d := decisionFor(pdRunning, pdRunning, scaleDown*pdRunning*pdCapacity)
	d.PerReplicaCapacity = pdCapacity
	d.DemandBeforeHold, d.DemandHeld = load, true
	d.ScaleDownBoundary = scaleDown
	return d
}

// A hold keeps a count, it does not order one: at the published count the
// load is 0.75 of capacity, and the fresh target the hold priced, the
// running count, is not taken.
func TestHoldPublishedScaleDown_AHoldDoesNotOrderThePublishedCountBack(t *testing.T) {
	got, held := hold(pdHeld(pdLoad), 5, true)
	assert.True(t, held)
	assert.Equal(t, 5, got.TargetReplicas, "the hold's demand priced the running count; the load needs no more than published")
}

// Where the load at the published count is short, the order is what the
// load needs, not the running count the hold priced.
func TestHoldPublishedScaleDown_AShortLoadUnderAHoldOrdersWhatTheLoadNeeds(t *testing.T) {
	load := 0.90 * 5 * pdCapacity
	got, held := hold(pdHeld(load), 5, true)
	assert.True(t, held)
	assert.Equal(t, 6, got.TargetReplicas, "ceil(load / (capacity x scale-up threshold))")
	assert.Equal(t, domain.ActionScaleDown, got.Action, "6 is still under the 11 running")
	assert.Equal(t, stickyHeldReason, got.Reason())
}

// Without a hold the figure is TotalDemand, as before: a short published
// count lets the fresh target stand.
func TestHoldPublishedScaleDown_WithoutAHoldTheFreshTargetStands(t *testing.T) {
	d := pdHeld(pdLoad)
	d.DemandHeld, d.DemandBeforeHold = false, 0
	got, held := hold(d, 5, true)
	assert.False(t, held)
	assert.Equal(t, pdRunning, got.TargetReplicas)
}

// LoadDemand reads the figure from before the hold only where a hold raised
// it.
func TestLoadDemand(t *testing.T) {
	d := domain.VariantDecision{TotalDemand: 10}
	assert.InDelta(t, 10.0, d.LoadDemand(), 0)
	d.DemandBeforeHold = 4
	assert.InDelta(t, 10.0, d.LoadDemand(), 0, "no hold: DemandBeforeHold is not read")
	d.DemandHeld = true
	assert.InDelta(t, 4.0, d.LoadDemand(), 0)
	d.DemandBeforeHold = 0
	assert.InDelta(t, 0.0, d.LoadDemand(), 0, "a hold from no load at all")
	d.DemandBeforeHold = 12
	assert.InDelta(t, 10.0, d.LoadDemand(), 0, "never above TotalDemand")
}
