package slo

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/shape"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// fixedStepShares prices every decode variant at eps.
type fixedStepShares float64

func (f fixedStepShares) StepShare(_, _, _, role string) float64 {
	if domain.CanonicalRole(role) != domain.RoleDecode {
		return 0
	}
	return float64(f)
}

// The eps the saturation analyzer pools (C38) reaches this analyzer's
// analytic TPOT tail and the decode its TTFT and published TPOT read
// (decodeOf), for a decode variant; unset, or for another role, it is 0
// and the tail is C36's.
func TestStepShare_ReachesTheTailAndTheDecode(t *testing.T) {
	line := itl.Model{A: 0.012, B: 0.008}
	// A long-context request: a replica runs a few sequences at the target,
	// where the single-sequence step is priced.
	fleet := fleetReading{shape: shape.New(100_000, 400, 0)}
	const capTokens, eps = 400000.0, 0.06
	vs := domain.VariantReplicaState{VariantName: "decode", Role: domain.RoleDecode}
	in := domain.AnalyzerInput{Namespace: "ns", ModelID: "m", VariantStates: []domain.VariantReplicaState{vs}}
	tail := func(eps float64) float64 {
		return whatif.NewAnalyticTail(whatif.Decode{Line: line, CapacityTokens: capTokens, SingleStepShare: eps}, 0.95,
			fleet.shape.KVreq, fleet.shape.AvgOutputTokens, whatif.SpecDecode{}).MeanFor(0.030)
	}
	require.NotEqual(t, tail(0), tail(eps), "premise: eps moves the mean")

	unset := New(nil, capacity.NewStore())
	require.NoError(t, unset.SetSwitchesForReplay(map[string]bool{SwitchTPOTAnalyticTail: true}))
	got, analytic := unset.tpotMeanTarget(tpotPolicy(95), in, vs, fleet, line, capTokens, nil, 0.030)
	require.True(t, analytic)
	assert.InDelta(t, tail(0), got, 1e-15, "no source: eps 0")

	a := New(nil, capacity.NewStore()).WithStepShares(fixedStepShares(eps))
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTPOTAnalyticTail: true}))
	got, analytic = a.tpotMeanTarget(tpotPolicy(95), in, vs, fleet, line, capTokens, nil, 0.030)
	require.True(t, analytic)
	assert.InDelta(t, tail(eps), got, 1e-15, "the tail prices the pooled eps")

	d := pricingDetail{line: itl.Reading{Model: line}}
	assert.Equal(t, eps, a.decodeOf(in, fleet, "decode", d).SingleStepShare)
	assert.Zero(t, unset.decodeOf(in, fleet, "decode", d).SingleStepShare)

	agg := domain.VariantReplicaState{VariantName: "agg", Role: domain.RoleBoth}
	aggIn := domain.AnalyzerInput{Namespace: "ns", ModelID: "m", VariantStates: []domain.VariantReplicaState{agg}}
	assert.Zero(t, a.decodeOf(aggIn, fleet, "agg", d).SingleStepShare, "an aggregated variant is not priced on eps")
}
