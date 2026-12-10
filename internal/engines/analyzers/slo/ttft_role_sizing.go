package slo

import (
	"math"

	"github.com/go-logr/logr"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchTTFTSizesDecode is the replay switch for role-aware TTFT sizing
// (docs/plans/engine/router-config-gate.md, stage 3): on, a model of one
// prefill and one decode variant is sized from both sides of its TTFT
// target. The TTFT is a prefill part and a decode part (the decode gate,
// the decode EPP's queue, the decode admission), each moved only by its
// own role's count, and the target is split where the GPUs cost least
// (whatif.SizeRoles): the least-cost pair of counts that meets it, a role
// shrunk below its running count only where every corner of the band
// meets too. Decode is never asked under what its own figures need.
//
// The binding role grows first: where the pair grows one role and shrinks
// the other (a rebalance), the shrinking role is held at its running count
// until the grown role's new pods are Ready, and asked down only then.
// The decision is read from the Ready counts every cycle, so it holds no
// state.
//
// Off from the constructor; only SetSwitchesForReplay turns it on. The
// analyzer only observes, so on it moves no replica count either: it moves
// this analyzer's per-role demand and target series, as
// SwitchTTFTSizesPrefill does, and replaces that switch's prefill ask where
// both are on. The planner's --ttft-sizes-decode prices the same pair
// through the same code.
const SwitchTTFTSizesDecode = "slo-ttft-sizes-decode"

// roleInputs is what the model's one prefill variant was priced from, for
// sizeRoles.
type roleInputs struct {
	in              ttftInputs
	rate            float64
	target          whatif.TTFTTarget
	prefill, decode string
}

// roleAsk is sizeRoles' decision.
type roleAsk struct {
	sizing whatif.RoleSizing
	// publish is the pair asked this cycle: the sizing's ask, with the
	// shrinking role of a rebalance at its running count until the grown
	// role's pods serve. held names that role, "" with none.
	publish whatif.RoleCounts
	held    string
}

// decideRoles is the pair r asks for at running and Ready counts ready,
// decode's own need decodeNeed (0 unread: then decode never shrinks); false
// where no pair meets or a role's GPUs are unread.
func decideRoles(r *roleInputs, running whatif.RoleCounts, decodeNeed int, gpus whatif.RoleCosts) (roleAsk, bool) {
	if r == nil || r.in.decode == nil || running.Prefill < 1 || running.Decode < 1 {
		return roleAsk{}, false
	}
	floor := whatif.RoleCounts{Prefill: 1, Decode: decodeNeed}
	if decodeNeed < 1 {
		floor.Decode = running.Decode
	}
	q := whatif.RoleSizingQuestion{
		FleetAt: func(n whatif.RoleCounts) whatif.TTFTFleet {
			fl, _ := ttftFleet(r.in, n.Prefill)
			d := *r.in.decode
			d.Replicas = n.Decode
			fl.Decode = &d
			return fl
		},
		Rate: r.rate, Target: r.target, Current: running, Floor: floor,
		// The bound prefillAsk searches, on either role.
		Max: whatif.RoleCounts{Prefill: maxPrefillAskFactor * running.Prefill,
			Decode: maxPrefillAskFactor * max(running.Decode, floor.Decode)},
		Costs: gpus,
	}
	sizing, ok := whatif.SizeRoles(q)
	if !ok {
		return roleAsk{}, false
	}
	out := roleAsk{sizing: sizing, publish: sizing.Ask}
	if rb := sizing.Rebalance; rb != nil {
		switch {
		case rb.Grow == domain.RoleDecode && running.Decode < sizing.Ask.Decode:
			out.publish.Prefill, out.held = running.Prefill, domain.RolePrefill
		case rb.Grow == domain.RolePrefill && running.Prefill < sizing.Ask.Prefill:
			out.publish.Decode, out.held = running.Decode, domain.RoleDecode
		}
	}
	return out, true
}

// decodeNeedOf is the count decode's own capacity figure asks for: its
// demand over its per-replica capacity, rounded up; 0 where either is
// unread.
func decodeNeedOf(vc *domain.VariantCapacity) int {
	if vc == nil || !(vc.TotalDemand > 0) || !(vc.PerReplicaCapacity > 0) ||
		!whatif.Finite(vc.TotalDemand) || !whatif.Finite(vc.PerReplicaCapacity) {
		return 0
	}
	if vc.SizedReplicas > 0 {
		return vc.SizedReplicas
	}
	return int(math.Ceil(vc.TotalDemand/vc.PerReplicaCapacity - 1e-9))
}

// sizeRoles sets the prefill and decode variants' capacities from the
// pair decideRoles asks for: prefill in requests per second, the arrival
// rate over its count, as sizePrefill does; decode in its own tokens, its
// demand over its count, and only where the pair asks decode above its own
// need, its running count where that is unread (the TTFT binds there, its
// band holds it, or a rebalance does). Each is a count
// (SizedReplicas) the composite scales the variant to.
func sizeRoles(logger logr.Logger, input domain.AnalyzerInput, result *domain.AnalyzerResult, r *roleInputs, fleet fleetReading) {
	if r == nil || !(r.rate > 0) || !whatif.Finite(r.rate) {
		return
	}
	var pvc, dvc *domain.VariantCapacity
	for i := range result.VariantCapacities {
		vc := &result.VariantCapacities[i]
		switch {
		case vc.VariantName == r.prefill && domain.CanonicalRole(vc.Role) == domain.RolePrefill:
			pvc = vc
		case vc.VariantName == r.decode && domain.CanonicalRole(vc.Role) == domain.RoleDecode:
			dvc = vc
		}
	}
	var gpus whatif.RoleCosts
	for _, vs := range fleet.variants {
		switch vs.VariantName {
		case r.prefill:
			gpus.Prefill = float64(vs.GPUsPerReplica)
		case r.decode:
			gpus.Decode = float64(vs.GPUsPerReplica)
		}
	}
	running := whatif.RoleCounts{Prefill: fleet.ready[r.prefill], Decode: fleet.ready[r.decode]}
	need := decodeNeedOf(dvc)
	ask, ok := decideRoles(r, running, need, gpus)
	log := logger.V(logging.VERBOSE)
	if log.Enabled() {
		reason := ""
		if ask.sizing.Rebalance != nil {
			reason = ask.sizing.Rebalance.Reason
		}
		log.Info("slo-ttft-roles", "modelID", input.ModelID, "namespace", input.Namespace,
			"prefillVariant", r.prefill, "decodeVariant", r.decode, "sized", ok, "rate", r.rate,
			"runningPrefill", running.Prefill, "runningDecode", running.Decode, "decodeNeed", need,
			"prefillGPUs", gpus.Prefill, "decodeGPUs", gpus.Decode,
			"askPrefill", ask.sizing.Ask.Prefill, "askDecode", ask.sizing.Ask.Decode,
			"publishPrefill", ask.publish.Prefill, "publishDecode", ask.publish.Decode,
			"binding", ask.sizing.Binding, "held", ask.held, "heldByBand", ask.sizing.HeldByBand, "rebalance", reason)
	}
	if !ok {
		return
	}
	if pvc != nil && ask.publish.Prefill > 0 {
		pvc.TotalDemand = r.rate
		pvc.PerReplicaCapacity = r.rate / float64(ask.publish.Prefill)
		pvc.SizedReplicas = ask.publish.Prefill
		pvc.Reason = reasonTTFTSized
		if pvc.ObservedReplicas > 0 {
			pvc.Utilization = pvc.TotalDemand / (float64(pvc.ObservedReplicas) * pvc.PerReplicaCapacity)
		}
		if result.RoleDemand == nil {
			result.RoleDemand = map[string]float64{}
		}
		result.RoleDemand[domain.RolePrefill] = r.rate
	}
	// Unread, decode's need is its running count (decideRoles' floor).
	if need < 1 {
		need = running.Decode
	}
	if dvc != nil && ask.publish.Decode > need && dvc.TotalDemand > 0 && whatif.Finite(dvc.TotalDemand) {
		dvc.PerReplicaCapacity = dvc.TotalDemand / float64(ask.publish.Decode)
		dvc.SizedReplicas = ask.publish.Decode
		dvc.Reason = reasonTTFTSized
		if dvc.ObservedReplicas > 0 {
			dvc.Utilization = dvc.TotalDemand / (float64(dvc.ObservedReplicas) * dvc.PerReplicaCapacity)
		}
	}
}
