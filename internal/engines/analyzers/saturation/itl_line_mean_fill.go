package saturation

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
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
//   - a group is one reading: its row's mean fill over the minute its ITL
//     rate covers (domain.ReplicaMetrics.KvUsageForITL) against its ITL;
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

// itlReadsGroups reports whether a variant of role reads its ITL line per
// group under SwitchITLLineMeanFillSEGate: a decode variant, with the switch
// on.
func (a *SaturationAnalyzer) itlReadsGroups(role string) bool {
	return a.itlMeanFillSEGate && domain.CanonicalRole(role) == domain.RoleDecode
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
