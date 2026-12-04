package slo

import (
	"maps"
	"math"
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/metrics"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The predicted latency of a model the v2 models run for, published by
// Analyze beside the default model's, under the learner label
// (llmsm_slo_predicted_ttft_seconds, llmsm_slo_predicted_tpot_seconds):
//
//   - TTFT, default (learner slo): the analyzer's own TTFT model at the
//     current rate, its objective's percentile as before and the mean, p90
//     and p95 beside it (defaultTTFTStatistics).
//   - TTFT, v2 (learner ttft-mixture): the rank mixture at the current rate
//     and serving prefill pods (priceModelLocked).
//   - TPOT, default (learner slo): the mean is the analyzer's ITL line at the
//     decode variant's current fill (held up by the floor below the band
//     under SwitchTPOTBelowBand, tpotMeansLocked), the p90 and p95 that mean
//     times R_q, the
//     capacity planner's default ratio read from the window's router TPOT
//     histograms (whatif.TPOTRatioFromWindows).
//   - TPOT, v2 (learner tpot-distribution): p90 and p95, the distribution's
//     ratio times the same mean. The distribution is placed around the
//     default's mean, so its mean is the default's and is not published
//     twice.
//
// With SwitchClassTable, the v2 figures name the model that priced them
// (the class table's, its fallback after it abstained), the source of the
// figure (whatif.EstimateModel: a model's figure, never a trend), whether
// the table's entry is provisional, and its reason, the planner's words
// (whatif.ModelSelection.Reason); a class the table holds no model for has
// no v2 figure. Without, they name none.
//
// Only a model observed on the analyzer's own cycle is published, so a
// replay, which never observes, publishes what it did before.

// modelObservedLocked is the model's v2 learners where they were observed on
// this cycle, nil otherwise. Callers hold a.mu.
func (a *Analyzer) modelObservedLocked(namespace, modelID string) *modelWindow {
	w := a.models[reportModel(namespace, modelID)]
	if w == nil || w.observed != a.cycle {
		return nil
	}
	return w
}

// modelObserved says the model's v2 learners were observed on this cycle.
func (a *Analyzer) modelObserved(namespace, modelID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.modelObservedLocked(namespace, modelID) != nil
}

// defaultTTFTStatistics is the default TTFT model's mean, p90 and p95 at
// rate, for a variant whose objective's percentile it priced (in, as
// gateOrPrice left it): each statistic it refuses is left out.
func defaultTTFTStatistics(in ttftInputs, rate float64) map[string]float64 {
	fl, _ := ttftFleet(in, in.pods)
	out := map[string]float64{}
	for i, q := range []float64{0, 0.9, 0.95} {
		if t, ok := whatif.TTFTAt(fl, rate, q).(whatif.TTFT); ok && whatif.Finite(t.Seconds) {
			out[constants.SLOPredictedStatistics[i]] = t.Seconds
		}
	}
	return out
}

// currentFill is the variant's serving rows' mean KV fill, the k its ITL
// line is read at: each row's at the statistic the line was fitted on
// (domain.ReplicaMetrics.KvUsageForITL, the minute's mean where it was
// read), not the instant, which against a line of minute means read a
// moving batch's fill; false with none read.
func currentFill(rows []domain.ReplicaMetrics, variant string) (float64, bool) {
	var sum float64
	n := 0
	for i := range rows {
		rm := &rows[i]
		if rm.VariantName != variant || !prefill.Serving(*rm) || !rm.KvUsageMeanKnown && !rm.KvUsageInstantKnown {
			continue
		}
		if k := rm.KvUsageForITL(); whatif.Finite(k) {
			sum += k
			n++
		}
	}
	if n == 0 {
		return 0, false
	}
	return sum / float64(n), true
}

// modelPredictions is the TTFT v2 and the TPOT figures of a model observed
// this cycle (the default TTFT's are on its TTFT readings): lines is each
// generating variant's decode, its ITL line as priced this cycle
// (decodeOf). Nil for a model not observed.
func (a *Analyzer) modelPredictions(input domain.AnalyzerInput, lines map[string]whatif.Decode) []metrics.SLOPrediction {
	a.mu.Lock()
	w := a.modelObservedLocked(input.Namespace, input.ModelID)
	if w == nil {
		a.mu.Unlock()
		return nil
	}
	prefillVariant, decodeVariant := w.prefill, w.decode
	ttft := w.now.ttft
	var v2Ratio [2]float64
	if !w.tpot.fittedAt.IsZero() {
		v2Ratio = [2]float64{w.tpot.fit.Ratio(0.9), w.tpot.fit.Ratio(0.95)}
	}
	defaultRatio := w.tpot.defaultRatio
	// With the class table, each v2 figure names the model that priced it
	// and why (named); without, none does.
	ttftSel, tpotSel := w.ttft.sel, w.tpot.sel
	classTable := a.classTable
	means := a.tpotMeansLocked(w, input.ReplicaMetrics, lines)
	banded, prefillPods := a.latencyEstimates, w.lastPrefillPods
	// The TTFT cell was calibrated on the planner's default TTFT,
	// v2nl-line: a v2 TTFT fitted without that recipe carries no band.
	// With the class table, which does not read SwitchV2NLLine, the recipe
	// is the model that priced it.
	ttftBanded := banded && a.v2NLLine
	if classTable {
		ttftBanded = banded && ttftSel.Model == string(whatif.QueueRankMixtureNLLine)
	}
	a.mu.Unlock()
	pd := hasPrefillRole(input.VariantStates)
	named := func(p metrics.SLOPrediction, sel whatif.ModelSelection) metrics.SLOPrediction {
		if classTable {
			p.Model, p.Source, p.Provisional, p.Reason = sel.Model, string(whatif.EstimateModel), sel.Provisional, sel.Reason
		}
		return p
	}

	var out []metrics.SLOPrediction
	// The mean, p90, p95 and the objective's percentile where it is another
	// (priceModel), in a fixed order.
	for _, s := range slices.Sorted(maps.Keys(ttft)) {
		if v := ttft[s]; whatif.Finite(v) {
			out = append(out, named(metrics.SLOPrediction{Objective: constants.SLOObjectiveTTFT, Variant: prefillVariant, Statistic: s,
				Learner: learn.TTFTMixture, Seconds: v, Band: predictionBand(ttftBanded, whatif.EstimateTTFT, s, v, pd, prefillPods)}, ttftSel))
		}
	}
	for _, vs := range input.VariantStates {
		mean, ok := means[vs.VariantName]
		if !ok {
			continue
		}
		if !(mean > 0) || !whatif.Finite(mean) {
			continue
		}
		// A line on the default intercept rests on no measured floor: the
		// planner refuses its TPOT (whatif.PinnedDefaultB), and a figure
		// published from it read as a prediction the default made.
		if d := lines[vs.VariantName]; !d.AssumedB && whatif.OnDefaultB(d.Tier, d.Line) {
			continue
		}
		tpot := func(statistic, learner string, v float64) {
			if v > 0 && !math.IsInf(v, 0) && !math.IsNaN(v) {
				p := metrics.SLOPrediction{Objective: constants.SLOObjectiveTPOT, Variant: vs.VariantName,
					Statistic: statistic, Learner: learner, Seconds: v}
				// Only the planner's own TPOT is banded: the mean and that
				// mean times R_q (learn.SLO). The v2 distribution's
				// percentiles are not the figure the band was calibrated on.
				if learner == learn.SLO {
					p.Band = predictionBand(banded, whatif.EstimateTPOT, statistic, v, pd, prefillPods)
				}
				if learner == learn.TPOTDistribution {
					p = named(p, tpotSel)
				}
				out = append(out, p)
			}
		}
		tpot(constants.SLOStatisticMean, learn.SLO, mean)
		tpot(constants.SLOStatisticP90, learn.SLO, mean*defaultRatio[0])
		tpot(constants.SLOStatisticP95, learn.SLO, mean*defaultRatio[1])
		if vs.VariantName == decodeVariant {
			tpot(constants.SLOStatisticP90, learn.TPOTDistribution, mean*v2Ratio[0])
			tpot(constants.SLOStatisticP95, learn.TPOTDistribution, mean*v2Ratio[1])
		}
	}
	return out
}

// hasPrefillRole says the model serves a prefill role (a P/D model), however
// many variants serve it: the class a band reads (whatif.AxisRole).
func hasPrefillRole(states []domain.VariantReplicaState) bool {
	for _, vs := range states {
		if domain.CanonicalRole(vs.Role) == domain.RolePrefill {
			return true
		}
	}
	return false
}

// predictionBand is the band of a figure v of family (whatif.EstimateTTFT,
// EstimateTPOT) at statistic its model priced, under SwitchLatencyEstimates
// (on): the capacity planner's band for a figure its model priced, the
// calibrated cell of the default envelope (whatif.Envelope.EstimateBand,
// source whatif.EstimateModel) for its class (whatif.EstimateClass: P/D or
// aggregated, V_P learned for a TTFT, and the serving prefill pods). Nil
// with the switch off, or where no cell is calibrated for it. The v2 TTFT
// is the rank mixture's, banded only when fitted with the planner's
// default recipe (SwitchV2NLLine, v2nl-line; with SwitchClassTable, when
// the table's model priced it as v2nl-line), which the planner never reads
// as near its knee, so no near-knee band applies; the mixture prices no
// V_P, so none rests on a lower bound of it. statistic is the published
// one (constants.SLOPredictedStatistics, as whatif.StatisticName names
// them); the objective's own percentile reads the cell pooled over every
// statistic.
func predictionBand(on bool, family, statistic string, v float64, pd bool, prefillPods int) *metrics.SLOPredictionBand {
	if !on {
		return nil
	}
	vp := ""
	if family == whatif.EstimateTTFT {
		vp = "learned"
	}
	r, ok := whatif.DefaultEnvelope().EstimateBand(whatif.EstimateModel, "", family, statistic, whatif.EstimateClass(pd, vp, prefillPods))
	if !ok {
		return nil
	}
	lo, hi := whatif.EstimateBounds(v, r.Q, "")
	return &metrics.SLOPredictionBand{Lower: lo, Upper: hi, Calibration: r.Calibration(statistic),
		Reason: string(whatif.EstimateModel)}
}

// modelReports is the v2 learners' reports of a model observed this cycle,
// nil otherwise.
func (a *Analyzer) modelReports(namespace, modelID string) []learn.Report {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.modelObservedLocked(namespace, modelID)
	if w == nil || !a.itlFilesReports {
		return nil
	}
	return a.modelReportsLocked(namespace, modelID, w)
}
