package main

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// --prefill-queue-tail with --prefill-v3=false turns on its switch alone
// and nothing else, the v3 parts set off; the planner turns it on only
// beneath v3, and the slo analyzer accepts it.
func TestQueueTail_TurnsOnItsSwitch(t *testing.T) {
	got := (&answerFlags{queueTail: true}).replayOptions()
	assert.Equal(t, map[string]map[string]bool{learnreplay.PackageSLO: {slo.SwitchTTFTPrefillQueueTail: true, slo.SwitchTTFTPrefillV3: false}}, got.Switches)
	planner := learnreplay.PlannerSwitches()[learnreplay.PackageSLO]
	assert.True(t, planner[slo.SwitchTTFTPrefillQueueTail] && planner[slo.SwitchTTFTPrefillV3], "on in the planner beneath v3 only")
	require.NoError(t, slo.New(nil, nil).SetSwitchesForReplay(got.Switches[learnreplay.PackageSLO]))
	assert.Equal(t, "slo-ttft-"+queueTailFlag, slo.SwitchTTFTPrefillQueueTail, "the switch is named for its flag")
	assert.Equal(t, []string{"--" + queueTailFlag}, (&answerFlags{queueTail: true, set: map[string]bool{}}).statedOutside())
	assert.True(t, (&servedState{queueTail: true}).PricesQueueTail())
	assert.False(t, (&servedState{}).PricesQueueTail())
}

// Every command that replays a recording takes the flag, with one help.
func TestQueueTail_EveryReplayingCommandTakesIt(t *testing.T) {
	for _, cmd := range []string{"at-replicas", "slo-to-rate", "replicas-to-slo", "backtest", "predict", "day-plan"} {
		out, _ := runCmd(t, cmd, "-h")
		assert.Contains(t, out, "-"+queueTailFlag, cmd)
	}
}

// With the switch, the window's sizes are priced at the prefill engines'
// step budget, flagged; a backtest
// step's stated sizes win over them; a typed cv with none stated, an
// unknown budget, no chunked prefill, or the switch off price none.
func TestQueueTail_TheSizesAtTheEnginesBudget(t *testing.T) {
	st := learnedState()
	st.Prefill[0].PromptWindow = tailWindow()
	st.Prefill[0].QueueTail = true
	params := &capacity.EngineParams{EffectiveMaxBatchedTokens: 8192, ChunkedPrefillEnabled: true}
	st.Variants = []learnreplay.VariantState{{Variant: "pre", Params: params}}

	pf := fleetOf(t, st, answerFlags{})
	s := pf.fleet.Prefill.QueueTail
	require.True(t, s.Set(), "no sizes priced")
	want, ok := st.Prefill[0].PromptWindow.SizesWithin(pf.contextTokens)
	require.True(t, ok)
	assert.Equal(t, want.Points, s.Points)
	assert.Equal(t, 8192.0, s.Budget)
	r := whatif.TTFTAt(pf.fleet, 1, 0.9)
	if v, ok := r.(whatif.TTFT); assert.True(t, ok, "%v", r) {
		assert.True(t, slices.Contains(v.Flags, whatif.PrefillQueueTail), "%v", v.Flags)
	}

	stated := want
	stated.Points[0].Share = 0.97
	pf = fleetOf(t, st, answerFlags{assumePromptCV: 2, statedPromptSizes: &stated}, "assume-prompt-cv")
	assert.Equal(t, stated.Points, pf.fleet.Prefill.QueueTail.Points, "the step's own sizes")
	pf = fleetOf(t, st, answerFlags{assumePromptCV: 2}, "assume-prompt-cv")
	assert.False(t, pf.fleet.Prefill.QueueTail.Set(), "a typed cv carries no sizes")

	params.ChunkedPrefillEnabled = false
	pf = fleetOf(t, st, answerFlags{})
	assert.False(t, pf.fleet.Prefill.QueueTail.Set(), "no chunked prefill")
	params.ChunkedPrefillEnabled = true

	st.Variants = nil
	pf = fleetOf(t, st, answerFlags{})
	assert.False(t, pf.fleet.Prefill.QueueTail.Set(), "no budget known")

	st.Variants = []learnreplay.VariantState{{Variant: "pre", Params: params}}
	st.Prefill[0].QueueTail = false
	pf = fleetOf(t, st, answerFlags{statedPromptSizes: &stated})
	assert.False(t, pf.fleet.Prefill.QueueTail.Set(), "the switch off prices none")
}
