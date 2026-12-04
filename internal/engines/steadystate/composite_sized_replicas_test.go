package steadystate

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/allocation"
)

// sizedEntry is an analyzer that sized variant v in replicas at n: its
// per-replica capacity is its demand over the count, as the slo analyzer's
// asks publish it.
func sizedEntry(name, v, role string, demand float64, n int) allocation.NamedAnalyzerResult {
	e := variantsEntry(name, demand, domain.VariantCapacity{
		VariantName: v, Role: role, PerReplicaCapacity: demand / float64(n), TotalDemand: demand, SizedReplicas: n})
	if role != domain.RoleBoth {
		e.Result.RoleDemand = map[string]float64{role: demand}
	}
	return e
}

// TestCompositeScalesToAReplicaSizedCount: an analyzer that sized a variant
// in replicas gets that count, from above and from below, on an aggregated
// model and on a P/D decode role. Read as a need at full utilization, the
// count was asked again at the scale-up threshold (6 -> ceil(6 / 0.85) = 8
// from below) and held above by the band (11 running -> 6 asked left
// ceil(6 x 0.85 / 0.7375) = 7, and 8 asked left 10).
func TestCompositeScalesToAReplicaSizedCount(t *testing.T) {
	for _, running := range []int{1, 3, 6, 11, 16} {
		for n := 1; n <= 12; n++ {
			t.Run(fmt.Sprintf("aggregated/running=%d/count=%d", running, n), func(t *testing.T) {
				// Saturation needs well under one replica, so the count decides.
				sat := variantsEntry(domain.SaturationAnalyzerName, 0.1*4.85e6,
					domain.VariantCapacity{VariantName: "v", ReplicaCount: running, PerReplicaCapacity: 4.85e6, TotalDemand: 0.1 * 4.85e6})
				slo := sizedEntry("slo", "v", domain.RoleBoth, 3.68e11, n)
				got := costAwareTargets(t, []allocation.NamedAnalyzerResult{sat, slo},
					map[string]float64{"v": 1}, map[string]int{"v": running})
				assert.Equal(t, n, got["v"])
			})
			t.Run(fmt.Sprintf("decode/running=%d/count=%d", running, n), func(t *testing.T) {
				sat := variantsEntry(domain.SaturationAnalyzerName, 50+0.1*5.4e10,
					domain.VariantCapacity{VariantName: "p", Role: domain.RolePrefill, ReplicaCount: 2, PerReplicaCapacity: 100, TotalDemand: 50},
					domain.VariantCapacity{VariantName: "d", Role: domain.RoleDecode, ReplicaCount: running, PerReplicaCapacity: 5.4e10, TotalDemand: 0.1 * 5.4e10})
				sat.Result.RoleDemand = map[string]float64{domain.RolePrefill: 50, domain.RoleDecode: 0.1 * 5.4e10}
				slo := sizedEntry("slo", "d", domain.RoleDecode, 3.68e11, n)
				got := costAwareTargets(t, []allocation.NamedAnalyzerResult{sat, slo},
					map[string]float64{"p": 1, "d": 1}, map[string]int{"p": 2, "d": running})
				assert.Equal(t, n, got["d"])
			})
		}
	}
}

// TestCompositeKeepsTheBandOnACapacity: an analyzer that sized a variant in
// capacity, not replicas, still has the band: its need is asked at the
// scale-up threshold, and a fleet inside the band is not shed.
func TestCompositeKeepsTheBandOnACapacity(t *testing.T) {
	target := func(running int) int {
		sat := variantsEntry(domain.SaturationAnalyzerName, 0.1*100,
			domain.VariantCapacity{VariantName: "v", ReplicaCount: running, PerReplicaCapacity: 100, TotalDemand: 0.1 * 100})
		other := variantsEntry("throughput", 600, domain.VariantCapacity{VariantName: "v", PerReplicaCapacity: 100})
		return costAwareTargets(t, []allocation.NamedAnalyzerResult{sat, other},
			map[string]float64{"v": 1}, map[string]int{"v": running})["v"]
	}
	assert.Equal(t, 8, target(3), "a need of 6 at full utilization asks ceil(6 / 0.85)")
	assert.Equal(t, 8, target(8), "and 8 running is inside the band: 6 / 8 = 0.75")
}
