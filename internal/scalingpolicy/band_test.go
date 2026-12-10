package scalingpolicy

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// band calls HoldPublishedBand with a value published just now.
func band(d domain.VariantDecision, published int) (domain.VariantDecision, bool) {
	now := time.Now()
	return HoldPublishedBand(d, published, now.Add(-time.Second), true, DefaultMaxAge, now)
}

// bandDecision is a decision at demand, its fresh target fresh, running
// current, priced with the shipped thresholds.
func bandDecision(current, fresh int, demand float64) domain.VariantDecision {
	d := decisionFor(current, fresh, demand)
	d.PerReplicaCapacity = pdCapacity
	d.ScaleDownBoundary = scaleDown
	return d
}

// A passive suggestion follows each cycle's demand down and back up when
// the band is anchored at a running count it never reaches; anchored at the
// published count, a demand that stays inside the band at it keeps it.
func TestHoldPublishedBand_APassiveSuggestionHoldsInsideTheBand(t *testing.T) {
	// The release target of each cycle's demand at 11 running: demand
	// moving 0.72-0.82 of six replicas' capacity.
	demands := []float64{0.80, 0.72, 0.82, 0.74, 0.79, 0.73, 0.81}
	published := 6
	for i, u := range demands {
		demand := u * 6 * pdCapacity
		fresh := releaseTarget(demand)
		got, _ := band(bandDecision(pdRunning, fresh, demand), published)
		assert.Equal(t, 6, got.TargetReplicas, "cycle %d: utilization %.2f at 6 is inside the band", i, u)
		published = got.TargetReplicas
	}
	// The stateless release target moves between 6 and 7 on the same demand.
	assert.Equal(t, 6, releaseTarget(0.72*6*pdCapacity))
	assert.Equal(t, 7, releaseTarget(0.82*6*pdCapacity))
}

// releaseTarget is the optimizer's release target at its quarter-band.
func releaseTarget(demand float64) int {
	rel := scaleDown + (scaleUp-scaleDown)/4
	n := int(demand / (rel * pdCapacity))
	if float64(n)*rel*pdCapacity < demand {
		n++
	}
	return n
}

func TestHoldPublishedBand_ShortAtThePublishedCountOrdersWhatTheLoadNeeds(t *testing.T) {
	demand := 0.95 * 6 * pdCapacity
	got, held := band(bandDecision(pdRunning, pdRunning, demand), 6)
	assert.True(t, held)
	assert.Equal(t, 7, got.TargetReplicas, "ceil(0.95 x 6 / 0.85)")
	// A fresh target under what the load needs stands: it is the lower.
	got, held = band(bandDecision(pdRunning, 7, 1.2*6*pdCapacity), 6)
	assert.False(t, held)
	assert.Equal(t, 7, got.TargetReplicas)
}

func TestHoldPublishedBand_ReleasesUnderTheBoundary(t *testing.T) {
	demand := 0.60 * 6 * pdCapacity
	got, held := band(bandDecision(pdRunning, releaseTarget(demand), demand), 6)
	assert.False(t, held)
	assert.Equal(t, 5, got.TargetReplicas)
}

// A hold is read as a count to keep: it holds the published count against a
// release, and does not order past it.
func TestHoldPublishedBand_AHoldKeepsButDoesNotOrder(t *testing.T) {
	d := pdHeld(pdLoad)
	got, held := band(d, 5)
	assert.True(t, held)
	assert.Equal(t, 5, got.TargetReplicas)
	d = pdHeld(0.3 * 5 * pdCapacity)
	d.TargetReplicas = 4
	got, held = band(d, 5)
	assert.True(t, held, "the held demand at 5 is over the boundary: no release")
	assert.Equal(t, 5, got.TargetReplicas)
}

// In active mode the published count is where the fleet is going: a fresh
// target creeping above it on demand inside the band at it is held, as the
// sticky scale-down holds one mid-descent, and the scale-up a demand over the
// threshold at it needs is not.
func TestHoldPublishedBand_ActiveFleet(t *testing.T) {
	got, held := band(bandDecision(6, 7, 0.83*6*pdCapacity), 6)
	assert.True(t, held)
	assert.Equal(t, 6, got.TargetReplicas)
	assert.Equal(t, domain.ActionNoChange, got.Action)
	got, held = band(bandDecision(6, 8, 1.3*6*pdCapacity), 6)
	assert.False(t, held, "ceil(1.3 x 6 / 0.85) = 10 is over the fresh 8: the fresh target stands")
	assert.Equal(t, 8, got.TargetReplicas)
}

func TestHoldPublishedBand_Inert(t *testing.T) {
	d := bandDecision(pdRunning, 5, 0.75*6*pdCapacity)
	now := time.Now()
	for name, c := range map[string]struct {
		d         domain.VariantDecision
		published int
		at        time.Time
		have      bool
	}{
		"no published value":    {d, 6, now, false},
		"published zero":        {d, 0, now, true},
		"a stale published one": {d, 6, now.Add(-2 * DefaultMaxAge), true},
		"no capacity":           {func() domain.VariantDecision { x := d; x.PerReplicaCapacity = 0; return x }(), 6, now, true},
		"no boundary":           {func() domain.VariantDecision { x := d; x.ScaleDownBoundary = 0; return x }(), 6, now, true},
		"an inverted band":      {func() domain.VariantDecision { x := d; x.ScaleDownBoundary = 0.9; return x }(), 6, now, true},
		"a limited target":      {func() domain.VariantDecision { x := d; x.WasLimited = true; return x }(), 6, now, true},
		"under a raised floor":  {func() domain.VariantDecision { x := d; f := 7; x.MinReplicas = &f; return x }(), 6, now, true},
		"over a lowered ceiling": {func() domain.VariantDecision {
			x := d
			c := 5
			x.MaxReplicas = &c
			return x
		}(), 6, now, true},
	} {
		got, held := HoldPublishedBand(c.d, c.published, c.at, c.have, DefaultMaxAge, now)
		assert.False(t, held, name)
		assert.Equal(t, c.d.TargetReplicas, got.TargetReplicas, name)
	}
}
