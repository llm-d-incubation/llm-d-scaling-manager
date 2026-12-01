package learnreplay

import (
	"math"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// The line of a decode variant by its running sequences
// (saturation.SwitchITLSequenceAxis; itl.SequenceLine, whatif.SequenceAxis).
//
// Each steady reading of a variant that is not prefill, at any fill, is kept
// by the running sequences n it read (itl.RowSequences), with its fill and its
// ITL per accepted token (the step's ITL over the tokens it emits, as the
// analyzer's line is, saturation.SwitchITLPerToken). An aggregated reading
// also keeps the prompt tokens its pod computed a second and the engine's
// prefill time a computed token (saturation.SwitchITLAggregatedPrefillShare).
//
// The readings are collected only with the axis on (lineSamples.seqAxis),
// and age out as the line by fill's rows do (fitRowsAge): a step late in a
// recording is priced on the shapes the fleet served last.

// noteSequences keeps one steady reading of rm, read at, at fill k, of a
// variant of role, on the sequence axis; drafts is the variant's k, as
// itl.RowSequences reads it (0: none known).
//
// The drafts a step accepts are read as itl.RowSequences reads them
// (domain.ReplicaMetrics.AcceptedPerStep at 0): a count over drafts by more
// than a rounding error (domain.AcceptedOverMax) is no count a step
// produced, and the reading is dropped, as the ITL line withholds its ITL;
// itl.RowSequences would read the gauge's sequences for it, beside an ITL a
// step, and the two would not match.
func (l *lineSamples) noteSequences(rm domain.ReplicaMetrics, role string, k float64, drafts int, at time.Time) {
	if rm.ITLState() != domain.ITLFinite || !(rm.AvgITL > 0) || math.IsInf(rm.AvgITL, 0) {
		return
	}
	accepted, spec := rm.AcceptedPerStep(0)
	if spec && domain.AcceptedOverMax(accepted, drafts) {
		return
	}
	n := itl.RowSequences(rm, drafts)
	if !(n > 0) || math.IsInf(n, 0) {
		return
	}
	t := rm.AvgITL
	if spec {
		t /= 1 + accepted
	}
	r := itl.SequenceReading{Sequences: n, Fill: k, ITLSec: t, At: at}
	if domain.CanonicalRole(role) == domain.RoleBoth && rm.PrefillComputedTokenRateKnown {
		r.PrefillRead, r.PrefillTokenRate = true, rm.PrefillComputedTokenRate
		if rm.AvgPrefillTimeKnown && rm.AvgPrefillTime > 0 && rm.RequestRateKnown && rm.RequestRate > 0 && rm.PrefillComputedTokenRate > 0 {
			// The prompt tokens a request made the pod compute.
			if ieff := rm.PrefillComputedTokenRate / rm.RequestRate; ieff > 0 && !math.IsInf(ieff, 0) {
				r.PrefillSecPerToken = rm.AvgPrefillTime / ieff
			}
		}
	}
	s := l.sequences[rm.VariantName]
	if s == nil {
		s = &itl.SequenceReadings{}
		l.sequences[rm.VariantName] = s
	}
	s.Note(r)
}

// pruneSequences drops the sequence readings older than fitRowsAge before
// now: the line by fill's window (itl.DefaultObservationMaxAge) and the
// steady readings it carries past it, as pruneFit ages the fit rows.
func (l *lineSamples) pruneSequences(now time.Time) {
	for _, s := range l.sequences {
		s.Prune(now, fitRowsAge)
	}
}

// sequenceLineOf is v's line by sequences where on asks for it, the zero
// value otherwise; rowWeighted weights each group's mean by its readings
// (saturation.SwitchITLLineRowWeighted, itl.SequenceReadings.Fit).
func (l *lineSamples) sequenceLineOf(variant string, on, rowWeighted bool) itl.SequenceLine {
	s := l.sequences[variant]
	if !on || s == nil {
		return itl.SequenceLine{}
	}
	return s.Fit(rowWeighted)
}
