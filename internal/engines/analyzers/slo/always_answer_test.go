package slo

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// With SwitchAlwaysAnswer an online ask over the target at every count
// searched is the largest, flagged SLOUnmetAtMax, never under the running
// count; off (the default, and the test's own negative control)
// it asks nothing, as before.
func TestAlwaysAnswer_TheOnlineAskAnswersTheLargestCount(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	now := t0.Add(6*time.Minute + 5*time.Second)
	m := tpotModel(t0, 0, 0) // no slope learned: no count's upper bound falls
	n, _ := m.ask(constants.SLOObjectiveTPOT, tpotMean, 0.041, 2, now)
	assert.Zero(t, n, "off: nothing asked")

	m.always = true
	n, reason := m.ask(constants.SLOObjectiveTPOT, tpotMean, 0.041, 2, now)
	assert.Equal(t, onlineMaxAskFactor*2, n)
	assert.Equal(t, string(whatif.SLOUnmetAtMax), reason)
	assert.GreaterOrEqual(t, n, 2, "never under the running count")

	// A target the running count meets is the model's own answer, as off.
	n, _ = m.ask(constants.SLOObjectiveTPOT, tpotMean, 1, 2, now)
	assert.Zero(t, n, "met on an anchor: nothing asked, with the switch or without")
}

// With SwitchAlwaysAnswer the prefill ask where no count up to
// maxPrefillAskFactor times the pods meets the target is that largest count;
// off it asks nothing. A target some count meets asks the same with it.
func TestAlwaysAnswer_ThePrefillAskAnswersTheLargestCount(t *testing.T) {
	in := fallbackInputs(true)
	tight := whatif.TTFTTarget{Seconds: 1e-4, Percentile: 0.9}
	_, ok := prefillAsk(in, 1, tight)
	assert.False(t, ok, "off: nothing asked")

	in.always = true
	n, ok := prefillAsk(in, 1, tight)
	assert.True(t, ok)
	assert.Equal(t, maxPrefillAskFactor*in.pods, n)

	loose := whatif.TTFTTarget{Seconds: 60, Percentile: 0.9}
	off := fallbackInputs(true)
	nOff, okOff := prefillAsk(off, 1, loose)
	nOn, okOn := prefillAsk(in, 1, loose)
	assert.Equal(t, okOff, okOn)
	assert.Equal(t, nOff, nOn, "a count that meets is asked the same")
}
