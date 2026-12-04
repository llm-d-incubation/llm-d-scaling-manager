package slo

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// windowFits has a's refits fit a model that reads the window it was fitted
// on: A0 and the TPOT ratio grow with the window's cycles, so a refit on
// another cycle publishes other figures. slow is how long each of the first
// slowFits TTFT fits takes on the host before it returns; refits counts every
// TTFT fit.
func windowFits(a *Analyzer, slow time.Duration, slowFits int, refits *int) {
	a.fitMixtureWindow = func(cycles []whatif.FitCycle, _ time.Duration, _ int, _ float64, _ whatif.RankMixtureSwitches) whatif.MixtureWindowFit {
		*refits++
		if *refits <= slowFits {
			time.Sleep(slow)
		}
		m := pricedMixture()
		m.Fitted.M.A0 = 0.03 + 1e-4*float64(len(cycles))
		return m
	}
	a.fitTPOTWindow = func(cycles []whatif.FitCycle, _ time.Duration, _, _ int, _ string, _ int) whatif.TPOTWindowFit {
		tp := pricedTPOT()
		tp.Dist.GroupCV2 = 0.01 + 1e-4*float64(len(cycles))
		return tp
	}
}

// replayCycles plays the same two hours of a model's cycles, every 15 s, to
// a fresh analyzer refitting in the foreground at the controller's cadence,
// as a replay of a recording does, and returns every figure it published,
// one line a cycle, and how many refits it ran. The first slowFits refits
// take slow on the host.
func replayCycles(t *testing.T, slow time.Duration, slowFits int) (string, int) {
	t.Helper()
	t0 := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	clk := clocktesting.NewFakePassiveClock(t0)
	a := v2FixesOff(t, tableOff(t, New(nil, nil).WithClock(clk).WithModelRefits(ModelRefitEvery, false)))
	refits := 0
	windowFits(a, slow, slowFits, &refits)
	lines := map[string]whatif.Decode{"d1": {Line: itl.Model{A: 0.02, B: 0.01}}}
	var out strings.Builder
	for i := range 2 * 60 * 4 {
		clk.SetTime(t0.Add(time.Duration(i) * 15 * time.Second))
		in, router := modelInputsCycle()
		in.ArrivalRate = 1 + float64(i%40)/10
		in.Config = ttftPolicy(500 * time.Millisecond)
		fillAllInputs(&in, router)
		in.ReplicaMetrics[1].KvUsageInstant, in.ReplicaMetrics[1].KvUsageInstantKnown = 0.5, true
		a.beginCycle()
		cov := a.ObserveModelInputs(in, router)
		fmt.Fprintf(&out, "%d %s %s", i, cov[whatif.ObjectiveTTFT].Reason, cov[whatif.ObjectiveTPOT].Reason)
		for _, p := range a.modelPredictions(in, lines) {
			fmt.Fprintf(&out, " %+v", p)
		}
		out.WriteByte('\n')
	}
	return out.String(), refits
}

// A replay refits on the recording's clock alone: the same cycles replayed
// twice, once with its first refit taking longer on the host than
// ModelFitBudget, publish byte for byte the same figures on the same
// cycles. The controller's background refit is still timed (the test after
// this one).
//
// Negative control: on the parent (refitModel timing every refit, d14ff5e6)
// the slow first refit doubles the next interval, the slow replay refits
// three times in place of four, and the series differ from the 30th minute.
func TestModelLearners_AReplayRefitsOnTheRecordingsClock(t *testing.T) {
	fast, fastRefits := replayCycles(t, 0, 0)
	slow, slowRefits := replayCycles(t, ModelFitBudget+200*time.Millisecond, 1)
	require.Equal(t, 4, fastRefits, "a refit every ModelRefitEvery of the two hours")
	require.True(t, strings.Contains(fast, "Learner:ttft-mixture"), "the replay published v2 figures")
	assert.Equal(t, fastRefits, slowRefits, "refits")
	if fast != slow {
		f, s := strings.Split(fast, "\n"), strings.Split(slow, "\n")
		for i := range min(len(f), len(s)) {
			if f[i] != s[i] {
				t.Fatalf("the slow replay published other figures from cycle %d:\nfast %s\nslow %s", i, f[i], s[i])
			}
		}
		t.Fatalf("the slow replay published %d lines, the fast one %d", len(s), len(f))
	}
}

// The controller's refit, in the background, is still timed: one over
// ModelFitBudget is counted over budget and puts the next one twice the
// interval away; a foreground refit just as slow is due one interval on.
func TestModelLearners_ABackgroundRefitOverBudgetWaitsTwiceAsLong(t *testing.T) {
	t0 := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	for _, background := range []bool{true, false} {
		a := tableOff(t, New(nil, nil).WithModelRefits(ModelRefitEvery, background))
		refits := 0
		windowFits(a, ModelFitBudget+200*time.Millisecond, 1, &refits)
		w := &modelWindow{prefill: "p1", decode: "d1", counts: map[learn.Reason]int64{}}
		a.refitModel("ns", "m", w, t0)
		require.Equal(t, 1, refits)
		want, over := t0.Add(ModelRefitEvery), int64(0)
		if background {
			want, over = t0.Add(2*ModelRefitEvery), 1
		}
		assert.Equal(t, want, w.refitAt, "background %v: next refit", background)
		assert.Equal(t, over, w.counts[modelOverBudget], "background %v: over-budget count", background)
	}
}
