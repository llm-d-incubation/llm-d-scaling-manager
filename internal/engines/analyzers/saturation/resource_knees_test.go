package saturation

import (
	"math"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// resourceInput is one cycle of a model with two engine pods at rate r
// each, whose engine container uses cores(r) of a 32-core limit and is
// throttled by throttle(r), 200 GiB of a 256 GiB memory limit, and one EPP
// at the model's whole rate, with no CPU limit.
func resourceInput(r float64, cores, throttle func(float64) float64) domain.AnalyzerInput {
	rows := make([]domain.ReplicaMetrics, 0, 2)
	crs := make([]domain.ContainerResource, 0, 3)
	for _, pod := range []string{"d-0", "d-1"} {
		rows = append(rows, domain.ReplicaMetrics{PodName: pod, VariantName: "decode", RequestRate: r, RequestRateKnown: true})
		crs = append(crs, domain.ContainerResource{Pod: pod, Container: "vllm", Component: domain.ComponentEngine,
			CPUCores: cores(r), CPUCoresKnown: true, CPULimit: 32, CPULimitKnown: true,
			ThrottledShare: throttle(r), ThrottledKnown: true,
			MemoryBytes: 200 << 30, MemoryKnown: true, MemoryLimit: 256 << 30, MemoryLimitKnown: true})
	}
	crs = append(crs, domain.ContainerResource{Pod: "epp-0", Container: "epp", Component: domain.ComponentEPP,
		CPUCores: 0.01 * 2 * r, CPUCoresKnown: true, ThrottledShare: 0, ThrottledKnown: true})
	return domain.AnalyzerInput{Namespace: "ns", ModelID: "m", ReplicaMetrics: rows, ArrivalRate: 2 * r, ContainerResources: crs}
}

// feedResources files 60 cycles of a rate rising from 1 to 60 a pod.
func feedResources(a *SaturationAnalyzer, cores, throttle func(float64) float64) domain.AnalyzerInput {
	t0 := time.Unix(1_800_000_000, 0)
	var in domain.AnalyzerInput
	for i := 1; i <= 60; i++ {
		in = resourceInput(float64(i), cores, throttle)
		a.noteResources(in, t0.Add(time.Duration(i)*15*time.Second))
	}
	return in
}

// half a core a request a second; throttled from 20 cores (40 r/s) on.
func halfCore(r float64) float64 { return 0.5 * r }
func throttledFrom20(r float64) float64 {
	if 0.5*r < 20 {
		return 0
	}
	return 0.02 * (0.5*r - 19)
}
func never(float64) float64 { return 0 }

// From the constructor the rows are read and the engine asks for the
// series; only the memory cap is on. A CPU knee under the rate is named on
// the replica, and the rate is not moved.
func TestResourceKnees_ReadFromTheConstructor(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	assert.True(t, a.ReadsContainerResources())
	assert.True(t, a.capAtMemory)
	assert.False(t, a.capAtCPU)
	assert.False(t, a.capAtKVTransfer)
	for _, name := range []string{SwitchCapAtMemory, SwitchCapAtCPU, SwitchCapAtKVTransfer} {
		require.Contains(t, ReplaySwitchNames(), name)
	}
	in := feedResources(a, halfCore, throttledFrom20)
	require.NotEmpty(t, a.ResourceModels("ns", "m", "decode"))
	c := &cycle{a: a, input: in, logger: logr.Discard()}
	rc := &capacity.ReplicaCapacity{PodName: "d-0", VariantName: "decode", SaturatedThroughput: 100}
	c.capAtResourceKnee(rc)
	assert.Equal(t, string(whatif.BoundCPU), rc.BoundBy, "named")
	assert.InDelta(t, 100, rc.SaturatedThroughput, 1e-9, "not capped: the CPU cap is off")
	assert.Zero(t, rc.RateBeforeBound)
}

// Memory that grows with the load reaches its cliff, the limit less 5%, at
// a derived rate; the memory cap, on from the constructor, holds the
// replica there.
func TestResourceKnees_MemoryCapsFromTheConstructor(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	t0 := time.Unix(1_800_000_000, 0)
	var in domain.AnalyzerInput
	for i := 1; i <= 60; i++ {
		r := float64(i)
		in = domain.AnalyzerInput{Namespace: "ns", ModelID: "m", ArrivalRate: r,
			ReplicaMetrics: []domain.ReplicaMetrics{{PodName: "d-0", VariantName: "decode", RequestRate: r, RequestRateKnown: true}},
			ContainerResources: []domain.ContainerResource{{Pod: "d-0", Container: "vllm", Component: domain.ComponentEngine,
				MemoryBytes: (100 + r) * (1 << 30), MemoryKnown: true, MemoryLimit: 200 * (1 << 30), MemoryLimitKnown: true}}}
		a.noteResources(in, t0.Add(time.Duration(i)*15*time.Second))
	}
	c := &cycle{a: a, input: in, logger: logr.Discard()}
	rc := &capacity.ReplicaCapacity{PodName: "d-0", VariantName: "decode", SaturatedThroughput: 500}
	c.capAtResourceKnee(rc)
	assert.Equal(t, string(whatif.BoundMemory), rc.BoundBy)
	// 100 + r GiB reaches 190 GiB at r = 90.
	assert.InDelta(t, 90, rc.SaturatedThroughput, 1e-6)
	assert.InDelta(t, 500, rc.RateBeforeBound, 1e-9)
}

// A throttled share that starts rising at 20 cores puts the CPU onset
// there, measured; the fit converts it to about 40 r/s a pod, and the
// replica's 100 r/s rate is capped at it, named cpu. The memory row is a
// stated cliff that does not grow with the load: no knee, a warning at
// 200 of 256 GiB (headroom 0.18 is over the 0.15 line, so none here).
func TestResourceKnees_CPUOnsetCapsTheRate(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchCapAtCPU: true}))
	in := feedResources(a, halfCore, throttledFrom20)
	models := a.ResourceModels("ns", "m", "decode")
	require.Len(t, models, 3, "engine cpu and memory, epp cpu (no memory read): %+v", models)
	cpu := models[0]
	require.Equal(t, whatif.BoundCPU, cpu.Resource)
	assert.Equal(t, whatif.LimitMeasured, cpu.Onset.Source)
	assert.InDelta(t, 20, cpu.Onset.Value, 1.5)

	c := &cycle{a: a, input: in, logger: logr.Discard()}
	rc := &capacity.ReplicaCapacity{PodName: "d-0", VariantName: "decode", SaturatedThroughput: 100}
	c.capAtResourceKnee(rc)
	assert.Equal(t, string(whatif.BoundCPU), rc.BoundBy)
	assert.InDelta(t, 40, rc.SaturatedThroughput, 3)
	assert.InDelta(t, 100, rc.RateBeforeBound, 1e-9)

	low := &capacity.ReplicaCapacity{PodName: "d-1", VariantName: "decode", SaturatedThroughput: 10}
	c.capAtResourceKnee(low)
	assert.Empty(t, low.BoundBy, "a rate under the knee is not capped")
	assert.InDelta(t, 10, low.SaturatedThroughput, 1e-9)

	assert.Equal(t, string(whatif.BoundCPU), variantBoundBy("decode", 40, []capacity.ReplicaCapacity{*rc, *rc, *low}))
}

// The negative control: a fleet whose CPU never throttled reads its onset as
// a lower bound at the most it used, and a lower bound never caps the rate,
// however low it sits: the production days' case, where nothing saturated.
func TestResourceKnees_NeverReachedNeverCaps(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchCapAtCPU: true}))
	in := feedResources(a, halfCore, never)
	models := a.ResourceModels("ns", "m", "decode")
	require.NotEmpty(t, models)
	assert.Equal(t, whatif.LimitLowerBound, models[0].Onset.Source)
	c := &cycle{a: a, input: in, logger: logr.Discard()}
	rc := &capacity.ReplicaCapacity{PodName: "d-0", VariantName: "decode", SaturatedThroughput: 1000}
	c.capAtResourceKnee(rc)
	assert.Empty(t, rc.BoundBy)
	assert.InDelta(t, 1000, rc.SaturatedThroughput, 1e-9)
}

// The router's flow-control pool is an EPP row: its use the pool's
// effective saturation, full at 1, stated; it hands the minimum no knee,
// since the flow-control onset the TTFT prices caps the fleet rate.
func TestResourceKnees_FlowControlPoolIsReportedOnly(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	t0 := time.Unix(1_800_000_000, 0)
	for i := 1; i <= 30; i++ {
		in := domain.AnalyzerInput{Namespace: "ns", ModelID: "m", ArrivalRate: float64(i),
			FlowControlPools: []domain.FlowControlPool{{EffectiveSaturation: 0.02 * float64(i), EffectiveSaturationKnown: true}}}
		a.noteResources(in, t0.Add(time.Duration(i)*15*time.Second))
	}
	models := a.ResourceModels("ns", "m", "decode")
	require.Len(t, models, 1)
	m := models[0]
	assert.Equal(t, domain.ComponentEPP, m.Component)
	assert.Equal(t, whatif.BoundFlowControl, m.Resource)
	row := whatif.RowsAt(models, 30, 2)[0]
	assert.InDelta(t, 0.6, row.Utilization, 1e-9)
	assert.True(t, math.IsNaN(row.Knee.Value), "no knee: %+v", row.Knee)
	assert.False(t, whatif.FleetKneeOf(models, []whatif.ResourceRow{row}, 2).OK)
}
