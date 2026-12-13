package learnreplay

import (
	"math"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/shape"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// What a recording says of the line an answer rests on: the rows the line
// check compares it with (whatif.CheckLine). Read, not fed back, as the TTFT
// half is (state_ttft.go), so it needs no replay switch.

// lineSamples keeps each variant's rows off a ramp, on one and above the band,
// each of its latest cycles that have one, and each pod's fill over the steady
// gate's time (in below, itl.BelowBandKeeper.OnRamp). They are kept apart so that a recording that ends on a ramp, or
// above the band, is checked on the rows it last held still at in it, as a
// shape is taken from the traffic last served (shapeOf).
type lineSamples struct {
	steady, ramps, above map[string][]whatif.LineRow
	// below is each pod's fill over the steady gate's time, the ramp gate
	// every row passes, and each variant's latest mean ITLs read below the
	// band, off a ramp, at most itl.BelowBandWindow of them: the readings
	// the line's fit drops as idle, and the floor below the band is read
	// from (whatif.BelowBand.LeastITL, itl.BelowBandFloor), each with its
	// fill and the sequences it ran on its replica (itl.RowSequences), 0
	// where that was not read: the count the floor was read at, as its fill
	// is the fill (issue llm-d-incubation/llm-d-scaling-manager#286). The slo
	// analyzer keeps its own by the same admission (itl.BelowBandKeeper,
	// slo.SwitchTPOTBelowBand).
	below itl.BelowBandKeeper
	// steps is how each variant's engine reports its ITL (itlStepsFor), so
	// the keeper reads a row per token as the line does, and withholds a
	// speculating row with no accepted-drafts counter; nil reads every
	// engine as neither speculating nor per token.
	steps func(variant string) domain.ITLStep
	// maxFill is each variant's highest fill a steady row read, off a ramp
	// (VariantState.MaxFill).
	maxFill map[string]float64
	// sequences is each variant's steady readings on the sequence axis
	// (state_sequence_line.go), collected only where seqAxis says the axis
	// is on (saturation.SwitchITLSequenceAxis), so off reads nothing.
	sequences map[string]*itl.SequenceReadings
	seqAxis   bool
	// ratios is each variant's latest busiest/mean rank fill ratios
	// (itl.BusiestRatios: the saturation analyzer keeps its own by the same
	// rule), kept only for a variant whose line is read at its busiest rank
	// (saturation.SwitchMoEBusiestRank).
	ratios itl.BusiestRatios
	// fit is each variant's steady rows, off a ramp, in the band and above
	// it (an above-band line's are there), over a line's whole window
	// (fitRowsAge) and not its latest shapeCycles cycles alone: the rows a
	// line's fit rests on, and the batch it held (fitRows). ownFitAt is when
	// each variant's line was last its own fit (noteOwnFit): a held line's
	// fit was made then.
	fit      map[string][]whatif.LineRow
	ownFitAt map[string]time.Time
}

// fitRowsAge is how far back a variant's fit rows reach: a line's window
// (itl.DefaultObservationMaxAge), and the steady readings it carries past it
// (itl.DefaultSteadyCarry).
const fitRowsAge = itl.DefaultObservationMaxAge + itl.DefaultSteadyCarry

// busiestRatio is the median of the variant's ratios, 0 with none
// (itl.BusiestRatios.Ratio).
func (l *lineSamples) busiestRatio(variant string) float64 {
	return l.ratios.Ratio(variant)
}

// fillForITL is the k a row's ITL pairs with as the line was read: at the
// busiest rank where busiest says the variant's line is
// (saturation.SwitchMoEBusiestRank), the mean over the ranks otherwise. A nil
// busiest reads the mean.
func fillForITL(rm domain.ReplicaMetrics, busiest func(variant string) bool) float64 {
	if busiest != nil && busiest(rm.VariantName) {
		return rm.BusiestRankKvUsageForITL()
	}
	return rm.KvUsageForITL()
}

func newLineSamples() *lineSamples {
	return &lineSamples{steady: map[string][]whatif.LineRow{}, ramps: map[string][]whatif.LineRow{},
		above: map[string][]whatif.LineRow{},
		fit:   map[string][]whatif.LineRow{}, ownFitAt: map[string]time.Time{},
		maxFill: map[string]float64{}, sequences: map[string]*itl.SequenceReadings{}}
}

// noteOwnFit notes that variant's line at is its own fit, not held or
// borrowed (whatif.TierOLS, whatif.TierPinnedB): a line held later was
// fitted from the rows up to it.
func (l *lineSamples) noteOwnFit(variant string, at time.Time) {
	l.ownFitAt[variant] = at
}

// fitRows is the rows the line of vs was fitted on, for the batch its fit
// held (VariantState.FitRows): a refitted line's, the rows of the cycles its
// readings span (VariantState.ReadingsFrom to ReadingsTo), in the band, and
// above it too for a line fitted there (whatif.TierAboveBand), whose
// readings are all above it; a held line's, the rows in the band of the
// window that ends at the cycle its line was last its own fit.
// Nil for any other line, or with no such row: the planner then reads the
// latest rows (VariantState.LineRows).
func (l *lineSamples) fitRows(vs VariantState) []whatif.LineRow {
	rows := l.fit[vs.Variant]
	var out []whatif.LineRow
	switch {
	case vs.Refitted && vs.ReadingsFrom > 0:
		above := vs.Tier == whatif.TierAboveBand
		for _, r := range rows {
			if r.Cycle >= vs.ReadingsFrom && r.Cycle <= vs.ReadingsTo && (above || !r.AboveBand) {
				out = append(out, r)
			}
		}
	case vs.Tier == whatif.TierHeld:
		at, ok := l.ownFitAt[vs.Variant]
		if !ok {
			return nil
		}
		for _, r := range rows {
			if !r.AboveBand && !r.At.After(at) && !r.At.Before(at.Add(-fitRowsAge)) {
				out = append(out, r)
			}
		}
	}
	return out
}

// leastBelowBand is the variant's floor below the band, in seconds, and the
// fill it was read at (itl.Evidence.BelowBandPoint at no bottom, the
// itl.BelowBandFloor quantile);
// both 0 with too few readings. The tracker's floor under
// itl.Admission.BaselineFromFloor is read by the same quantile, but over its
// last DefaultObservationMaxAge only; this one keeps the latest
// itl.BelowBandWindow readings of any age.
func (l *lineSamples) leastBelowBand(variant string) (itlSec, fill float64) {
	p, ok := l.below.Evidence(variant).BelowBandPoint(math.Inf(1))
	if !ok {
		return 0, 0
	}
	return p.ITLSec, p.K
}

// belowBand is a variant's floor below the band as a state reads it: the
// floor and its fill (leastBelowBand), the fewest sequences its readings ran
// and the floor kept by them (belowBandLeastSequences), and the most
// sequences they ran (belowBandMostSequences), and the most sequences a
// replica ran on average in any cycle (itl.BelowBandKeeper.MostSequences).
type belowBand struct {
	itlSec, fill, least, most, measured float64
	byCount                             itl.Model
}

// belowBandLeastSequences is the fewest sequences a replica ran in the
// readings the variant's floor below the band is read from (leastBelowBand),
// and the floor kept by those sequences (whatif.BelowBand.ByCount), as
// itl.BelowBandByCount reads them; a reading's count is itl.RowSequences.
func (l *lineSamples) belowBandLeastSequences(variant string) (least float64, byCount itl.Model) {
	return l.below.Evidence(variant).BelowBandByCount()
}

// belowBandMostSequences is the most sequences a replica ran in those
// readings (whatif.BelowBand.MostSequences), as itl.BelowBandSequences reads
// them; 0 where the fewest is.
func (l *lineSamples) belowBandMostSequences(variant string) float64 {
	_, most, _ := l.below.Evidence(variant).BelowBandSequences()
	return most
}

// rows is the variant's rows, of all three.
func (l *lineSamples) rows(variant string) []whatif.LineRow {
	return slices.Concat(l.steady[variant], l.ramps[variant], l.above[variant])
}

// note reads one cycle: every row of a variant that is not prefill, with a
// token rate, at a fill the check compares. A row above the band is kept to
// be counted, and is not compared: no answer reads the line there
// (whatif.ReachableFill, and the band's clamp). busiest names the variants
// whose line is read at the busiest rank (fillForITL): their rows are read
// there too, and their busiest/mean ratios kept. kOf is each variant's k a
// row's accepted drafts are read against (itl.RowSequences), nil for none.
//
// The rows are the engines' (domain.EngineRows): a LeaderWorkerSet group
// whose Pods each run an engine is read engine by engine, as the analyzer's
// ITL tracker and its band floor read it. Its merged row is the mean of its
// engines' fills and ITLs, which hides the spread the line is fitted from,
// so the planner's line state, fit rows and below-band floor were read off
// different rows than the line they describe.
func (l *lineSamples) note(in domain.AnalyzerInput, cycle int, at time.Time, busiest func(variant string) bool,
	kOf whatif.MaxAccepted) {
	policy, _ := in.Config.(*config.ScalingPolicy)
	steady := policy.ITLSteadiness()
	bottom, top := policy.ITLBand()
	roles := rolesOf(in)
	engines := domain.GroupEngineCounts(in.ReplicaMetrics)
	for _, rm := range domain.EngineRows(in.ReplicaMetrics) {
		if !prefill.Serving(rm) || domain.CanonicalRole(roles[rm.VariantName]) == domain.RolePrefill {
			continue
		}
		k := fillForITL(rm, busiest)
		drafts := 0
		if kOf != nil {
			drafts = kOf(rm.VariantName)
		}
		// The ratio's filter reads the busiest rank's peak, not fillForITL's
		// k, on purpose: it asks whether the pod was loaded as the band's
		// bottom counts load, at the rank that sets its step.
		if busiest != nil && busiest(rm.VariantName) {
			l.ratios.Note(rm, bottom)
		}
		s := itl.RowShape(rm)
		// The ramp gate, and the reading below the band kept by the
		// admission the slo analyzer runs too (itl.BelowBandKeeper.NoteEngine),
		// its sequences the replica's.
		var step domain.ITLStep
		if l.steps != nil {
			step = l.steps(rm.VariantName)
		}
		// The over-k rule reads k only where kOf does (slo.SwitchSpecAcceptedAtMostK).
		step.MaxAccepted = drafts
		ramp := l.below.NoteEngine(rm, engines[rm.PodName], k, step, at, steady, bottom)
		if !ramp && k > l.maxFill[rm.VariantName] {
			l.maxFill[rm.VariantName] = k
		}
		if l.seqAxis && !ramp && k > 0 {
			l.noteSequences(rm, roles[rm.VariantName], k, drafts, at)
		}
		if !rm.GenerationTokenRateKnown || !(rm.GenerationTokenRate > 0) || !(k >= itl.DefaultGPSMinKForVerification) {
			continue
		}
		kept := l.steady
		switch {
		case k > top:
			kept = l.above
		case ramp:
			kept = l.ramps
		}
		row := whatif.LineRow{Cycle: cycle, At: at, K: k, KVPerRequest: rowResidentKV(rm, s),
			TokenRate: rm.GenerationTokenRate, Sequences: itl.RowSequences(rm, drafts), Ramp: ramp, AboveBand: k > top}
		kept[rm.VariantName] = keepCycles(append(kept[rm.VariantName], row), shapeCycles)
		if !ramp {
			l.fit[rm.VariantName] = append(l.fit[rm.VariantName], row)
		}
	}
	l.pruneFit(at)
	l.pruneSequences(at)
}

// pruneFit drops the fit rows older than fitRowsAge before now, or before
// the cycle a variant's line was last its own fit where that is earlier: a
// line held since keeps the rows its fit was made on.
func (l *lineSamples) pruneFit(now time.Time) {
	for v, rows := range l.fit {
		from := now
		if at, ok := l.ownFitAt[v]; ok && at.Before(from) {
			from = at
		}
		cutoff := from.Add(-fitRowsAge)
		i := 0
		for i < len(rows) && rows[i].At.Before(cutoff) {
			i++
		}
		if i > 0 {
			l.fit[v] = slices.Clone(rows[i:])
		}
	}
}

// rowResidentKV is the KV a request held on the row, as the line check prices
// the row at (whatif.LineRow.KVPerRequest): the row's tokens in use over its
// running requests, read from the same scrape (state_resident.go), else the
// row's shape s with no prefix-cache hit. A hit saves no decode-resident KV
// unless another running request shares the block, and a check against the
// discount prices more sequences than the row held. A reading is held above
// the discount, as the planner holds its price (pricedVariant.residentKV).
func rowResidentKV(rm domain.ReplicaMetrics, s shape.Shape) float64 {
	if rm.RunningRequestsKnown && rm.KvUsageInstantKnown && rm.RunningRequests > 0 && rm.KvUsageInstant > 0 &&
		rm.TotalKvCapacityTokens > 0 && rm.TotalKvCapacityTokens != math.MaxInt64 {
		return max(rm.KvUsageInstant*float64(rm.TotalKvCapacityTokens)/float64(rm.RunningRequests), s.KVreq)
	}
	return shape.New(s.AvgInputTokens, s.AvgOutputTokens, 0).WithOutputDispersion(s.OutputDispersion).KVreq
}

// keepCycles is rows, oldest first, cut to its latest n distinct cycles.
func keepCycles(rows []whatif.LineRow, n int) []whatif.LineRow {
	seen := 0
	for i := len(rows) - 1; i >= 0; i-- {
		if i == len(rows)-1 || rows[i].Cycle != rows[i+1].Cycle {
			seen++
		}
		if seen > n {
			return slices.Clone(rows[i+1:])
		}
	}
	return rows
}
