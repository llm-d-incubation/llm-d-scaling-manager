package main

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
)

// --prefill-kv-tier-hold turns the hold law's switch on in the replay; its
// default is the planner's switch, off until its score passes.
func TestReplayOptions_KVTierHoldFlag(t *testing.T) {
	assert.False(t, learnreplay.PlannerSwitches()[learnreplay.PackageSLO][slo.SwitchPlannerKVTierHold], "off in the planner")
	on := (&answerFlags{kvTierHold: true}).replayOptions()
	assert.True(t, on.Switches[learnreplay.PackageSLO][slo.SwitchPlannerKVTierHold])
	assert.True(t, on.Switches[learnreplay.PackageSLO][slo.SwitchPlannerKVTier], "the tier switch it refines, with it")
	off := (&answerFlags{}).replayOptions()
	assert.False(t, off.Switches[learnreplay.PackageSLO][slo.SwitchPlannerKVTierHold])
}

// A fleet with no hold law prices no tier row.
func TestTierHitAt_NoHoldLawNoRow(t *testing.T) {
	var sf *servedFleet
	assert.Nil(t, sf.tierHitAt(1))
	assert.Nil(t, (&servedFleet{pf: &pricedFleet{}}).tierHitAt(1))
}
