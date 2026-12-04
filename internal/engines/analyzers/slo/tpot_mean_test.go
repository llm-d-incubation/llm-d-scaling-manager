package slo

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// tpotMeanMean is the default TPOT mean a model observed over 30 cycles
// publishes for its decode variant d1, at a fill of 0.04, under the band's
// bottom, where its pods read a 20 ms ITL, priced on the line 0.02 k + 0.01
// (11 ms at that fill); and the floor below the band the analyzer kept,
// with switches set.
func tpotMeanMean(t *testing.T, switches map[string]bool) (float64, map[string]whatif.BelowBand, whatif.Decode) {
	t.Helper()
	t0 := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	clk := clocktesting.NewFakePassiveClock(t0)
	a := New(nil, nil).WithClock(clk).WithModelRefits(365*24*time.Hour, false)
	require.NoError(t, a.SetSwitchesForReplay(switches))
	in, router := modelInputsCycle()
	in.Config = &config.ScalingPolicy{}
	in.ReplicaMetrics[1].KvUsageInstant, in.ReplicaMetrics[1].KvUsageInstantKnown = 0.04, true
	for i := range 30 {
		clk.SetTime(t0.Add(time.Duration(i) * 15 * time.Second))
		a.beginCycle()
		a.ObserveModelInputs(in, router)
	}
	dec := whatif.Decode{Line: itl.Model{A: 0.02, B: 0.01}, Band: whatif.DefaultBand(), Tier: whatif.TierOLS}
	var mean float64
	for _, p := range a.modelPredictions(in, map[string]whatif.Decode{"d1": dec}) {
		if p.Objective == constants.SLOObjectiveTPOT && p.Variant == "d1" && p.Statistic == constants.SLOStatisticMean && p.Learner == learn.SLO {
			mean = p.Seconds
		}
	}
	return mean, a.TPOTBelowBand("ns", "m", []string{"d1"}), dec
}

// SwitchTPOTBelowBand is on from the constructor. Off, the analyzer keeps no
// reading below the band and publishes the line at the fill as the TPOT
// mean, as before. On, it keeps the decode pod's readings under the band's bottom off
// a ramp (itl.BelowBandKeeper) and publishes the mean the planner reads
// (whatif.Decode.MeanTPOT) through the floor they give (whatif.BelowBandOf):
// the pods' 20 ms floor lies above the line at the band's bottom, so the
// mean is the line read there, 13 ms, held up from the 10.8 ms at the fill.
func TestTPOTBelowBand_TheMeanReadsTheFloorOnlyWithTheSwitch(t *testing.T) {
	assert.True(t, New(nil, nil).tpotBelowBand, "on from the constructor")

	off, offFloor, dec := tpotMeanMean(t, map[string]bool{SwitchTPOTBelowBand: false})
	assert.Nil(t, offFloor, "off: no reading kept")
	assert.Equal(t, dec.Line.ITLAt(0.04), off, "off: the line at the fill")

	on, floor, _ := tpotMeanMean(t, map[string]bool{SwitchTPOTBelowBand: true})
	require.Contains(t, floor, "d1")
	b := floor["d1"]
	assert.True(t, b.Read)
	assert.Equal(t, 0.02, b.LeastITL, "the pods' own ITL below the band")
	assert.Equal(t, 8.0, b.LeastSequences, "no token rate read: the running gauge")
	dec.BelowBand = b
	assert.Equal(t, dec.MeanTPOT(0.04), on, "on: the planner's mean, through the floor")
	assert.Greater(t, on, off, "the floor holds the mean up")
}

// The window forgets a pod unread for the line's horizon
// (itl.BelowBandKeeper.ForgetPodsBefore), so a controller's window holds the
// pods still serving: read again after that long, the pod starts on a ramp
// and its first reading below the band is not kept, where one read again
// within the horizon is steady at once, as the planner's replay reads it.
func TestTPOTBelowBand_APodBackAfterTheHorizonStartsOnARamp(t *testing.T) {
	for name, tc := range map[string]struct {
		gap  time.Duration
		kept int
	}{
		"within the horizon": {gap: itl.DefaultObservationMaxAge - time.Minute, kept: 1},
		"past the horizon":   {gap: itl.DefaultObservationMaxAge + time.Minute, kept: 0},
	} {
		t.Run(name, func(t *testing.T) {
			t0 := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
			clk := clocktesting.NewFakePassiveClock(t0)
			a := New(nil, nil).WithClock(clk).WithModelRefits(365*24*time.Hour, false)
			require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTPOTBelowBand: true}))
			in, router := modelInputsCycle()
			in.Config = &config.ScalingPolicy{}
			in.ReplicaMetrics[1].KvUsageInstant, in.ReplicaMetrics[1].KvUsageInstantKnown = 0.04, true
			last := t0
			for i := range 30 {
				last = t0.Add(time.Duration(i) * 15 * time.Second)
				clk.SetTime(last)
				a.beginCycle()
				a.ObserveModelInputs(in, router)
			}
			readings := func() int {
				w := a.models[reportModel("ns", "m")]
				require.NotNil(t, w)
				r, _ := w.below.Evidence("d1").BelowBand()
				return len(r)
			}
			before := readings()
			require.Positive(t, before, "precondition: the steady pod's readings below the band are kept")
			clk.SetTime(last.Add(tc.gap))
			a.beginCycle()
			a.ObserveModelInputs(in, router)
			assert.Equal(t, before+tc.kept, readings())
		})
	}
}

// The TPOT figures read the line at the fill it was fitted on, the minute's
// mean (domain.ReplicaMetrics.KvUsageForITL), not the instant; and a line on
// the default intercept, which the planner refuses (whatif.PinnedDefaultB),
// publishes no TPOT figure. SwitchTPOTBelowBand is off, so the mean is the
// line's own and not held up by a floor below the band.
func TestModelPredictions_TheLinesFillAndNoneOnTheDefaultB(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	clk := clocktesting.NewFakePassiveClock(t0)
	a := New(nil, nil).WithClock(clk).WithModelRefits(365*24*time.Hour, false)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTPOTBelowBand: false}))
	in, router := modelInputsCycle()
	in.Config = &config.ScalingPolicy{}
	rm := &in.ReplicaMetrics[1]
	rm.KvUsageInstant, rm.KvUsageInstantKnown = 0.04, true
	rm.KvUsageMean, rm.KvUsageMeanKnown = 0.10, true
	for i := range 30 {
		clk.SetTime(t0.Add(time.Duration(i) * 15 * time.Second))
		a.beginCycle()
		a.ObserveModelInputs(in, router)
	}
	tpot := func(dec whatif.Decode) (mean float64, n int) {
		for _, p := range a.modelPredictions(in, map[string]whatif.Decode{"d1": dec}) {
			if p.Objective != constants.SLOObjectiveTPOT || p.Variant != "d1" {
				continue
			}
			n++
			if p.Statistic == constants.SLOStatisticMean && p.Learner == learn.SLO {
				mean = p.Seconds
			}
		}
		return mean, n
	}
	ols := whatif.Decode{Line: itl.Model{A: 0.02, B: 0.01}, Band: whatif.DefaultBand(), Tier: whatif.TierOLS}
	mean, _ := tpot(ols)
	assert.InDelta(t, ols.Line.ITLAt(0.10), mean, 1e-12, "the line at the minute's mean fill, not the instant's 0.04")

	pinned := whatif.Decode{Line: itl.Model{A: 0.02, B: itl.DefaultBaselineSec}, Band: whatif.DefaultBand(), Tier: whatif.TierPinnedB}
	_, n := tpot(pinned)
	assert.Zero(t, n, "a line on the default intercept prices no TPOT")
	pinned.AssumedB = true
	_, n = tpot(pinned)
	assert.Positive(t, n, "a stated B is not the default's")
}
