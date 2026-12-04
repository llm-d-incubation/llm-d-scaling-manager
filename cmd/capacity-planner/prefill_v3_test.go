package main

import (
	"flag"
	"io"
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// withV3Off is sw, cloned, with the v3 parts and the queue tail beneath them
// set off: the switches replayOptions sets for answer flags with neither
// --prefill-v3 nor --prefill-queue-tail.
func withV3Off(sw map[string]map[string]bool) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for pkg, set := range sw {
		out[pkg] = maps.Clone(set)
	}
	if out[learnreplay.PackageSLO] == nil {
		out[learnreplay.PackageSLO] = map[string]bool{}
	}
	out[learnreplay.PackageSLO][slo.SwitchTTFTPrefillQueueTail] = false
	out[learnreplay.PackageSLO][slo.SwitchTTFTPrefillV3] = false
	return out
}

// The v3 parts are on by default on every command that takes the flag, with
// the queue tail beneath them as their prerequisite only; --prefill-v3=false
// sets both off, and the queue tail alone is still asked for by its own
// flag.
func TestPrefillV3_OnByDefaultWithTheQueueTailBeneath(t *testing.T) {
	require.True(t, plannerPrefillV3, "on in the planner's switches")
	for _, cmd := range []string{"at-replicas", "slo-to-rate", "replicas-to-slo", "backtest", "predict", "day-plan"} {
		out, _ := runCmd(t, cmd, "-h")
		assert.Contains(t, out, "-"+prefillV3Flag, cmd)
		assert.Contains(t, out, "provisional (DEV-validated, sealed confirmation pending)", cmd)
	}
	fs := flag.NewFlagSet("q", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var f answerFlags
	f.register(fs)
	assert.True(t, f.prefillV3, "--prefill-v3 defaults on")
	assert.False(t, f.queueTail, "--prefill-queue-tail defaults off: v3 turns the switch on, not the flag")

	pkg, tail, v3 := learnreplay.PackageSLO, slo.SwitchTTFTPrefillQueueTail, slo.SwitchTTFTPrefillV3
	on := (&answerFlags{prefillV3: true}).replayOptions().Switches[pkg]
	assert.Equal(t, map[string]bool{tail: true, v3: true}, on, "v3 and the queue tail beneath it")
	off := (&answerFlags{prefillV3: false}).replayOptions().Switches[pkg]
	assert.Equal(t, map[string]bool{tail: false, v3: false}, off, "--prefill-v3=false: both off, over the planner's default")
	alone := (&answerFlags{queueTail: true}).replayOptions().Switches[pkg]
	assert.Equal(t, map[string]bool{tail: true, v3: false}, alone, "the queue tail alone")
	require.NoError(t, slo.New(nil, nil).SetSwitchesForReplay(on))
}

// The v3 parts state nothing outside, on or off; the queue tail beneath them
// states nothing either, and alone it is outside, in the answer's envelope
// and in its self-check. A served state with v3 prices each backtest step's
// sizes.
func TestPrefillV3_ReadsProvisionalNotOutside(t *testing.T) {
	assert.Empty(t, (&answerFlags{prefillV3: true, set: map[string]bool{}}).statedOutside(), "v3 on")
	assert.Empty(t, (&answerFlags{prefillV3: false, set: map[string]bool{}}).statedOutside(), "v3 off")
	assert.Empty(t, (&answerFlags{prefillV3: true, queueTail: true, set: map[string]bool{}}).statedOutside(), "the queue tail beneath v3")
	assert.Equal(t, []string{"--" + queueTailFlag}, (&answerFlags{queueTail: true, set: map[string]bool{}}).statedOutside(), "the queue tail alone")

	st, err := (&answerFlags{prefillV3: true, queueTail: true, set: map[string]bool{}, imbalanceAcrossCounts: plannerImbalanceAcrossCounts}).stated()
	require.NoError(t, err)
	assert.Empty(t, st.Replayed)
	assert.False(t, st.Outside)
	st, err = (&answerFlags{prefillV3: false, set: map[string]bool{}, imbalanceAcrossCounts: plannerImbalanceAcrossCounts}).stated()
	require.NoError(t, err)
	assert.Equal(t, []string{"--" + prefillV3Flag + "=false"}, st.Replayed, "off is replayed away from the default")
	assert.False(t, st.Outside, "and inside, as before v3 was the default")

	assert.True(t, (&servedState{prefillV3: true}).PricesQueueTail())
	assert.False(t, (&servedState{}).PricesQueueTail())
}

// A TTFT priced with the v3 parts says it is provisional in its -o json
// basis, and so does a rate priced from one; a figure without the flag says
// nothing (the negative).
func TestPrefillV3_TheBasisSaysProvisional(t *testing.T) {
	v3 := []whatif.Flag{whatif.UnvalidatedTTFT, whatif.PrefillQueueTail, whatif.PrefillV3}
	got := toWireTTFT(whatif.TTFT{Seconds: 0.4, Flags: v3})
	require.NotNil(t, got.Answer)
	assert.Equal(t, whatif.PrefillV3Provisional, got.Answer.Basis.Provisional)
	assert.Contains(t, got.Answer.Basis.Provisional, "provisional: ")
	assert.Contains(t, got.Answer.Basis.Provisional, "sealed confirmation pending")
	rate := toWire(whatif.Answer{Value: 3, Flags: v3}, unitRate)
	require.NotNil(t, rate.Answer)
	assert.Equal(t, whatif.PrefillV3Provisional, rate.Answer.Basis.Provisional)

	// The negative: the queue tail alone, or the classic prefill side, is
	// not provisional.
	for _, flags := range [][]whatif.Flag{nil, {whatif.UnvalidatedTTFT}, {whatif.UnvalidatedTTFT, whatif.PrefillQueueTail}} {
		assert.Empty(t, toWireTTFT(whatif.TTFT{Seconds: 0.4, Flags: flags}).Answer.Basis.Provisional, "%v", flags)
		assert.Empty(t, toWire(whatif.Answer{Value: 3, Flags: flags}, unitRate).Answer.Basis.Provisional, "%v", flags)
	}
}
