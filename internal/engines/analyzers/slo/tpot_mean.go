package slo

import (
	"maps"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchTPOTBelowBand is the replay switch for the TPOT mean the analyzer
// publishes beside its v2 percentiles (model_published.go) read as the
// capacity planner reads its mean (issue
// llm-d-incubation/llm-d-scaling-manager#169, item 3): through
// whatif.Decode.MeanTPOT, the line read at the fill, held up by the floor
// below the band at the fill's own count (whatif.BelowBand, with the floor
// kept by sequence count, #457/#495). The floor is read from the readings
// below the band each observed cycle keeps, by the admission the planner's
// replay runs (itl.BelowBandKeeper: off a ramp, a finite ITL, the sequences
// each replica ran). Off, the mean is the line at the fill
// (itl.Model.ITLAt), with no floor, as before, and no reading is kept.
//
// It moves the published TPOT figures alone, mean, p90 and p95, never a
// replica count: the TTFT's decode step (ttftDecode) still leaves
// whatif.Decode.BelowBand unset. Off from the constructor; the planner's
// replay turns it on (learnreplay.PlannerSwitches).
//
// Two inputs of the admission stay each side's own. The fill: the
// controller reads each row at domain.ReplicaMetrics.KvUsageForITL, the
// planner at the busiest rank for a variant saturation reads there
// (saturation.SwitchMoEBusiestRank), so on such a variant the two keep
// different readings. The band's bottom: the controller reads the
// policy's, the planner its line's, which the adaptive band floor
// (saturation.SwitchITLAdaptiveBandFloor) may lower. On the parity test's
// recordings no floor adapts and the two floors match byte for byte.
//
// The floor is per generated token, as the saturation analyzer's line and
// the planner's are (itl.BelowBandKeeper.Note): a speculating engine's row is
// divided by 1 + the drafts it accepted, and withheld with no counter. This
// analyzer's own line is still fitted from step times, so on a speculating
// engine the floor sits under its intercept and the mean is read from the
// intercept, per step: the slo line's unit is a gap of its own, not this
// switch's. Rows over k are withheld only where SwitchSpecAcceptedAtMostK
// reads k (on in the planner, off from the constructor).
//
// A pod unread for itl.DefaultObservationMaxAge is forgotten
// (noteBelowBandLocked), which assumes the steady gate's time is shorter.
const SwitchTPOTBelowBand = "slo-tpot-below-band"

// noteBelowBandLocked keeps the cycle's readings below the band in w
// (SwitchTPOTBelowBand): each serving engine row of a variant that is not prefill,
// read at its fill as the ITL line reads it
// (domain.ReplicaMetrics.KvUsageForITL), against the policy's band bottom
// and steady gate, with its variant's k where SwitchSpecAcceptedAtMostK
// reads one. Without a policy the defaults are read, as the planner's
// replay reads them (config.ScalingPolicy's methods take a nil one).
// Nothing with the switch off. Callers hold a.mu.
func (a *Analyzer) noteBelowBandLocked(w *modelWindow, in domain.AnalyzerInput, now time.Time) {
	if !a.tpotBelowBand {
		return
	}
	cfg, _ := in.Config.(*config.ScalingPolicy)
	bottom, _ := cfg.ITLBand()
	steady := cfg.ITLSteadiness()
	roles := map[string]string{}
	for _, vs := range in.VariantStates {
		roles[vs.VariantName] = vs.Role
	}
	// The window lives as long as the model's arguments do, past every pod
	// it served: a pod unread for the line's horizon is gone, and its fill
	// readings go with it (itl.BelowBandKeeper.ForgetPodsBefore), before
	// this cycle's are read, so one read again after that long starts on a
	// ramp. The planner's replay, bounded by its recording, forgets none:
	// the two part only on such a pod.
	w.below.ForgetPodsBefore(now.Add(-itl.DefaultObservationMaxAge))
	kOf := a.maxAcceptedFor(in.Namespace, in.ModelID)
	// The engines' rows (domain.EngineRows), as the saturation analyzer's
	// line and band floor and the planner's replay read them: a
	// LeaderWorkerSet group whose Pods each run an engine is read engine by
	// engine.
	for _, rm := range domain.EngineRows(in.ReplicaMetrics) {
		if !prefill.Serving(rm) || domain.CanonicalRole(roles[rm.VariantName]) == domain.RolePrefill {
			continue
		}
		drafts := 0
		if kOf != nil {
			drafts = kOf(rm.VariantName)
		}
		// The engine's step as the saturation line reads it, with k only
		// where kOf reads one (SwitchSpecAcceptedAtMostK).
		step := a.engineParams(in.Namespace, in.ModelID, rm.VariantName).ITLStep()
		step.MaxAccepted = drafts
		w.below.Note(rm, rm.KvUsageForITL(), step, now, steady, bottom)
	}
}

// TPOTBelowBand is each variant's floor below the band the model's observed
// cycles kept (whatif.BelowBandOf, SwitchTPOTBelowBand), for each variant
// of variants; nil for a model never observed, or with the switch off. The
// engine never calls it: the planner parity test does, to compare the floor
// the TPOT mean reads with the planner's on the same cycles.
func (a *Analyzer) TPOTBelowBand(namespace, modelID string, variants []string) map[string]whatif.BelowBand {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.models[reportModel(namespace, modelID)]
	if w == nil || !a.tpotBelowBand {
		return nil
	}
	out := make(map[string]whatif.BelowBand, len(variants))
	for _, v := range variants {
		out[v] = whatif.BelowBandOf(w.below.Evidence(v))
	}
	return out
}

// tpotMeansLocked is the TPOT mean of each variant of decodes at its fill k
// (currentFill), as the analyzer publishes it: with SwitchTPOTBelowBand on,
// whatif.Decode.MeanTPOT with the floor below the band w kept
// (whatif.BelowBandOf); off, the line at the fill. A variant with no fill
// read is left out. Callers hold a.mu.
func (a *Analyzer) tpotMeansLocked(w *modelWindow, rows []domain.ReplicaMetrics, decodes map[string]whatif.Decode) map[string]float64 {
	out := make(map[string]float64, len(decodes))
	for _, v := range slices.Sorted(maps.Keys(decodes)) {
		k, ok := currentFill(rows, v)
		if !ok {
			continue
		}
		d := a.pricedArrivalsLocked(w, decodes[v])
		if !a.tpotBelowBand {
			if d.ArrivalCV2 > 1 || d.BurstSequences > 0 {
				// Priced at the arrivals: the line at the fill a request
				// sees (SwitchDecodeArrivalMeasured, SwitchDecodeFillSpike).
				out[v] = d.Line.ITLAt(d.SeenFill(k))
				continue
			}
			out[v] = d.Line.ITLAt(k)
			continue
		}
		d.BelowBand = whatif.BelowBandOf(w.below.Evidence(v))
		out[v] = d.MeanTPOT(k)
	}
	return out
}
