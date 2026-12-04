package main

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// --prefill-chunked-tail-ps turns on its switch and nothing else, one the
// planner leaves off by default and the slo analyzer accepts.
func TestChunkedTailPS_TurnsOnItsSwitch(t *testing.T) {
	got := (&answerFlags{chunkedTailPS: true}).replayOptions()
	assert.Equal(t, withV3Off(map[string]map[string]bool{learnreplay.PackageSLO: {slo.SwitchTTFTChunkedTailPS: true}}), got.Switches)
	assert.NotContains(t, learnreplay.PlannerSwitches()[learnreplay.PackageSLO], slo.SwitchTTFTChunkedTailPS)
	require.NoError(t, slo.New(nil, nil).SetSwitchesForReplay(got.Switches[learnreplay.PackageSLO]))
	assert.Equal(t, "slo-ttft-"+chunkedTailPSFlag[len("prefill-"):], slo.SwitchTTFTChunkedTailPS, "the flag is named for its switch")
	assert.Equal(t, []string{"--" + chunkedTailPSFlag}, (&answerFlags{chunkedTailPS: true, set: map[string]bool{}}).statedOutside())
	assert.True(t, (&servedState{chunkedTailPS: true}).PricesChunkedTail())
	assert.False(t, (&servedState{}).PricesChunkedTail())
}

// Every command that replays a recording takes the flag, with one help.
func TestChunkedTailPS_EveryReplayingCommandTakesIt(t *testing.T) {
	for _, cmd := range []string{"at-replicas", "slo-to-rate", "replicas-to-slo", "backtest", "predict", "day-plan"} {
		out, _ := runCmd(t, cmd, "-h")
		assert.Contains(t, out, "-"+chunkedTailPSFlag, cmd)
	}
}

// tailWindow is a prompt window with a long tail: 98% of the requests in
// (1000, 2000], 1.5% in (5000, 10000] and 0.5% in (100000, 200000], 2400
// computed tokens a request.
func tailWindow() *whatif.PromptWindow {
	w := &whatif.PromptWindow{}
	for i := range whatif.PromptWindowMinCycles {
		w.Note([]domain.ReplicaMetrics{{Ready: true, PrefillComputedTokenRate: 2400, PrefillComputedTokenRateKnown: true,
			RequestRate: 1, RequestRateKnown: true, ComputedTokensBuckets: []domain.LengthBucket{
				{UpperBound: 1000, Rate: 0}, {UpperBound: 2000, Rate: 0.98}, {UpperBound: 10000, Rate: 0.995},
				{UpperBound: 200000, Rate: 1}, {UpperBound: math.Inf(1), Rate: 1}}}}, i, time.Unix(int64(60*i), 0))
	}
	return w
}

// With the switch, the window's body is read at the prefill engines' step
// budget and priced, flagged; a backtest step's stated body wins over it; a
// typed cv with no body, an unknown budget, or the switch off price none.
func TestChunkedTailPS_TheBodyAtTheStepBudget(t *testing.T) {
	st := learnedState()
	st.Prefill[0].PromptWindow = tailWindow()
	st.Prefill[0].ChunkedTailPS = true
	st.Variants = []learnreplay.VariantState{{Variant: "pre", Params: &capacity.EngineParams{EffectiveMaxBatchedTokens: 8192}}}

	pf := fleetOf(t, st, answerFlags{})
	b := pf.fleet.Prefill.ChunkedTail
	require.True(t, b.Set(), "no body priced")
	want, ok := st.Prefill[0].PromptWindow.BodyWithin(8192, pf.contextTokens)
	require.True(t, ok)
	assert.Equal(t, want, b)
	assert.Equal(t, 10000.0, b.Cut)
	r := whatif.TTFTAt(pf.fleet, 1, 0)
	if v, ok := r.(whatif.TTFT); assert.True(t, ok, "%v", r) {
		assert.True(t, slices.Contains(v.Flags, whatif.ChunkedTailShared), "%v", v.Flags)
	}

	stated := whatif.PromptBody{Cut: 10000, CV: 0.8, RequestShare: 0.99, WorkShare: 0.75}
	pf = fleetOf(t, st, answerFlags{assumePromptCV: 2, statedPromptBody: &stated}, "assume-prompt-cv")
	assert.Equal(t, stated, pf.fleet.Prefill.ChunkedTail, "the step's own body")
	pf = fleetOf(t, st, answerFlags{assumePromptCV: 2}, "assume-prompt-cv")
	assert.False(t, pf.fleet.Prefill.ChunkedTail.Set(), "a typed cv carries no body")

	st.Variants = nil
	pf = fleetOf(t, st, answerFlags{})
	assert.False(t, pf.fleet.Prefill.ChunkedTail.Set(), "no budget known")

	st.Variants = []learnreplay.VariantState{{Variant: "pre", Params: &capacity.EngineParams{EffectiveMaxBatchedTokens: 8192}}}
	st.Prefill[0].ChunkedTailPS = false
	pf = fleetOf(t, st, answerFlags{statedPromptBody: &stated})
	assert.False(t, pf.fleet.Prefill.ChunkedTail.Set(), "the switch off prices none")
}
