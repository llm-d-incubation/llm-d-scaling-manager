package whatifapi

import (
	"maps"
	"slices"
)

// SeriesController is what the controller published for a cycle's priced
// variants: learnreplay.ControllerSample, field for field (the command
// line copies one into the other). A figure is read only where every priced
// variant carried it.
type SeriesController struct {
	// PrefillSuggested and DecodeSuggested are X (llmsm_replicas_suggested),
	// read where SuggestedRead.
	PrefillSuggested, DecodeSuggested int
	SuggestedRead                     bool
	// PrefillProvided and DecodeProvided are Y (llmsm_replicas_provided),
	// read where ProvidedRead.
	PrefillProvided, DecodeProvided int
	ProvidedRead                    bool
	// PrefillShort and DecodeShort are the part of X minus Y each reason
	// accounts for (llmsm_replicas_short).
	PrefillShort, DecodeShort map[string]int
	// TTFTSeconds and TPOTSeconds are the latency the controller predicted
	// at the running replicas, by statistic.
	TTFTSeconds, TPOTSeconds map[string]float64
	// SizedBy and Paths are, by role, the analyzers whose need the
	// composite chose the replicas from and the decision paths that chose
	// it (llmsm_composite_contributor; the replayed controller's
	// domain.VariantCapacity.Contributors and Reason), each sorted; nil
	// where the source does not say.
	SizedBy, Paths map[string][]string
}

// DayController is what the controller published over a bucket's cycles,
// each figure the median over the cycles that carried it, and absent where
// none did: a source with no controller reads as having none, never 0.
type DayController struct {
	// Needed is X, what the analyzers asked for before the limiters,
	// maxReplicas and the utilization share (llmsm_replicas_suggested). It
	// keeps the controller's release hysteresis, as Planned does: a replica
	// is released only once demand falls under the scale-down boundary, so
	// on a flat or falling load it can sit above the demand-sized count the
	// planner's bucket needs.
	Needed *FleetCounts `json:"needed,omitempty"`
	// Planned is Y, what the variants get after them
	// (llmsm_replicas_provided): in active mode the target the controller
	// set, in passive or shadow mode the one it would set.
	Planned *FleetCounts `json:"planned,omitempty"`
	// Short names, by role, why Planned is below Needed where the
	// controller said so: each reason of llmsm_replicas_short any cycle of
	// the bucket carried (constants.ReplicasShortReason*), sorted.
	Short map[string][]string `json:"short,omitempty"`
	// TTFT and TPOT are the latency the controller predicted at the
	// running replicas, by statistic, seconds
	// (llmsm_slo_predicted_ttft_seconds, _tpot_seconds).
	TTFT map[string]float64 `json:"ttft,omitempty"`
	TPOT map[string]float64 `json:"tpot,omitempty"`
	// SizedBy names, by role, every analyzer whose need the composite
	// chose X from on any cycle of the bucket, and Paths every decision
	// path that chose it (C0-agree, C1-single, C4-no-signal), each sorted:
	// a model whose listed throughput analyzer sized nothing reads
	// saturation alone here. Absent where no cycle said.
	SizedBy map[string][]string `json:"sizedBy,omitempty"`
	Paths   map[string][]string `json:"paths,omitempty"`
}

// controllerOf is what the controller published over samples, nil when no
// sample carried any of it: a sample with a controller that carries no
// figure (a replayed cycle that decided nothing, a reading of a zero short
// alone) is no reading.
func controllerOf(samples []SeriesSample) *DayController {
	var sp, sd, pp, pd []int
	short := map[string]map[string]bool{}
	sizedBy, paths := map[string]map[string]bool{}, map[string]map[string]bool{}
	ttft, tpot := map[string][]float64{}, map[string][]float64{}
	read := false
	for _, x := range samples {
		c := x.Controller
		if c == nil {
			continue
		}
		if c.SuggestedRead {
			sp, sd = append(sp, c.PrefillSuggested), append(sd, c.DecodeSuggested)
		}
		if c.ProvidedRead {
			pp, pd = append(pp, c.PrefillProvided), append(pd, c.DecodeProvided)
		}
		for role, m := range map[string]map[string]int{"prefill": c.PrefillShort, "decode": c.DecodeShort} {
			for reason, n := range m {
				if n > 0 {
					if short[role] == nil {
						short[role] = map[string]bool{}
					}
					short[role][reason] = true
				}
			}
		}
		addNames(sizedBy, c.SizedBy)
		addNames(paths, c.Paths)
		for k, v := range c.TTFTSeconds {
			ttft[k] = append(ttft[k], v)
		}
		for k, v := range c.TPOTSeconds {
			tpot[k] = append(tpot[k], v)
		}
	}
	read = len(sp) > 0 || len(pp) > 0 || len(short) > 0 || len(ttft) > 0 || len(tpot) > 0 || len(sizedBy) > 0
	if !read {
		return nil
	}
	out := &DayController{}
	if len(sp) > 0 {
		out.Needed = &FleetCounts{Prefill: medianInt(sp), Decode: medianInt(sd)}
	}
	if len(pp) > 0 {
		out.Planned = &FleetCounts{Prefill: medianInt(pp), Decode: medianInt(pd)}
	}
	for role, set := range short {
		if out.Short == nil {
			out.Short = map[string][]string{}
		}
		out.Short[role] = slices.Sorted(maps.Keys(set))
	}
	out.TTFT, out.TPOT = mediansOf(ttft), mediansOf(tpot)
	out.SizedBy, out.Paths = sortedNames(sizedBy), sortedNames(paths)
	return out
}

// addNames adds each role's names of by to set.
func addNames(set map[string]map[string]bool, by map[string][]string) {
	for role, names := range by {
		for _, n := range names {
			if set[role] == nil {
				set[role] = map[string]bool{}
			}
			set[role][n] = true
		}
	}
}

// sortedNames is each role's names of set, sorted; nil for none.
func sortedNames(set map[string]map[string]bool) map[string][]string {
	if len(set) == 0 {
		return nil
	}
	out := make(map[string][]string, len(set))
	for role, names := range set {
		out[role] = slices.Sorted(maps.Keys(names))
	}
	return out
}

// mediansOf is each statistic's median, nil for none.
func mediansOf(by map[string][]float64) map[string]float64 {
	if len(by) == 0 {
		return nil
	}
	out := make(map[string]float64, len(by))
	for k, xs := range by {
		out[k] = median(xs)
	}
	return out
}
