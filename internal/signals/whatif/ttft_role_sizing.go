package whatif

import (
	"fmt"
	"strconv"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// Role-aware TTFT sizing (docs/plans/engine/router-config-gate.md, stage 3;
// the slo analyzer's slo-ttft-sizes-decode and the planner's
// --ttft-sizes-decode). A P/D request's TTFT is a prefill part (the prefill
// queue and compute, the pull) and a decode part (the decode gate, the
// decode EPP's queue, the decode admission): each role's count moves only
// its own part. The target is split between the two where the GPUs cost
// least: of every pair of counts the fleet prices under the target, the one
// whose pods hold the fewest GPUs. A role is shrunk below its running count
// only where the pair still meets the target at every corner of its band
// (bandFleets): the slack is beyond the band, not inside it.
//
// It prices; it orders nothing. The controller grows the binding role first
// and shrinks the other only once the grown pods serve; the planner reports
// the pair and any rebalance with its reason.

// RoleCounts is a P/D fleet's pod count per role.
type RoleCounts struct {
	Prefill, Decode int
}

// RoleCosts is what one pod of each role costs, GPUs per pod.
type RoleCosts struct {
	Prefill, Decode float64
}

// cost is the GPUs the counts hold.
func (c RoleCosts) cost(n RoleCounts) float64 {
	return float64(n.Prefill)*c.Prefill + float64(n.Decode)*c.Decode
}

// RoleSizingQuestion is what SizeRoles searches.
type RoleSizingQuestion struct {
	// FleetAt is the fleet priced at a pair of counts: the caller's own
	// builder, so f, the shares and the decode gate move with the count as
	// they do on its every other figure.
	FleetAt func(RoleCounts) TTFTFleet
	// Rate is the model's arrival rate, requests/s, and Target the TTFT
	// objective.
	Rate   float64
	Target TTFTTarget
	// Current is the running pair. Floor is the least count of each role
	// searched, at least 1: decode's is what its own objective (TPOT, its
	// tokens) already needs, which no TTFT answer may cut. Max is the most.
	Current, Floor, Max RoleCounts
	// Costs is each role's GPUs per pod.
	Costs RoleCosts
}

// RoleSizing is SizeRoles' answer.
type RoleSizing struct {
	// Ask is the least-cost pair that meets the target, any shrink beyond
	// its band; Cost its GPUs and CurrentCost the running pair's.
	Ask               RoleCounts
	Cost, CurrentCost float64
	// Binding is the role the ask grows (the one whose growth costs more
	// where both grow), "" where neither grows.
	Binding string
	// Rebalance is set where the ask grows one role and shrinks the other.
	Rebalance *Rebalance
	// HeldByBand names the roles a cheaper pair would have shrunk further,
	// the shrink inside the role's band: the point figure met, a corner did
	// not.
	HeldByBand []string
}

// Rebalance is a pair that grows one role and shrinks the other.
type Rebalance struct {
	Grow, Shrink string
	// Reason says why, in the planner's words.
	Reason string
}

// SizeRoles is the least-cost pair of counts in [Floor, Max] at which
// q.FleetAt prices the TTFT at q.Rate under q.Target (TTFTMeets), a role
// below its running count only where every band corner meets too; false
// where no pair does. Ties go to the pair nearest the running one, then to
// fewer prefill pods.
func SizeRoles(q RoleSizingQuestion) (RoleSizing, bool) {
	floor := RoleCounts{Prefill: max(q.Floor.Prefill, 1), Decode: max(q.Floor.Decode, 1)}
	if q.FleetAt == nil || !(q.Rate > 0) || !Finite(q.Rate) || q.Max.Prefill < floor.Prefill || q.Max.Decode < floor.Decode ||
		!(q.Costs.Prefill > 0) || !(q.Costs.Decode > 0) || !Finite(q.Costs.Prefill) || !Finite(q.Costs.Decode) {
		return RoleSizing{}, false
	}
	meets := func(fl TTFTFleet) bool {
		met, known := TTFTMeets(TTFTAt(fl, q.Rate, q.Target.Percentile), q.Target)
		return known && met
	}
	shrinks := func(n RoleCounts) bool { return n.Prefill < q.Current.Prefill || n.Decode < q.Current.Decode }
	better := func(n RoleCounts, best *RoleCounts) bool {
		if best == nil {
			return true
		}
		cn, cb := q.Costs.cost(n), q.Costs.cost(*best)
		if cn != cb {
			return cn < cb
		}
		if dn, db := q.Current.distance(n), q.Current.distance(*best); dn != db {
			return dn < db
		}
		return n.Prefill < best.Prefill
	}
	var point, banded *RoleCounts
	for d := floor.Decode; d <= q.Max.Decode; d++ {
		pointFound := false
		for p := floor.Prefill; p <= q.Max.Prefill; p++ {
			n := RoleCounts{Prefill: p, Decode: d}
			fl := q.FleetAt(n)
			if !meets(fl) {
				continue
			}
			if !pointFound {
				pointFound = true
				if better(n, point) {
					point = &n
				}
			}
			if shrinks(n) && !bandMeets(fl, meets) {
				continue
			}
			if better(n, banded) {
				banded = &n
			}
			break
		}
	}
	if banded == nil {
		return RoleSizing{}, false
	}
	out := RoleSizing{Ask: *banded, Cost: q.Costs.cost(*banded), CurrentCost: q.Costs.cost(q.Current)}
	if point != nil && *point != *banded {
		if point.Prefill < banded.Prefill {
			out.HeldByBand = append(out.HeldByBand, domain.RolePrefill)
		}
		if point.Decode < banded.Decode {
			out.HeldByBand = append(out.HeldByBand, domain.RoleDecode)
		}
	}
	growP := float64(banded.Prefill-q.Current.Prefill) * q.Costs.Prefill
	growD := float64(banded.Decode-q.Current.Decode) * q.Costs.Decode
	switch {
	case growP > 0 && growP >= growD:
		out.Binding = domain.RolePrefill
	case growD > 0:
		out.Binding = domain.RoleDecode
	}
	switch {
	case growD > 0 && growP < 0:
		out.Rebalance = &Rebalance{Grow: domain.RoleDecode, Shrink: domain.RolePrefill}
	case growP > 0 && growD < 0:
		out.Rebalance = &Rebalance{Grow: domain.RolePrefill, Shrink: domain.RoleDecode}
	}
	if r := out.Rebalance; r != nil {
		r.Reason = fmt.Sprintf("%s binds the TTFT target: prefill %d -> %d, decode %d -> %d holds %s GPUs (running %s); %s's slack is beyond its band",
			r.Grow, q.Current.Prefill, banded.Prefill, q.Current.Decode, banded.Decode,
			strconv.FormatFloat(out.Cost, 'g', -1, 64), strconv.FormatFloat(out.CurrentCost, 'g', -1, 64), r.Shrink)
	}
	return out, true
}

// distance is how many pods n moves from c.
func (c RoleCounts) distance(n RoleCounts) int {
	return abs(n.Prefill-c.Prefill) + abs(n.Decode-c.Decode)
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// bandMeets is whether every corner of fl's band meets: the sensitivity
// sweep's corners (V_P and f either way, SensitivityFleets), and where the
// decode gate's form is assumed, the gate at the other edge of its band
// (DecodeOnsetBand: (a”) at BandCap). A fleet with no corner has no band to
// be beyond, and does not meet it.
func bandMeets(fl TTFTFleet, meets func(TTFTFleet) bool) bool {
	corners := SensitivityFleets(fl)
	if g := fl.FlowControl.Decode; g != nil && g.Assumed {
		alt := fl
		alt.FlowControl.Decode = &DecodeGate{Form: GateFormConcurrency, Cap: g.BandCap}
		corners = append(corners, alt)
	}
	if len(corners) == 0 {
		return false
	}
	for _, c := range corners {
		if !meets(c) {
			return false
		}
	}
	return true
}
