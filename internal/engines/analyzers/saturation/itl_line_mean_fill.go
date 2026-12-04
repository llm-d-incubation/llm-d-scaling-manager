package saturation

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// SwitchITLLineMeanFillSEGate is the replay switch for the decode ITL line
// read per replica at its minute-mean fill, its full fit gated on the slope's
// standard error (itl.Admission.SlopeSEGate).
//
// On a P/D decode fleet of LeaderWorkerSet groups the line was read engine by
// engine (domain.EngineRows), each engine's fill against an ITL its group
// sets: the ranks of a data-parallel group step together (their ITL differs
// by under 1% within a group, by 4-5% across groups), so an engine's own fill
// is the group's with noise, and the slope read against it is biased low by
// 15-50%. The full fit then needed a spread in fill of 0.30 the fleet met in
// under 2% of its minutes, from a window of 20 readings, under two cycles of
// an eleven-group fleet; with nothing above a fill of 0.15 admitted, most of
// the day's readings never reached it. The lines it published read 25-45%
// under the readings at a fill of 0.85.
//
// On, for a decode variant:
//   - a group whose engines step in lockstep (itlReadsGroups: a MoE engine
//     over data-parallel ranks) is one reading: its row's mean fill over the
//     minute its ITL rate covers (domain.ReplicaMetrics.KvUsageForITL)
//     against its ITL; a group of independent engines is read engine by
//     engine, as with the switch off;
//   - the full fit is taken when the slope's relative standard error is at
//     most itl.DefaultSEGateMaxSlopeRelSE (0.05), from a window that holds 30
//     minutes of readings (itl.DefaultObservationMaxAge);
//   - the band's floor is itl.DefaultSEGateMinObservableK where the policy
//     states none (itl.GateFloor).
//
// Every published decode line, every TPOT figure on it and every decode knee
// moves, so it is a model change: off from the constructor, so the controller
// fits as before (issue llm-d-incubation/llm-d-scaling-manager#169 tracks
// its backport), and the capacity planner's value is learnreplay.PlannerSwitches.
const SwitchITLLineMeanFillSEGate = "itl-line-mean-fill-se-gate"

// itlSEGated reports whether a variant of role fits its ITL line under
// SwitchITLLineMeanFillSEGate: a decode variant, with the switch on. Its
// window is the slope's error gate's, and its band floor the gate's
// (itl.GateFloor), whichever rows it reads (itlReadsGroups).
func (a *SaturationAnalyzer) itlSEGated(role string) bool {
	return a.itlMeanFillSEGate && domain.CanonicalRole(role) == domain.RoleDecode
}

// itlReadsGroups reports whether a variant of role, run under params, reads
// a LeaderWorkerSet group whose Pods each run an engine as the group, one
// reading at its row's mean fill, rather than engine by engine
// (domain.EngineRows): under SwitchITLLineMeanFillSEGate, and only where
// the group's engines step in lockstep.
//
// Lockstep is a MoE engine over data-parallel ranks
// (capacity.EngineParams.LockstepMoE, DataParallelSize above 1): every step
// syncs across the group, so the group sets one ITL (its coefficient of
// variation was 0.5% within a group against about 4% across groups on the
// fleet the switch was measured on), and an engine's own fill against it
// is the group's with noise, which biases the slope low. Engines that step
// independently -- a dense model, or a group whose arguments do not say
// MoE -- each set their own ITL from their own fill, and a mean over them
// has no spread on a steady window, where their own fills do: those are
// read engine by engine, as with the switch off.
func (a *SaturationAnalyzer) itlReadsGroups(role string, params *capacity.EngineParams) bool {
	return a.itlSEGated(role) && params.LockstepMoE() && params.DataParallelSize > 1
}

// itlFloorStated reports whether the policy states an ITL band floor of its
// own (analyzerTuning.itlBand.minObservableK): one that stands under the
// gate (itl.GateFloor). A policy's defaults are filled in before it reaches
// the analyzer, so a floor at the default, config.DefaultITLMinObservableK,
// reads as the default, stated or not: the gate lowers it.
func itlFloorStated(policy domain.AnalyzerConfig) bool {
	p, _ := policy.(*config.ScalingPolicy)
	if p == nil {
		return false
	}
	lo := p.AnalyzerTuning.ITLBand.MinObservableK
	return lo > 0 && lo != config.DefaultITLMinObservableK
}
