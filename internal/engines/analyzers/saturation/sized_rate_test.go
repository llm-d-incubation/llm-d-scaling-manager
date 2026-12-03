package saturation

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/settle/settlerow"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// sizedRateRun runs one cycle a rate of rates over the same three decode
// replicas and returns the last cycle's result.
func sizedRateRun(t *testing.T, on bool, rates []float64) *domain.AnalyzerResult {
	t.Helper()
	r := itlRig(t, map[string]bool{SwitchDemandAtSizedRate: on})
	var res *domain.AnalyzerResult
	for _, rate := range rates {
		rows := itlSettleFleet()
		states := decodeVariants("v")
		states[0].CurrentReplicas = len(rows)
		r.tr.Observe(settleModel("test-ns", "test-model"), settlerow.Of(rows, map[string]string{"v": domain.RoleDecode}), r.now)
		in := makeAnalyzerInput(rows, states)
		in.ArrivalRate = rate
		var err error
		res, err = r.a.Analyze(context.Background(), in)
		require.NoError(t, err)
		r.now = r.now.Add(restartCycle)
	}
	require.Len(t, res.VariantCapacities, 1)
	return res
}

// swingRates is 24 cycles of a rate that swings between 6 and 14 requests a
// second, far past its counting noise, ending on a cycle at 10.
func swingRates() []float64 {
	out := make([]float64, 0, 24)
	for i := range 23 {
		out = append(out, []float64{6, 10, 14}[i%3])
	}
	return append(out, 10)
}

// On, the demand is the resident KV scaled to the rate the planner sizes a
// bucket for: the p95 less counting noise of the trailing five minutes'
// rates (whatifapi.P95ModulationRate, the day plan's own reader), over this
// cycle's. Off (the negative control), the cycle's own KV, whatever the
// rates. On a steady rate the two agree.
func TestDemandAtSizedRate_ThroughAnalyze(t *testing.T) {
	rates := swingRates()
	off := sizedRateRun(t, false, rates)
	on := sizedRateRun(t, true, rates)
	var window []whatifapi.SeriesSample
	at := itlSettleT0
	for _, r := range rates {
		window = append(window, whatifapi.SeriesSample{At: at, Rate: r})
		at = at.Add(restartCycle)
	}
	window = window[len(window)-20:]
	sized := whatifapi.P95ModulationRate(window)
	require.Greater(t, sized, 12.0, "premise: the swing is sized near its p95")
	assert.InDelta(t, off.VariantCapacities[0].TotalDemand*sized/10, on.VariantCapacities[0].TotalDemand, 1e-6,
		"on: the resident KV at the window's sized rate over the cycle's")
	assert.InDelta(t, off.TotalDemand*sized/10, on.TotalDemand, 1e-6, "the model's total moves with it")
	assert.InDelta(t, off.VariantCapacities[0].Utilization*sized/10, on.VariantCapacities[0].Utilization, 1e-9)

	steady := make([]float64, 24)
	for i := range steady {
		steady[i] = 10
	}
	assert.Equal(t, sizedRateRun(t, false, steady).TotalDemand, sizedRateRun(t, true, steady).TotalDemand,
		"a steady rate is sized at itself")
	assert.Equal(t, off.TotalDemand, sizedRateRun(t, false, steady).TotalDemand,
		"off: the rates do not move the demand")
}

// The window trails the planner's bucket length and keeps only cycles that
// read a rate; with the switch off nothing is kept.
func TestDemandAtSizedRate_TheWindow(t *testing.T) {
	a := NewSaturationAnalyzer(nil)
	t0 := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	in := domain.AnalyzerInput{Namespace: "n", ModelID: "m", ArrivalRate: 5}
	_, _, ok := a.noteSizedRate(in, t0)
	assert.False(t, ok, "off: nothing read")
	assert.Empty(t, a.sizedRates, "off: nothing kept")

	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchDemandAtSizedRate: true}))
	for i := range 40 {
		in.ArrivalRate = float64(1 + i)
		_, _, ok = a.noteSizedRate(in, t0.Add(time.Duration(i)*15*time.Second))
		require.True(t, ok)
	}
	m := a.sizedRates["n|m"]
	require.NotNil(t, m)
	assert.Equal(t, 20, m.rates.Len(), "five minutes of 15 s cycles")
	oldest, _ := m.rates.Oldest()
	assert.Equal(t, 21.0, oldest.Rate, "the oldest kept is five minutes back, exclusive")

	in.ArrivalRate = 0
	_, _, ok = a.noteSizedRate(in, t0.Add(40*15*time.Second))
	assert.False(t, ok, "no rate this cycle: no figure")
	assert.Equal(t, 20, m.rates.Len(), "and nothing kept")

	assert.Equal(t, 1.0, sizedRateFactor(0, 10), "no sized rate: unscaled")
	assert.Equal(t, 1.0, sizedRateFactor(10, 0), "no rate: unscaled")
	assert.Equal(t, 1.5, sizedRateFactor(15, 10))

	vs := []domain.VariantCapacity{{TotalDemand: 100, Utilization: 0.5}}
	scaleToSizedRate(vs, 0)
	assert.Equal(t, 100.0, vs[0].TotalDemand, "a factor not above 0 scales nothing")
	scaleToSizedRate(vs, 1.2)
	assert.InDelta(t, 120.0, vs[0].TotalDemand, 1e-9)
	assert.InDelta(t, 0.6, vs[0].Utilization, 1e-12)
}

// Both switches are off from the constructor and in the capacity planner
// until a scored check flips them.
func TestRecipeRateAndFloorSwitches_OffFromTheConstructor(t *testing.T) {
	on := NewSaturationAnalyzer(nil).SwitchValues()
	assert.False(t, on[SwitchDemandAtSizedRate])
	assert.False(t, on[SwitchITLFloorInterceptIdentified])
}
