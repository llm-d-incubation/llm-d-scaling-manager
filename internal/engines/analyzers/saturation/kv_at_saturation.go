package saturation

import (
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchPlannerKVAtSaturation is the replay switch for the capacity
// planner's GPU KV limit (docs/proposals/shared-knee.md, step 3, "KV memory
// on the GPU"). On, the planner's decode knee takes a third limit on a
// replica's slots beside the batch cap and the band top: the sequences the
// KV a replica held where a queue stood holds, floor(k2 / KVreq), where the
// controller measured that k2 (whatif.Decode.SaturatedKV,
// whatif.BoundKVAtSaturation). A fleet that saturated before is then priced
// at the fill where it saturated, not at the top of the line's fit range.
//
// The k2 read is the one the controller prices its replicas on this cycle,
// where its source is a measurement (k2LimitSource: an admitted saturated
// reading, the variant's own window of them, or one held for the cycle): the
// same learned state, read by the same minimum (whatif.LeastOf), so the two
// callers name one bound. A derived, fallback, borrowed or prior k2 is not
// read: the first two are k1 and the line, which the planner prices itself,
// and the last two are lower bounds on another engine.
//
// Planner-only: off from the constructor, on in the planner
// (learnreplay.PlannerSwitches). The controller already floors on the same
// k2 (capacityLimits); the switch moves only the planner's reading of it.
const SwitchPlannerKVAtSaturation = "planner-kv-at-saturation"

// measuredK2 is a variant's measured k2 at its last cycle: the median over
// the replicas priced on one.
type measuredK2 struct {
	tokens float64
	rows   int
}

// noteMeasuredK2 keeps, for each variant priced this cycle, the median k2
// of its replicas priced on a measured one (k2LimitSource), and drops a
// variant that had none: the view reads the controller's latest pricing,
// never an older one. A warm-pool bridge prices another engine, and is
// left out.
func (a *SaturationAnalyzer) noteMeasuredK2(namespace, modelID string, rcs []capacity.ReplicaCapacity) {
	byVariant := map[string][]float64{}
	seen := map[string]bool{}
	for _, rc := range rcs {
		seen[rc.VariantName] = true
		if rc.FromWarmPool || rc.ComputeBoundCapacity <= 0 || k2LimitSource(rc.K2Priority) != whatif.LimitMeasured {
			continue
		}
		byVariant[rc.VariantName] = append(byVariant[rc.VariantName], float64(rc.ComputeBoundCapacity))
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.measuredK2 == nil {
		a.measuredK2 = map[string]measuredK2{}
	}
	for variant := range seen {
		key := namespace + "|" + modelID + "|" + variant + "|"
		k2s := byVariant[variant]
		if len(k2s) == 0 {
			delete(a.measuredK2, key)
			continue
		}
		slices.Sort(k2s)
		m := k2s[len(k2s)/2]
		if len(k2s)%2 == 0 {
			m = (k2s[len(k2s)/2-1] + m) / 2
		}
		a.measuredK2[key] = measuredK2{tokens: m, rows: len(k2s)}
	}
}

// MeasuredK2 is the KV tokens a replica of the variant held where a queue
// stood, as the controller priced it at its last cycle (noteMeasuredK2), and
// whether one was measured. With SwitchPlannerKVAtSaturation off it reads
// none, so the planner prices as before.
func (a *SaturationAnalyzer) MeasuredK2(namespace, modelID, variant string) (tokens float64, ok bool) {
	if !a.plannerKVAtSaturation {
		return 0, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	m, ok := a.measuredK2[namespace+"|"+modelID+"|"+variant+"|"]
	return m.tokens, ok
}
