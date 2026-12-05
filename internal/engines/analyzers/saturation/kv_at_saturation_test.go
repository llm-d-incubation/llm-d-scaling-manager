package saturation

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// Off from the constructor: the planner reads no measured k2, and the
// controller's decode fill reads none either.
func TestPlannerKVAtSaturation_OffFromTheConstructor(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	assert.False(t, a.plannerKVAtSaturation)
	require.Contains(t, ReplaySwitchNames(), SwitchPlannerKVAtSaturation)
	a.noteMeasuredK2("ns", "m", []capacity.ReplicaCapacity{{VariantName: "v", ComputeBoundCapacity: 9000, K2Priority: capacity.K2SrcObserved}})
	_, ok := a.MeasuredK2("ns", "m", "v")
	assert.False(t, ok, "off, the view reads none")
}

// The view is the median of the replicas priced on a measured k2 this cycle;
// a derived, fallback, borrowed or prior k2 and a warm-pool bridge are left
// out, and a cycle with none drops the variant.
func TestPlannerKVAtSaturation_MedianOfTheMeasured(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchPlannerKVAtSaturation: true}))
	a.noteMeasuredK2("ns", "m", []capacity.ReplicaCapacity{
		{VariantName: "v", ComputeBoundCapacity: 8000, K2Priority: capacity.K2SrcObserved},
		{VariantName: "v", ComputeBoundCapacity: 10000, K2Priority: capacity.K2SrcHistorical},
		{VariantName: "v", ComputeBoundCapacity: 12000, K2Priority: capacity.K2SrcUnadmitted},
		{VariantName: "v", ComputeBoundCapacity: 1000, K2Priority: capacity.K2SrcDerived},
		{VariantName: "v", ComputeBoundCapacity: 1000, K2Priority: capacity.K2SrcFallback},
		{VariantName: "v", ComputeBoundCapacity: 1000, K2Priority: capacity.K2SrcBorrowed},
		{VariantName: "v", ComputeBoundCapacity: 1000, K2Priority: capacity.K2SrcPrior},
		{VariantName: "v", ComputeBoundCapacity: 1000, K2Priority: capacity.K2SrcObserved, FromWarmPool: true},
		{VariantName: "w", ComputeBoundCapacity: 5000, K2Priority: capacity.K2SrcDerived},
	})
	k2, ok := a.MeasuredK2("ns", "m", "v")
	require.True(t, ok)
	assert.InDelta(t, 10000, k2, 1e-9)
	_, ok = a.MeasuredK2("ns", "m", "w")
	assert.False(t, ok, "a derived k2 is not measured")

	a.noteMeasuredK2("ns", "m", []capacity.ReplicaCapacity{{VariantName: "v", ComputeBoundCapacity: 7000, K2Priority: capacity.K2SrcDerived}})
	_, ok = a.MeasuredK2("ns", "m", "v")
	assert.False(t, ok, "a cycle with no measured k2 drops it")
}
