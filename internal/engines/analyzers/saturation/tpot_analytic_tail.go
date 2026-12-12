package saturation

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchTPOTAnalyticTail is the replay switch that sizes a decode replica
// for a TPOT objective stated at a percentile (slo.tpot.percentile) at the
// mean TPOT that meets it on the decode's analytic tail
// (whatif.AnalyticTail.MeanFor; docs/plans/engine/model-port-1208.md,
// components 2 and 5), where the TPOT objective sizes it: the k2 bound at
// the objective (SwitchK2BatchAtITLTarget) and the planner's fill
// (SwitchDecodeAtPlannerFill). The tail reads the variant's line, the
// replica's KV capacity, the fleet's KV a request and output, and on a
// speculating engine k and the accepted drafts a step the replica
// measures.
//
// The SLO analyzer's switch of the same name (slo.SwitchTPOTAnalyticTail)
// prices its observed figures the same way; one LLMSM_ANALYZER_SWITCHES
// entry sets both. Off, a percentile objective is sized as a mean of its
// target, lenient by R_q. On from the constructor since decode C39 was made
// final (2026-12-09), and in the capacity planner's replay
// (learnreplay.PlannerSwitches).
const SwitchTPOTAnalyticTail = "slo-tpot-analytic-tail"

// tpotMeanTarget is the mean TPOT, seconds, rm's replica is sized at for
// the policy's TPOT objective (sloTPOTTarget): the objective itself for a
// mean, with the switch off, or where the tail cannot be read; otherwise
// the analytic tail's mean for the percentile. kvReq and outputTokens are
// the fleet's KV a request and mean output.
func (c *cycle) tpotMeanTarget(rm domain.ReplicaMetrics, kvReq, outputTokens float64, params *capacity.EngineParams) float64 {
	tpot := sloTPOTTarget(c.cfg)
	if !c.a.tpotAnalyticTail || !(tpot > 0) || !whatif.Finite(tpot) {
		return tpot
	}
	p := c.cfg.SLO.TPOTPercentile()
	if p == 0 {
		return tpot
	}
	capacityTokens := float64(rm.TotalKvCapacityTokens)
	if r, ok := c.busiestRatio(rm.VariantName, params); ok {
		capacityTokens /= r
	}
	spec := whatif.SpecDecode{Tokens: params.SpeculativeTokens()}
	if rm.SpecAcceptedPerStepKnown && whatif.Finite(rm.SpecAcceptedPerStep) {
		spec.Accepted = rm.SpecAcceptedPerStep
	}
	eps := c.a.StepShare(c.input.Namespace, c.input.ModelID, rm.VariantName, c.rolesByVariant[rm.VariantName])
	tail := whatif.NewAnalyticTail(whatif.Decode{Line: c.stepShareLine(rm.VariantName, eps), CapacityTokens: capacityTokens, SingleStepShare: eps,
		StepEngines: c.stepEngines(rm.VariantName, c.rolesByVariant[rm.VariantName], params)},
		float64(p)/100, kvReq, outputTokens, spec)
	if !tail.Valid() {
		return tpot
	}
	if m := tail.MeanFor(tpot); m > 0 && whatif.Finite(m) {
		return m
	}
	return tpot
}
