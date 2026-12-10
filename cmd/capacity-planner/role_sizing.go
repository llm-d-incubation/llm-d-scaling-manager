package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// roleSizingAsk is --ttft-sizes-decode's question on a priced fleet: the
// target, the prefill state f is read from at another count, and each
// role's GPUs per pod as the recording states them.
type roleSizingAsk struct {
	target float64
	ps     *learnreplay.PrefillState
	gpus   whatif.RoleCosts
}

// maxRoleFactor bounds roleSizing's search, in multiples of each role's
// running count.
const maxRoleFactor = 8

// roleSizing says, with --ttft-sizes-decode, the least-cost pair of prefill
// and decode counts that meets the target at rate (whatif.SizeRoles, the
// search slo.SwitchTTFTSizesDecode runs in the SLO analyzer): which role
// binds, and any rebalance with its reason, on pf's assumed lines. Decode is
// held at its recorded count at least: its own TPOT count is the replicas
// row beside it. f at each prefill count is read as the fleet reads it
// (imbalanceAt).
func (pf *pricedFleet) roleSizing(rate float64) {
	s := pf.sizes
	if s == nil || pf.refused != nil || pf.fleet.Decode == nil {
		return
	}
	running := whatif.RoleCounts{Prefill: max(pf.fleet.Prefill.Replicas, 1), Decode: max(pf.fleet.Decode.Replicas, 1)}
	q := whatif.RoleSizingQuestion{
		FleetAt: func(n whatif.RoleCounts) whatif.TTFTFleet {
			fl := pf.fleet
			p := fl.Prefill
			p.Replicas = n.Prefill
			if n.Prefill != running.Prefill && s.ps != nil {
				p.Imbalance, p.ImbalanceAssumed, _ = imbalanceAt(s.ps, n.Prefill)
			}
			fl.Prefill = p
			d := *fl.Decode
			d.Replicas = n.Decode
			fl.Decode = &d
			return fl
		},
		Rate: rate, Target: whatif.TTFTTarget{Seconds: s.target, Percentile: pf.q},
		Current: running, Floor: whatif.RoleCounts{Prefill: 1, Decode: running.Decode},
		// At most maxRoleFactor times the running count, on either role.
		Max:   whatif.RoleCounts{Prefill: maxRoleFactor * running.Prefill, Decode: maxRoleFactor * running.Decode},
		Costs: s.gpus,
	}
	target := fmt.Sprintf("%s %s", pf.ttftLabel(), msText(s.target))
	if !(s.gpus.Prefill > 0) || !(s.gpus.Decode > 0) {
		pf.assume("roles not sized for %s: GPUs per pod unread (prefill %s, decode %s) (--ttft-sizes-decode)",
			target, num(s.gpus.Prefill), num(s.gpus.Decode))
		return
	}
	got, ok := whatif.SizeRoles(q)
	if !ok {
		pf.assume("no pair up to %d prefill and %d decode pods meets %s at %s r/s (--ttft-sizes-decode)",
			q.Max.Prefill, q.Max.Decode, target, num(rate))
		return
	}
	line := fmt.Sprintf("roles sized for %s at %s r/s: prefill %d, decode %d (%s GPUs; recorded %d and %d, %s GPUs)",
		target, num(rate), got.Ask.Prefill, got.Ask.Decode, num(got.Cost), running.Prefill, running.Decode, num(got.CurrentCost))
	if got.Binding != "" {
		line += "; " + got.Binding + " binds"
	}
	if r := got.Rebalance; r != nil {
		line += "; rebalance: " + r.Reason + ", grow " + r.Grow + " first"
	}
	if len(got.HeldByBand) > 0 {
		line += "; held inside the band: " + strings.Join(got.HeldByBand, ", ")
	}
	if !slices.Contains(pf.in.Assumed, line+" (--ttft-sizes-decode)") {
		pf.assume("%s (--ttft-sizes-decode)", line)
	}
}

// ttftLabel names the figure sized: "TTFT p90", or "mean TTFT".
func (pf *pricedFleet) ttftLabel() string {
	return ttftQuestion{q: pf.q}.label()
}
