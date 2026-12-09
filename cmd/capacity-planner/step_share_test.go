package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/yaml"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The eps the analyzer pools over a seed's windows (VariantState.StepShare,
// C38) is the eps the planner prices its decode at: it reaches pv.decode,
// and on a long-context decode, where a replica runs a few sequences at the
// target, it moves the rate a TPOT target carries. With none it is 0, the
// line as it stands.
func TestStepShare_ReachesThePlannersDecode(t *testing.T) {
	priced := func(eps float64) pricedVariant {
		st := narrowFleetState(itl.Model{A: 0.03, B: 0.010}, whatif.TierOLS, false)
		st.Variants[0].Shape.InputTokens = 400_000
		st.Variants[0].StepShare = eps
		vs, err := (&answerFlags{}).decodeVariants(st)
		require.NoError(t, err)
		require.Len(t, vs, 1)
		return vs[0]
	}
	none, pooled := priced(0), priced(0.3)
	assert.Zero(t, none.decode.SingleStepShare)
	assert.Equal(t, 0.3, pooled.decode.SingleStepShare, "the decode prices the pooled eps")

	a0, ok := rateAt(none, 20).(whatif.Answer)
	require.True(t, ok, "premise: the decode is priced")
	a1, ok := rateAt(pooled, 20).(whatif.Answer)
	require.True(t, ok)
	assert.Greater(t, a1.Value, a0.Value, "a shorter single-sequence step carries more rate at the target")
}

// The planner's class prior is pooled over the windows a seed carried
// (VariantState.PriorWindows, C39), as the controller's: within the
// variant's hardware, leaving out the run it prices; with none it is the
// class table's.
func TestStepShare_ThePlannersFallbackPriorIsPooled(t *testing.T) {
	classTables(t, nil, []whatif.DecodePrior{{Cell: "", Ratio: 3, Rate: whatif.FallbackBand{Factor: 2.2, Coverage: 0.9,
		Clusters: 6, Source: whatif.EstimateDecodeClassPrior}, Mu: whatif.FallbackBand{Factor: 1.4, Clusters: 6}}})
	hw := whatif.HardwareKey{Accelerator: "H100", GPUs: 1, Model: "m"}
	ratio := func(windows []whatif.PriorWindow) float64 {
		st := narrowFleetState(itl.Model{}, "", true)
		st.Variants[0].Readings.All = st.Variants[0].Readings.All[:2]
		st.DecodeClassPrior = true
		st.Variants[0].Hardware, st.Variants[0].PriorWindows, st.Variants[0].PriorRun = hw, windows, "self"
		vs, err := (&answerFlags{}).decodeVariants(st)
		require.NoError(t, err)
		pv := vs[0]
		require.NotNil(t, pv.prior, "premise: priced on the class prior")
		return pv.decode.Line.A / pv.decode.Line.B
	}
	assert.InDelta(t, 3, ratio(nil), 1e-9, "no seed: the class table")
	assert.InDelta(t, 6, ratio([]whatif.PriorWindow{
		{Key: hw, Run: "r1", Ratio: 5},
		{Key: hw, Run: "r2", Ratio: 7},
		{Key: hw, Run: "self", Ratio: 100},
		{Key: whatif.HardwareKey{Accelerator: "H200", GPUs: 1, Model: "m"}, Run: "r3", Ratio: 40},
	}), 1e-9, "the median of the other runs' windows on its hardware")
}

// End to end through `capacity-planner seed`: the seed the command writes
// carries the run's decode windows, and a controller that reads it prices
// its class prior on them. A controller restoring the same document as its
// own snapshot prices nothing from it.
func TestStepShare_SeedCarriesTheWindowsTheControllerPools(t *testing.T) {
	out, err := runCLI("seed", "-recording", muPaths, "-name", "cl1-seed", "-namespace", "llmsm-system")
	require.NoError(t, err)
	var cm corev1.ConfigMap
	require.NoError(t, yaml.Unmarshal([]byte(out), &cm))
	var doc struct {
		State saturation.LearnedState `json:"state"`
	}
	require.NoError(t, json.Unmarshal([]byte(cm.Data["v1"]), &doc))
	require.True(t, doc.State.Seed)
	require.NotEmpty(t, doc.State.PriorWindows, "the seed carries no decode window")
	w := doc.State.PriorWindows[0]
	require.False(t, w.RunStart.IsZero(), "the window names no run")
	require.NotEmpty(t, w.Accelerator)
	require.Greater(t, w.Ratio, 0.0, "premise: the window carries a line's ratio")

	controller := func(seed bool) *saturation.SaturationAnalyzer {
		store := capacity.NewStore()
		a := saturation.NewSaturationAnalyzer(store).WithClock(clocktesting.NewFakePassiveClock(w.At.Add(time.Minute)))
		store.Update("ns", w.Model, "d", capacity.Record{AcceleratorName: w.Accelerator, GpuCount: w.GPUs}, w.At)
		s := doc.State
		s.Seed = seed
		rep := a.RestoreLearnedState(s)
		require.Equal(t, len(doc.State.PriorWindows), rep.PriorWindows, "every window is installed")
		return a
	}
	p := whatif.DecodePrior{Cell: "dense", Ratio: 1000}
	seeded := controller(true)
	assert.NotEqual(t, p.Ratio, seeded.PooledClassPrior(p, "ns", w.Model, "d").Ratio, "the seed's windows price the prior")
	ws, _ := seeded.SeededWindows()
	assert.Len(t, ws, len(doc.State.PriorWindows))
	assert.Zero(t, seeded.StepShare("ns", w.Model, "d", string(domain.RolePrefill)), "a prefill variant is not priced on eps")

	own := controller(false)
	assert.Equal(t, p, own.PooledClassPrior(p, "ns", w.Model, "d"), "a run's own snapshot prices nothing")
}
