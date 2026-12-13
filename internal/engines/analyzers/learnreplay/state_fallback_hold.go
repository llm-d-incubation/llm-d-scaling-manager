package learnreplay

import (
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
)

// FallbackHold is the last decode fallback line a variant's readings gave
// (itl.FallbackLine), kept for when its readings give none: the readings
// and the floor it was fitted on, and the cycle's time, At.
//
// A decode reading enters the ITL tracker's window only at a fill at or
// above the band's floor, and leaves it itl.DefaultObservationMaxAge after
// it was taken (itl.Window.Prune, every cycle). A fleet that runs a stretch
// below the floor -- short prompts, whose KV a sequence holds is a sliver
// of the cache -- takes no reading in it, and 30 minutes in, its window is
// empty: on the evening GLM-5.3 window the last reading entered at
// 18:00:30, and by 18:31 none was left, so the planner fell from the
// fallback line, which priced the window's first half within 1.8%, to the
// class prior, which read 16.6% low at the median. The line is the
// engine's: it does not age with the readings that drew it, as the
// prefill law does not (prefill.Law.Held), so the planner holds it,
// marked (whatif.DecodeFallbackHeld), until the readings give a new one.
//
// The line held is the last one fitted on a new reading: a cycle whose
// window only lost readings to age, with none newer than the held line's
// newest, adds no evidence and does not replace it. Refitted cycle by cycle
// as the window drains, the line rests on fewer readings each time, down to
// itl.FallbackMinReadings: on the evening window the line held is the one
// fitted on 280 readings at 18:00:30 (88 ms per unit of fill), not the one
// on the 4 left at 18:30:00 (68 ms).
type FallbackHold struct {
	Readings []itl.Observation
	Floor    itl.Observation
	At       time.Time
}

// IsZero says no line was held.
func (h FallbackHold) IsZero() bool { return h.At.IsZero() }

// noteFallbackHolds keeps, for each decode variant of in, its readings and
// floor where they give a fallback line this cycle and hold a reading newer
// than the held line's (holds), read as the state reads them at its end
// (replayer.stateOf): the readings filed under the variant's pricing key,
// or its own window's where it has none.
func (r *replayer) noteFallbackHolds(holds map[string]FallbackHold, in domain.AnalyzerInput, lines *lineSamples, at time.Time) {
	keys := map[string]string{}
	for _, rep := range r.sat.LearnerReports()[in.Namespace+"|"+in.ModelID] {
		if rep.Learner == learn.ITL {
			keys[rep.Variant] = rep.PricingKey
		}
	}
	for _, vs := range in.VariantStates {
		if domain.CanonicalRole(vs.Role) != domain.RoleDecode {
			continue
		}
		key := keys[vs.VariantName]
		if key == "" {
			key = r.sat.ITLWindowKey(in.Namespace, in.ModelID, vs.VariantName, vs.AcceleratorName, vs.GPUsPerReplica)
		}
		readings := r.sat.ITLReadings(key).All
		itlSec, fill := lines.leastBelowBand(vs.VariantName)
		floor := itl.Observation{K: fill, ITLSec: itlSec}
		if h, ok := holds[vs.VariantName]; ok && !newestOf(readings).After(newestOf(h.Readings)) {
			continue
		}
		if _, ok := itl.FallbackLine(floor, readings); !ok {
			continue
		}
		holds[vs.VariantName] = FallbackHold{Readings: slices.Clone(readings), Floor: floor, At: at}
	}
}

// newestOf is the time of the newest of rs, zero with none.
func newestOf(rs []itl.Observation) time.Time {
	var t time.Time
	for _, o := range rs {
		if o.Timestamp.After(t) {
			t = o.Timestamp
		}
	}
	return t
}
