package saturation

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// feedTier files 60 cycles of resourceInput with each engine pod stating
// tier bytes of KV offload tier and the /dev/shm shm, and, with noWorkingSet,
// no working set read (the memory limit still read).
func feedTier(a *SaturationAnalyzer, tier float64, shm whatif.KVTierMemory, noWorkingSet bool) {
	t0 := time.Unix(1_800_000_000, 0)
	for i := 1; i <= 60; i++ {
		in := resourceInput(float64(i), halfCore, throttledFrom20)
		for j := range in.ReplicaMetrics {
			rm := &in.ReplicaMetrics[j]
			rm.KVTierBytes, rm.DevShmKnown, rm.DevShmMemory, rm.DevShmSizeLimit = tier, shm.ShmKnown, shm.ShmMemory, shm.ShmLimit
		}
		if noWorkingSet {
			for j := range in.ContainerResources {
				in.ContainerResources[j].MemoryKnown, in.ContainerResources[j].MemoryBytes = false, 0
			}
		}
		a.noteResources(in, t0.Add(time.Duration(i)*15*time.Second))
	}
}

// modelOf is the variant's model of resource by.
func modelOf(t *testing.T, a *SaturationAnalyzer, by whatif.Bound) whatif.ResourceModel {
	t.Helper()
	for _, m := range a.ResourceModels("ns", "m", "decode") {
		if m.Component == domain.ComponentEngine && m.Resource == by {
			return m
		}
	}
	require.Failf(t, "no row", "%s", by)
	return whatif.ResourceModel{}
}

// A tier stated over the memory limit less the margin flags the memory
// row KVTierOverMemoryLimit and lifts its use to the tier's bytes; the knee
// and the replica's rate, capped at the memory knee from the constructor,
// are the ones the same fleet with no tier reads.
func TestResourceKnees_KVTierOverMemoryLimit(t *testing.T) {
	// 100 + r GiB of a 200 GiB limit: the knee at r = 90, derived.
	feed := func(a *SaturationAnalyzer, tier float64) domain.AnalyzerInput {
		t0 := time.Unix(1_800_000_000, 0)
		var in domain.AnalyzerInput
		for i := 1; i <= 60; i++ {
			r := float64(i)
			in = domain.AnalyzerInput{Namespace: "ns", ModelID: "m", ArrivalRate: r,
				ReplicaMetrics: []domain.ReplicaMetrics{{PodName: "d-0", VariantName: "decode", RequestRate: r, RequestRateKnown: true,
					KVTierBytes: tier, DevShmKnown: true, DevShmMemory: true}},
				ContainerResources: []domain.ContainerResource{{Pod: "d-0", Container: "vllm", Component: domain.ComponentEngine,
					MemoryBytes: (100 + r) * (1 << 30), MemoryKnown: true, MemoryLimit: 200 * (1 << 30), MemoryLimitKnown: true}}}
			a.noteResources(in, t0.Add(time.Duration(i)*15*time.Second))
		}
		return in
	}
	plain, tiered := NewSaturationAnalyzer(capacity.NewStore()), NewSaturationAnalyzer(capacity.NewStore())
	in := feed(plain, 0)
	feed(tiered, 195*(1<<30))

	p, m := modelOf(t, plain, whatif.BoundMemory), modelOf(t, tiered, whatif.BoundMemory)
	row := m.RowAt(m.NowRate)
	assert.Contains(t, row.Flags, whatif.KVTierOverMemoryLimit, "195 GiB over 190 GiB")
	assert.NotContains(t, row.Flags, whatif.KVTierOverShm, "a memory emptyDir with no sizeLimit")
	assert.InDelta(t, 195*(1<<30), row.Use, 1, "the stated tier floors the 160 GiB working set")
	pr := p.RowAt(p.NowRate)
	assert.InDelta(t, 160*(1<<30), pr.Use, 1)
	require.Equal(t, whatif.LimitDerived, pr.Knee.Source)
	assert.Equal(t, pr.Knee, row.Knee, "the knee does not move")
	assert.Contains(t, row.Basis, "KV tier's stated")
	assert.NotContains(t, pr.Flags, whatif.KVTierOverMemoryLimit)

	rates := make([]float64, 2)
	for i, a := range []*SaturationAnalyzer{plain, tiered} {
		c := &cycle{a: a, input: in, logger: logr.Discard()}
		rc := &capacity.ReplicaCapacity{PodName: "d-0", VariantName: "decode", SaturatedThroughput: 500}
		c.capAtResourceKnee(rc)
		rates[i] = rc.SaturatedThroughput
	}
	assert.InDelta(t, 90, rates[0], 1e-6)
	assert.Equal(t, rates[0], rates[1], "the rate does not move")
}

// A tier over the /dev/shm emptyDir's sizeLimit, or with no memory
// emptyDir there, flags KVTierOverShm, with no working set read too: the
// row is then the tier's bytes at least. A pod spec not read flags nothing
// and says "not seen".
func TestResourceKnees_KVTierOverShm(t *testing.T) {
	for name, tc := range map[string]struct {
		shm  whatif.KVTierMemory
		flag bool
	}{
		"over the sizeLimit": {whatif.KVTierMemory{ShmKnown: true, ShmMemory: true, ShmLimit: 16 * (1 << 30)}, true},
		"no emptyDir":        {whatif.KVTierMemory{ShmKnown: true}, true},
		"under the limit":    {whatif.KVTierMemory{ShmKnown: true, ShmMemory: true, ShmLimit: 112 * (1 << 30)}, false},
		"spec not read":      {whatif.KVTierMemory{}, false},
	} {
		a := NewSaturationAnalyzer(capacity.NewStore())
		feedTier(a, 96*(1<<30), tc.shm, true)
		m := modelOf(t, a, whatif.BoundMemory)
		row := m.RowAt(m.NowRate)
		assert.Equal(t, tc.flag, slices.Contains(row.Flags, whatif.KVTierOverShm), "%s: %v", name, row.Flags)
		assert.NotContains(t, row.Flags, whatif.KVTierOverMemoryLimit, name)
		assert.InDelta(t, 96*(1<<30), row.Use, 1, "%s: no working set read, the tier's bytes", name)
		assert.Equal(t, whatif.LimitStated, row.Onset.Source, "%s: the limit is still read", name)
		if !tc.shm.ShmKnown {
			assert.Contains(t, row.Basis, "/dev/shm not seen")
		}
	}
}

// A variant whose engines read no container series at all gets its memory
// row from the stated tier alone: the tier's bytes, no limit, no knee.
func TestResourceKnees_KVTierWithNoContainerSeries(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	t0 := time.Unix(1_800_000_000, 0)
	for i := 1; i <= 10; i++ {
		in := domain.AnalyzerInput{Namespace: "ns", ModelID: "m", ArrivalRate: float64(i),
			ReplicaMetrics: []domain.ReplicaMetrics{{PodName: "p-0", VariantName: "decode", RequestRate: float64(i), RequestRateKnown: true,
				KVTierBytes: 6 * (1 << 30), DevShmKnown: true, DevShmMemory: true, DevShmSizeLimit: 4 * (1 << 30)}}}
		a.noteResources(in, t0.Add(time.Duration(i)*15*time.Second))
	}
	models := a.ResourceModels("ns", "m", "decode")
	require.Len(t, models, 1)
	row := models[0].RowAt(5)
	assert.Equal(t, whatif.BoundMemory, row.Resource)
	assert.InDelta(t, 6*(1<<30), row.Use, 1)
	assert.Contains(t, row.Flags, whatif.KVTierOverShm)
	assert.True(t, math.IsNaN(row.Knee.Value), "no knee: %+v", row.Knee)
}

// The negative control: a fleet with no tier stated reads the rows it
// read before, with no tier flag and no floor, and a fleet with neither
// container series nor a tier reads no row.
func TestResourceKnees_NoTierMovesNothing(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	feedTier(a, 0, whatif.KVTierMemory{ShmKnown: true}, false)
	m := modelOf(t, a, whatif.BoundMemory)
	assert.Zero(t, m.UseFloor)
	assert.Empty(t, m.Flags)
	row := m.RowAt(m.NowRate)
	assert.InDelta(t, 200*(1<<30), row.Use, 1)
	assert.NotContains(t, row.Flags, whatif.KVTierOverShm)
	assert.NotContains(t, row.Flags, whatif.KVTierOverMemoryLimit)
	assert.NotContains(t, row.Basis, "KV tier")

	empty := NewSaturationAnalyzer(capacity.NewStore())
	empty.noteResources(domain.AnalyzerInput{Namespace: "ns", ModelID: "m",
		ReplicaMetrics: []domain.ReplicaMetrics{{PodName: "p-0", VariantName: "decode", RequestRate: 1, RequestRateKnown: true}}}, time.Unix(1, 0))
	assert.Empty(t, empty.ResourceModels("ns", "m", "decode"))
}

// The CPU row's onset is OnsetOf's: flagged OnsetUnvalidated, measured or a
// lower bound; the memory row's stated onset is not.
func TestResourceKnees_CPUOnsetUnvalidated(t *testing.T) {
	for _, throttle := range []func(float64) float64{throttledFrom20, never} {
		a := NewSaturationAnalyzer(capacity.NewStore())
		feedResources(a, halfCore, throttle)
		cpu := modelOf(t, a, whatif.BoundCPU)
		require.False(t, math.IsNaN(cpu.Onset.Value), "onset seen")
		assert.Contains(t, cpu.RowAt(cpu.NowRate).Flags, whatif.OnsetUnvalidated, "%s onset", cpu.Onset.Source)
		mem := modelOf(t, a, whatif.BoundMemory)
		assert.NotContains(t, mem.RowAt(mem.NowRate).Flags, whatif.OnsetUnvalidated)
	}
}
