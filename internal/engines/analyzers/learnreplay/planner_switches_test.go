package learnreplay

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The planner's switches are on in StateAt's replay unless the caller sets
// one, but for the floor's B and the held floor B, and the sequence axis's
// three (listed off: the study held them), and v2's seven tail switches
// (listed off), which are off, and every one is a switch its package
// accepts. Six have passed no scored check. The seventh, the structural
// TTFT's level, is on by default in the planner's backtests only
// (whatif.DefaultPlannerStructuralLevel), never in the replay that prices
// fleets: its level is a step's measured queue, and fleet pricing at any
// other load refuses with it (whatif
// TestStructuralLevel_FleetPricingRefusesAnUnmeasuredLoad).
func TestPlannerSwitches_StateAtTurnsThemOn(t *testing.T) {
	got := withPlannerSwitches(nil)
	require.Equal(t, PlannerSwitches(), got)
	off := map[string]bool{saturation.SwitchITLBaselineFromFloor: true, saturation.SwitchITLFloorBaselineHeld: true,
		saturation.SwitchITLSequenceAxis: true, saturation.SwitchITLLineRowWeighted: true,
		saturation.SwitchITLAggregatedPrefillShare: true, saturation.SwitchK2DerivedWindowMedian: true,
		// The shared knee's unscored switches, off in the planner too in
		// v0.14.1 (the switch audit): no scored check backs them yet.
		saturation.SwitchPlannerKVAtSaturation: true, saturation.SwitchCapAtCPU: true,
		saturation.SwitchCapAtKVTransfer: true, saturation.SwitchPlannerKVTransfer: true}
	for name, on := range got[PackageSaturation] {
		assert.Equal(t, !off[name], on, name)
	}
	for name := range off {
		assert.Contains(t, got[PackageSaturation], name, "the planner sets it off, whatever the constructor says")
	}
	a := saturation.NewSaturationAnalyzer(capacity.NewStore())
	require.NoError(t, a.SetSwitchesForReplay(got[PackageSaturation]))
	offSLO := map[string]bool{slo.SwitchV2MeasuredShape: true, slo.SwitchV2FitP90Closure: true, slo.SwitchV2KVWaitMean: true,
		slo.SwitchV2CoordinatorParts: true,
		slo.SwitchV2PerRequestSlope:  true, slo.SwitchV2SlowestPod: true, slo.SwitchV2Structural: true,
		slo.SwitchV2StructuralLevel: true,
		// Failed its pre-registered score (#636): off in the planner too.
		slo.SwitchV2AggChunked: true,
		// The KV tier's knee: unscored, off in the planner too (v0.14.1).
		slo.SwitchPlannerKVTier: true,
		// The tier hold law (#654): off in the planner until its score passes.
		slo.SwitchPlannerKVTierHold: true}
	assert.True(t, whatif.DefaultPlannerStructuralLevel, "on in the planner's backtests")
	assert.False(t, got[PackageSLO][slo.SwitchV2StructuralLevel], "and off in the replay that prices fleets")
	for name, on := range got[PackageSLO] {
		assert.Equal(t, !offSLO[name], on, name)
	}
	for name := range offSLO {
		assert.Contains(t, got[PackageSLO], name, "the planner sets it off, whatever the constructor says")
	}
	require.NoError(t, slo.New(nil, nil).SetSwitchesForReplay(got[PackageSLO]))

	// A caller's own setting wins, and its other switches are kept.
	mine := map[string]map[string]bool{
		PackageSaturation: {saturation.SwitchPrefillAEngineTiming: false, saturation.SwitchPrefillAQuadratic: false},
	}
	got = withPlannerSwitches(mine)
	assert.False(t, got[PackageSaturation][saturation.SwitchPrefillAEngineTiming])
	assert.False(t, got[PackageSaturation][saturation.SwitchPrefillAQuadratic])
	assert.True(t, got[PackageSaturation][saturation.SwitchITLAdaptiveBandFloor])
	assert.True(t, mine[PackageSaturation][saturation.SwitchPrefillAEngineTiming] == false &&
		len(mine[PackageSaturation]) == 2, "the caller's map is not written")
}

// The TTFT model's switches as v0.12.3 ships them: the served peak on a
// fleet that never queued and the speculating decode row's held TTFT are
// on; every other TTFT switch is off, and only an explicit replay option
// (the capacity planner's --experimental-ttft) turns one on.
func TestPlannerSwitches_TheTTFTModelStates(t *testing.T) {
	sw := PlannerSwitches()
	assert.True(t, sw[PackageSaturation][saturation.SwitchPrefillVPServedUnqueued])
	assert.True(t, sw[PackageSLO][slo.SwitchTTFTDecodeSpeculatingHeld])
	for _, name := range []string{saturation.SwitchPrefillVPWindowBest, saturation.SwitchPrefillVPAtServedWork,
		saturation.SwitchPrefillVPOccupancyPlateau, saturation.SwitchPrefillVPPromptCoverage,
		saturation.SwitchPrefillVPLoneRate, saturation.SwitchPrefillVPServiceLine, saturation.SwitchPrefillHitAtCount,
		saturation.SwitchPrefillFLoadCurve} {
		assert.NotContains(t, sw[PackageSaturation], name, "off in the planner by default")
	}
	for _, name := range []string{slo.SwitchTTFTComputedHit, slo.SwitchTTFTTierLoad, slo.SwitchTTFTTierKVWait,
		slo.SwitchTTFTPSByEngine, slo.SwitchTTFTHopWindowMeans, slo.SwitchTTFTCachedTokenCost} {
		assert.NotContains(t, sw[PackageSLO], name, "off in the planner by default")
	}
}

// The planner's two TTFT defaults that used to come from flags alone are
// listed here, at the values whatif states for the planner, so one list
// says what is on for it; the controller's constructor keeps both off
// (slo's TestParity_ThePlannerTTFTDefaultsAreOffFromTheConstructor).
func TestPlannerSwitches_TheRouterWaitAndAcrossCountsDefaults(t *testing.T) {
	sw := PlannerSwitches()[PackageSLO]
	on, set := sw[slo.SwitchTTFTRouterWaitInPrefill]
	assert.True(t, set)
	assert.Equal(t, whatif.DefaultRouterWaitInPrefill, on)
	on, set = sw[slo.SwitchTTFTImbalanceAcrossCounts]
	assert.True(t, set)
	assert.Equal(t, whatif.DefaultPlannerImbalanceAcrossCounts, on)
}

// The prefill side's v3 parts are on in the planner, provisional, with the
// measured prompt sizes' queue beneath them as their prerequisite: StateAt's
// replay turns both on unless the caller sets them, and a caller that sets
// v3 off sets both off (the capacity planner's --prefill-v3=false). The slo
// analyzer's constructor keeps both off (slo's
// TestTTFTPrefillV3_OffFromTheConstructor, issue #169).
func TestPlannerSwitches_ThePrefillV3IsOnWithTheQueueTailBeneath(t *testing.T) {
	sw := PlannerSwitches()[PackageSLO]
	assert.True(t, sw[slo.SwitchTTFTPrefillV3], "v3, provisional")
	assert.True(t, sw[slo.SwitchTTFTPrefillQueueTail], "its prerequisite")

	gz, err := os.ReadFile(filepath.Join("testdata", "goldens", "ttft-three-pods", RecordingName))
	require.NoError(t, err)
	rec, err := gunzip(gz)
	require.NoError(t, err)
	st, err := StateAt(context.Background(), rec, Options{}, StateQuery{})
	require.NoError(t, err)
	require.NotEmpty(t, st.Prefill, "precondition: a prefill variant")
	for _, ps := range st.Prefill {
		assert.True(t, ps.V3 && ps.QueueTail, "%s: on by default", ps.Variant)
	}
	off := Options{Switches: map[string]map[string]bool{PackageSLO: {slo.SwitchTTFTPrefillV3: false, slo.SwitchTTFTPrefillQueueTail: false}}}
	st, err = StateAt(context.Background(), rec, off, StateQuery{})
	require.NoError(t, err)
	require.NotEmpty(t, st.Prefill)
	for _, ps := range st.Prefill {
		assert.False(t, ps.V3 || ps.QueueTail, "%s: off where the caller sets them off", ps.Variant)
	}
}

// The planner prices each backtest step at its own output spread by default
// (saturation.SwitchBacktestStepOutputDispersion, issue
// llm-d-incubation/llm-d-scaling-manager#274), and StateAt's replay turns it
// on unless the caller sets it; the controller's constructor keeps it off
// (TestPlannerSwitches_OffFromTheConstructor).
func TestPlannerSwitches_TheStepOutputDispersionIsOn(t *testing.T) {
	on, set := PlannerSwitches()[PackageSaturation][saturation.SwitchBacktestStepOutputDispersion]
	assert.True(t, set, "PlannerSwitches names the step spread")
	assert.True(t, on, "the planner prices each backtest step at its own output spread")
	assert.True(t, withPlannerSwitches(nil)[PackageSaturation][saturation.SwitchBacktestStepOutputDispersion])
}

// The share split's claim for a growing queue is not the planner's: the
// capacity planner runs no share split, so PlannerSwitches does not list it
// and the planner's replay runs it off, as the controller's constructor does.
func TestPlannerSwitches_TheShareSplitClaimIsLeftOut(t *testing.T) {
	assert.NotContains(t, PlannerSwitches()[PackageSaturation], saturation.SwitchShareSplitCappedBacklog)
	assert.False(t, withPlannerSwitches(nil)[PackageSaturation][saturation.SwitchShareSplitCappedBacklog])
}

// The latency estimates are on for the planner (slo.SwitchLatencyEstimates);
// the controller's constructor keeps them off (slo's
// TestLatencyEstimates_OffFromTheConstructor).
func TestPlannerSwitches_TheLatencyEstimatesAreOn(t *testing.T) {
	on, set := PlannerSwitches()[PackageSLO][slo.SwitchLatencyEstimates]
	assert.True(t, set, "PlannerSwitches names the estimates")
	assert.True(t, on, "every figure the planner is asked for carries an estimate")
}

// The class table is on for the planner (slo.SwitchClassTable): its replay
// picks the models the class earns, as its answers do, and the controller's
// constructor runs it on as well (slo's TestClassTable_OnFromTheConstructor).
func TestPlannerSwitches_TheClassTableIsOn(t *testing.T) {
	on, set := PlannerSwitches()[PackageSLO][slo.SwitchClassTable]
	assert.True(t, set, "PlannerSwitches names the class table")
	assert.True(t, on, "the planner picks its models by class")
}

// The planner reads its TPOT mean through the floor below the band, so its
// replay of the slo analyzer does too (slo.SwitchTPOTBelowBand). That the
// controller's constructor does not is held in the slo package
// (TestTPOTBelowBand_TheMeanReadsTheFloorOnlyWithTheSwitch).
func TestPlannerSwitches_TheTPOTMeanReadsTheFloor(t *testing.T) {
	on, set := PlannerSwitches()[PackageSLO][slo.SwitchTPOTBelowBand]
	assert.True(t, set, "PlannerSwitches names the shared TPOT mean")
	assert.True(t, on, "the planner's mean reads the floor below the band")
}
