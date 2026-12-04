package main

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// At the planner's default the flag leaves the replay's options as they
// were; off the default it sets its switch, either way, over the planner's
// default; the request carries it only off the default.
func TestStepMinuteMixture_SetsItsSwitchOnlyOffTheDefault(t *testing.T) {
	def := (&answerFlags{stepMinuteMixture: whatif.DefaultStepMinuteMixture}).replayOptions()
	assert.NotContains(t, def.Switches[learnreplay.PackageSLO], slo.SwitchTTFTStepMinuteMixture, "at the default it is not set")
	got := (&answerFlags{stepMinuteMixture: !whatif.DefaultStepMinuteMixture}).replayOptions()
	v, set := got.Switches[learnreplay.PackageSLO][slo.SwitchTTFTStepMinuteMixture]
	assert.True(t, set, "off the default it is set")
	assert.Equal(t, !whatif.DefaultStepMinuteMixture, v)
	for pkg, m := range got.Switches {
		for name, on := range m {
			if name != slo.SwitchTTFTStepMinuteMixture {
				assert.Equal(t, def.Switches[pkg][name], on, "%s moved with it", name)
			}
		}
	}
	on, ok := learnreplay.PlannerSwitches()[learnreplay.PackageSLO][slo.SwitchTTFTStepMinuteMixture]
	assert.Equal(t, whatif.DefaultStepMinuteMixture, ok, "the planner's switches list it once it is on")
	assert.Equal(t, whatif.DefaultStepMinuteMixture, on)
	require.NoError(t, slo.New(nil, nil).SetSwitchesForReplay(got.Switches[learnreplay.PackageSLO]))
	assert.Equal(t, "slo-ttft-"+stepMinuteMixtureFlag, slo.SwitchTTFTStepMinuteMixture, "the switch is named for its flag")
	assert.Nil(t, stepMinuteRequest(whatif.DefaultStepMinuteMixture))
	for _, v := range []bool{false, true} {
		assert.Equal(t, v, stepMinuteOf(stepMinuteRequest(v)))
	}
}

// Every command that replays a recording takes the flag.
func TestStepMinuteMixture_EveryReplayingCommandTakesIt(t *testing.T) {
	for _, cmd := range []string{"at-replicas", "slo-to-rate", "replicas-to-slo", "backtest", "predict", "day-plan"} {
		out, _ := runCmd(t, cmd, "-h")
		assert.Contains(t, out, "-"+stepMinuteMixtureFlag, cmd)
	}
}

// movingWindow is two hours of 15 s cycles whose rate swings 30% about its
// mean every five minutes.
func movingWindow() *whatif.StepMinuteWindow {
	w := &whatif.StepMinuteWindow{}
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	for i := range 2 * 60 * 4 {
		w.NoteAt(start.Add(time.Duration(i)*15*time.Second), 40*(1+0.3*math.Sin(2*math.Pi*float64(i)/20)))
	}
	return w
}

// With the window kept the fleet carries its mixture, and the TTFT reads at
// least the step mean's; without one, or with the measured sizes, none.
func TestStepMinuteMixture_ThePlannerPricesTheWindowsMixture(t *testing.T) {
	st := learnedState()
	base := fleetOf(t, st, answerFlags{})
	assert.Zero(t, base.fleet.Prefill.NStepMinutes, "no window, no mixture")

	st.Prefill[0].StepMinutes = movingWindow()
	pf := fleetOf(t, st, answerFlags{})
	want, n, _ := st.Prefill[0].StepMinutes.Mixture()
	require.Positive(t, n)
	assert.Equal(t, n, pf.fleet.Prefill.NStepMinutes)
	assert.Equal(t, want, pf.fleet.Prefill.StepMinutes)
	for _, q := range []float64{0, 0.9} {
		a, b := whatif.TTFTAt(base.fleet, 1, q), whatif.TTFTAt(pf.fleet, 1, q)
		at, ok1 := a.(whatif.TTFT)
		bt, ok2 := b.(whatif.TTFT)
		if assert.True(t, ok1 && ok2, "%v %v", a, b) {
			assert.GreaterOrEqual(t, bt.Seconds, at.Seconds*(1-1e-9), "q %g", q)
		}
	}
}
