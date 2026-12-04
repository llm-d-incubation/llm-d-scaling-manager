package slo

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	clocktesting "k8s.io/utils/clock/testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The router's request-processing histogram is paid for only while the
// remainder spread runs (SwitchV2RemainderSpread). Off, the analyzer does
// not ask for it (ReadsRouterProcessing, which the engine hands the
// collector) and its window keeps none of a reading that carries it. On,
// the window keeps it once, as the router's buckets, and a refit's fit pools
// them into the map whatif.FitCycleOf builds (whatif.MixtureCyclesIn). Its
// absence is reported under the TTFT model's missing inputs only while the
// spread runs, and does not change the coverage reason: the spread draws the
// remainder as its line without it.
//
// Negative controls: ownedRouter keeping the buckets with the switch off
// (Mb) fails the off iteration's Nil; MixtureCyclesIn not reading the
// router's buckets (Mc) fails the on iteration's map; a missing histogram not
// reported (Md) fails the Missing assertion.
func TestModelLearners_TheProcessingHistogramIsKeptOnlyForTheSpread(t *testing.T) {
	buckets := []domain.LatencyBucket{{UpperBound: 0.05, Rate: 1}, {UpperBound: math.Inf(1), Rate: 2}}
	t0 := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	for _, on := range []bool{false, true} {
		var fitted []map[float64]float64
		recording := true
		clk := clocktesting.NewFakePassiveClock(t0)
		a := tableOff(t, New(nil, nil).WithClock(clk).WithModelRefits(ModelRefitEvery, false))
		// a's own fit, and its refits run in the foreground, so recording
		// is read only on this goroutine.
		a.fitMixtureWindow = func(cycles []whatif.FitCycle, step time.Duration, slots int, tol float64, sw whatif.RankMixtureSwitches) whatif.MixtureWindowFit {
			if !recording {
				return whatif.FitMixtureWindow(cycles, step, slots, tol, sw)
			}
			for _, c := range cycles {
				s := whatif.MixtureStepOf(whatif.MixtureCyclesIn(cycles, c.At.Add(-time.Nanosecond), c.At), c.At)
				fitted = append(fitted, s.RouterProcessingHist)
			}
			return pricedMixture()
		}
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchV2RemainderSpread: on}))
		assert.Equal(t, on, a.ReadsRouterProcessing(), "the engine asks the collector for it only with the switch")

		in, router := modelInputsCycle()
		fillAllInputs(&in, router)
		router.ProcessingBuckets, router.ProcessingSumRate, router.ProcessingCountRate = buckets, 0.1, 2
		a.beginCycle()
		got := a.ObserveModelInputs(in, router)
		assert.NotContains(t, got[whatif.ObjectiveTTFT].Missing, whatif.InputRouterProcessingHistogram, "on %v: read", on)

		a.mu.Lock()
		w := a.models[reportModel("ns", "m")]
		require.NotNil(t, w)
		require.Len(t, w.cycles, 1)
		kept := w.cycles[0]
		a.mu.Unlock()
		assert.Nil(t, kept.Mixture.RouterProcessingHist, "on %v: never kept as the map", on)
		require.NotNil(t, kept.Router)
		if on {
			assert.Equal(t, buckets, kept.Router.ProcessingBuckets, "kept once, as the router's buckets")
			buckets[0].Rate = 9
			assert.Equal(t, 1.0, kept.Router.ProcessingBuckets[0].Rate, "the window's own copy")
			buckets[0].Rate = 1
		} else {
			assert.Nil(t, kept.Router.ProcessingBuckets, "off: not kept")
		}

		clk.SetTime(t0.Add(time.Minute))
		fitted = nil // the observe's own first refit read the same window
		_, ok := a.RefitModel("ns", "m")
		recording = false // the rest of the iteration fits for real
		require.True(t, ok)
		require.Len(t, fitted, 1)
		if on {
			assert.Equal(t, map[float64]float64{0.05: 1, math.Inf(1): 2}, fitted[0], "the fit pools the map, as the planner's does")
		} else {
			assert.Nil(t, fitted[0])
		}
		a.mu.Lock()
		assert.Nil(t, w.cycles[0].Mixture.RouterProcessingHist, "on %v: the refit leaves the window without the map", on)
		a.mu.Unlock()

		// A router that exports none: reported while the spread runs, and
		// the coverage reason is the one the other inputs give.
		in, router = modelInputsCycle()
		fillAllInputs(&in, router)
		got = a.ObserveModelInputs(in, router)
		if on {
			assert.Equal(t, []string{whatif.InputRouterProcessingHistogram}, got[whatif.ObjectiveTTFT].Missing)
			assert.NotEqual(t, constants.SLOModelSignalMissing, got[whatif.ObjectiveTTFT].Reason, "the spread still prices without it")
		} else {
			assert.Empty(t, got[whatif.ObjectiveTTFT].Missing, "off: not an input")
		}
		assert.Empty(t, got[whatif.ObjectiveTPOT].Missing)
	}
}
