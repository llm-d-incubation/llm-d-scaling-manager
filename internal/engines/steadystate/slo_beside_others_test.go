package steadystate

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/allocation"
)

// sizerResult is a decode-only result of one variant: reason, and a need of
// demand / 100 replicas.
func sizerResult(name, reason string, demand float64) allocation.NamedAnalyzerResult {
	return allocation.NamedAnalyzerResult{Name: name, Live: true, Result: &domain.AnalyzerResult{
		RoleDemand: map[string]float64{domain.RoleDecode: demand},
		VariantCapacities: []domain.VariantCapacity{{VariantName: "v", Role: domain.RoleDecode,
			ReplicaCount: 10, PerReplicaCapacity: 100, TotalDemand: demand, Reason: reason}},
	}}
}

// The slo analyzer sizes a variant only beside another sizer that reads it.
// Where saturation has no reading, its need alone (here 0.1 of a replica at
// a light load, against 10 running) would release the fleet; it is no-data
// there, and the composite holds as before. Where saturation reads the
// variant, the slo analyzer's larger need stands, and its own result is not
// changed in place.
func TestEligibleEntries_TheSLOAnalyzerSizesOnlyBesideAnother(t *testing.T) {
	policy := config.ScalingPolicy{}
	for _, c := range []struct {
		name      string
		satReason string
		want      string
	}{
		{"saturation has no reading", allocation.ReasonNoData, allocation.ReasonNoData},
		{"saturation reads the variant", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			sat := sizerResult(domain.SaturationAnalyzerName, c.satReason, 500)
			slo := sizerResult(domain.SLOAnalyzerName, "", 10)
			named := []allocation.NamedAnalyzerResult{sat, slo}
			got := eligibleEntries(named, policy, true)
			i := slices_index(got, domain.SLOAnalyzerName)
			require.GreaterOrEqual(t, i, 0)
			require.Equal(t, c.want, got[i].Result.VariantCapacities[0].Reason)
			require.Empty(t, named[1].Result.VariantCapacities[0].Reason, "the slo analyzer's own result is not changed")
			d := allocation.ResolveSO(got, &got[0], "v")
			if c.satReason == allocation.ReasonNoData {
				require.Equal(t, allocation.DecisionNoSignal, d.Path, "no sizer reads the variant: the composite holds")
			} else {
				require.Equal(t, allocation.DecisionAgree, d.Path)
				require.InDelta(t, 5, d.N, 1e-9, "the larger need stands")
			}
		})
	}
}

func slices_index(entries []allocation.NamedAnalyzerResult, name string) int {
	for i, e := range entries {
		if e.Name == name {
			return i
		}
	}
	return -1
}
