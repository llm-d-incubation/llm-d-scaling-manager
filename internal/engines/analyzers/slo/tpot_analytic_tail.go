package slo

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchTPOTAnalyticTail is the replay switch that prices a TPOT objective
// stated at a percentile (slo.tpot.percentile) on the decode station's own
// analytic tail (whatif.AnalyticTail, docs/plans/engine/model-port-1208.md
// components 2 and 5): the percentile target is turned into the mean TPOT at
// which the margined percentile meets it (whatif.AnalyticTail.MeanFor), and
// the variant is priced at that mean as before. The tail is read off the
// variant's own line, its KV capacity, the fleet's tokens a running sequence
// and output length, and, on a speculating engine, k
// (EngineParams.SpeculativeTokens) and the accepted drafts a step its rows
// measure.
//
// The SLO analyzer only observes; the saturation analyzer's switch of the
// same name (saturation.SwitchTPOTAnalyticTail) sizes the replicas the same
// way, and one LLMSM_ANALYZER_SWITCHES entry sets both.
//
// Off, a percentile objective is priced as a mean of its target, which is
// lenient by R_q. The switch is on from the constructor since decode C39 was
// made final (2026-12-09), and in the capacity planner's replay
// (learnreplay.PlannerSwitches). A mean objective (no percentile) is priced
// as it is either way.
const SwitchTPOTAnalyticTail = "slo-tpot-analytic-tail"

// tpotMeanTarget is the mean TPOT, in seconds, variant vs is priced at for
// the policy's TPOT objective of target seconds: target itself for a mean
// objective, with the switch off, or where the tail cannot be read (no line,
// no capacity, no output length); otherwise the analytic tail's mean for the
// percentile (SwitchTPOTAnalyticTail), at the decode's eps (StepShares)
// and the accepted drafts input's rows read. analytic says the tail set it.
func (a *Analyzer) tpotMeanTarget(cfg *config.ScalingPolicy, input domain.AnalyzerInput, vs domain.VariantReplicaState,
	fleet fleetReading, r itl.Reading, line itl.Model, capTokens float64, params *capacity.EngineParams, target float64) (mean float64, analytic bool) {
	if !a.tpotAnalyticTail || cfg == nil || !(target > 0) {
		return target, false
	}
	p := cfg.SLO.TPOTPercentile()
	if p == 0 {
		return target, false
	}
	spec := whatif.SpecDecode{Tokens: params.SpeculativeTokens(), Accepted: acceptedPerStep(input.ReplicaMetrics, vs.VariantName)}
	eps := a.stepShare(input, vs.VariantName)
	decode := whatif.Decode{Line: stepShareLine(r, line, eps), CapacityTokens: capTokens, SingleStepShare: eps,
		StepEngines: a.stepEngines(input, vs.VariantName)}
	tail := whatif.NewAnalyticTail(decode, float64(p)/100,
		fleet.shape.KVreq, fleet.shape.AvgOutputTokens, spec)
	if !tail.Valid() {
		return target, false
	}
	m := tail.MeanFor(target)
	if !(m > 0) || !whatif.Finite(m) {
		return target, false
	}
	return m, true
}

// acceptedPerStep is the mean accepted drafts a step over variant's rows that
// read it, 0 where none did (a non-speculating engine, or no reading yet:
// the analytic tail then prices the steady law).
func acceptedPerStep(rows []domain.ReplicaMetrics, variant string) float64 {
	var sum float64
	var n int
	for _, rm := range rows {
		if rm.VariantName == variant && rm.SpecAcceptedPerStepKnown && whatif.Finite(rm.SpecAcceptedPerStep) {
			sum += rm.SpecAcceptedPerStep
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}
