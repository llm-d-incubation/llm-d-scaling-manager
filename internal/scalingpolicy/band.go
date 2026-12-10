package scalingpolicy

import (
	"fmt"
	"math"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// bandStepName is the pipeline step HoldPublishedBand records.
const bandStepName = "published-band"

// bandReason is the decision reason a count held in the band carries,
// constant for the reason stickyReason gives.
const bandReason = "held the published count: utilization at it stays inside the band between the scale-down boundary and the scale-up threshold"

// HoldPublishedBand is the optimizer's hysteresis anchored at the count last
// published rather than at the count running: the published count stands
// while the demand at it stays inside the band, and a fresh target replaces
// it only where the published count is short (the load's demand at it over
// the scale-up threshold) or has room to release (the demand at it, holds
// included, under the scale-down boundary).
//
// The optimizer's own band is anchored at the running count. Where the
// fleet follows what is published the two meet within the actuator's window,
// and the band holds the fleet. Where it does not -- a passive model, which
// publishes what it would order and orders nothing, or a fleet held by
// something else -- every cycle's target is decided against a running count
// the target never reaches: a target under the running count is the release
// target of that cycle's demand, so the published count follows each
// cycle's demand down and back up, with no band at all. On a P/D window at a
// steady 5-7 req/s the passive suggestion reversed 20 times an hour on decode.
//
// It is HoldPublishedScaleDown made two-sided, and takes its place where it
// is on:
//
//   - a fresh target above the published count is taken where the load's
//     demand (VariantDecision.LoadDemand: not a hold's, which keeps a count
//     rather than orders one) at the published count reaches the scale-up
//     threshold, at the count that demand needs, never more than the fresh
//     target;
//   - a fresh target under it is taken where the demand at the published
//     count, holds included, is under the scale-down boundary;
//   - otherwise the published count stands.
//
// Inert, as HoldPublishedScaleDown is, without a fresh published value, one
// under the variant's floor or over its ceiling, a decision with no figures
// to price the published count (a path that did not go through the
// optimizer's decision builder, or a figure that is not finite), a target
// the utilization-share ledger owns or a GPU limiter bound. Reports whether
// it changed the decision.
func HoldPublishedBand(d domain.VariantDecision, published int, publishedAt time.Time, havePublished bool, maxAge time.Duration, now time.Time) (domain.VariantDecision, bool) {
	if !havePublished || published <= 0 || d.TargetReplicas == published {
		return d, false
	}
	if now.Sub(publishedAt) > maxAge {
		return d, false
	}
	if d.MinReplicas != nil && published < *d.MinReplicas || d.MaxReplicas != nil && published > *d.MaxReplicas {
		return d, false
	}
	up, down := d.ScaleUpThreshold, d.ScaleDownBoundary
	if !(d.PerReplicaCapacity > 0) || math.IsInf(d.PerReplicaCapacity, 1) ||
		!(up > 0) || math.IsInf(up, 1) || !(down > 0) || !(down < up) ||
		!(d.TotalDemand >= 0) || math.IsInf(d.TotalDemand, 1) || !(d.LoadDemand() >= 0) {
		return d, false
	}
	if d.ReasonCategory() == domain.DecisionReasonUtilizationShare || d.WasLimited {
		return d, false
	}
	supply := float64(published) * d.PerReplicaCapacity
	fresh := d.TargetReplicas
	if fresh > published {
		load := d.LoadDemand() / supply
		if load >= up {
			need := int(math.Ceil(d.LoadDemand() / (d.PerReplicaCapacity * up)))
			if need >= fresh || need <= published {
				return d, false
			}
			d.TargetReplicas = need
			d.SetDecisionReason(actionFor(need, d.CurrentReplicas), d.ReasonCategory(), d.Reason())
			d.AddDecisionStep(bandStepName, fmt.Sprintf(
				"published %d is short (utilization %.2f at or over the scale-up threshold %.2f): %d, what the load needs, not the fresh target of %d",
				published, load, up, need, fresh), true)
			return d, true
		}
		d.TargetReplicas = published
		d.SetDecisionReason(actionFor(published, d.CurrentReplicas), d.ReasonCategory(), bandReason)
		d.AddDecisionStep(bandStepName, fmt.Sprintf(
			"held the published %d against a fresh target of %d: utilization at %d would be %.2f, under the scale-up threshold %.2f",
			published, fresh, published, load, up), true)
		return d, true
	}
	held := d.TotalDemand / supply
	if held < down {
		return d, false
	}
	d.TargetReplicas = published
	d.SetDecisionReason(actionFor(published, d.CurrentReplicas), d.ReasonCategory(), bandReason)
	d.AddDecisionStep(bandStepName, fmt.Sprintf(
		"held the published %d against a fresh target of %d: utilization at %d would be %.2f, at or over the scale-down boundary %.2f",
		published, fresh, published, held, down), true)
	return d, true
}

// actionFor is the action that moves current replicas to target.
func actionFor(target, current int) domain.SaturationAction {
	switch {
	case target > current:
		return domain.ActionScaleUp
	case target < current:
		return domain.ActionScaleDown
	}
	return domain.ActionNoChange
}
