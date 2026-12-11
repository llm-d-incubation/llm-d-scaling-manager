package saturation

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// The TPOT bound on a decode replica's k2 held to the measurement at the
// fleet that runs.
//
// The bound (SwitchK2BatchAtITLTarget) reads the fill at which the variant's
// ITL line reaches the TPOT target. The line is a fit over the window's
// readings, at every load the window kept, so at the fill the fleet runs at
// now it can read off the latency the router measures there. Replayed on a
// recorded P/D window that ran 3 decode replicas at a mean fill of 0.30 and
// a router mean TPOT of 10.7 ms, the line reached 10.7 ms at a fill of 0.25:
// with the SLO set to the very TPOT that fleet met, the bound priced each
// replica at 0.25 of its KV, and the controller asked for 5 decode replicas
// on every cycle where 3 ran and met it, while the planner, which holds its
// model to the measured TPOT at the fleet that ran (whatifapi Knobs.TPOTScale),
// asked for 4.
//
// So the line is read through the operating point, as the planner reads its
// own: scaled by s = measured / ITL(k0), with k0 the decode replicas' mean
// fill now as an ITL reading pairs it (domain.ReplicaMetrics.KvUsageForITL;
// the busiest rank's where the line is read there) and measured
// the router's mean TPOT, the bound's fill is the one where s x ITL(k) meets
// the target. At a target equal to the measurement the fill is k0, and the
// fleet that runs is the fleet the bound asks for. A line that reads under
// the measurement (s > 1) is tightened the same way, so a fleet slower than
// its line is sized on what it measures.
//
// The bound's fill is in the line's fill, a minute's mean; the demand it is
// set against is charged at the minute's peak (KvCacheUsage). The KV the
// bound allows is the fill's times the fleet's peak over its mean now, so a
// fleet at the measured TPOT is charged at the bound what it holds: read on
// the mean alone, that window's 0.265 mean against its 0.30 peak priced each
// replica at 88% of what it held, and the controller still asked for 5.
//
// It is read only where the measurement belongs to the line: a model with
// one decode variant serving (the router's TPOT is the model's, a blend of
// variants otherwise), its Ready replicas reporting the fill an ITL reading pairs with, a fill
// inside the line's band (where the line was fitted, and under the fill the
// band calls full), and a router TPOT with requests counted. Elsewhere the
// line stands as fitted.

// itlAnchorScale is the scale s the variant's line m is held to the router's
// measured mean TPOT by at the fill its decode replicas run at now, and
// whether there is one (see above). busiest reads the busiest rank's fill.
func (c *cycle) itlAnchorScale(variant string, m itl.Model, busiest bool, lo, hi float64) (scale, charged float64, ok bool) {
	rl := c.input.RouterLatency
	if rl == nil || !(rl.TPOTCountRate > 0) || !itl.ValidModel(m.A, m.B) {
		return 0, 0, false
	}
	measured := rl.TPOTSumRate / rl.TPOTCountRate
	if !finitePositive(measured) {
		return 0, 0, false
	}
	for v, role := range c.rolesByVariant {
		if v != variant && domain.CanonicalRole(role) == domain.RoleDecode && c.decodeServing(v) {
			return 0, 0, false
		}
	}
	var sum, chargedSum float64
	n, nCharged := 0, 0
	for _, rm := range c.input.ReplicaMetrics {
		if rm.VariantName != variant || !rm.Ready || (!rm.KvUsageMeanKnown && !rm.KvUsageInstantKnown) {
			continue
		}
		// The fill an ITL reading pairs with, as the line is fitted.
		k := rm.KvUsageForITL()
		if busiest {
			k = rm.BusiestRankKvUsageForITL()
		}
		sum += k
		n++
		if rm.KvCacheUsageKnown {
			ck := rm.KvCacheUsage
			if busiest && rm.MaxRankKvCacheUsage > 0 {
				ck = rm.MaxRankKvCacheUsage
			}
			chargedSum += ck
			nCharged++
		}
	}
	if n == 0 {
		return 0, 0, false
	}
	k0 := sum / float64(n)
	if !(k0 >= lo) || k0 > hi {
		return 0, 0, false
	}
	at := m.ITLAt(k0)
	if !finitePositive(at) {
		return 0, 0, false
	}
	// The fill the demand is charged at, the minute's peak, over the one
	// the line pairs with: the bound is stated in the KV the demand
	// counts, so the fleet at k0 is charged what it holds at the bound.
	charged = 1
	if nCharged == n {
		if r := chargedSum / sum; r > 1 && finitePositive(r) {
			charged = r
		}
	}
	return measured / at, charged, true
}

// decodeServing reports whether variant has a Ready replica this cycle.
func (c *cycle) decodeServing(variant string) bool {
	for _, rm := range c.input.ReplicaMetrics {
		if rm.VariantName == variant && rm.Ready {
			return true
		}
	}
	return false
}
