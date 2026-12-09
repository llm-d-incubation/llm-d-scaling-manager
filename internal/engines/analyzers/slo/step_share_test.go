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
	got, analytic := unset.tpotMeanTarget(tpotPolicy(95), in, vs, fleet, itl.Reading{}, line, capTokens, nil, 0.030)
	require.True(t, analytic)
	assert.InDelta(t, tail(0), got, 1e-15, "no source: eps 0")

	a := New(nil, capacity.NewStore()).WithStepShares(fixedStepShares(eps))
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTPOTAnalyticTail: true}))
	got, analytic = a.tpotMeanTarget(tpotPolicy(95), in, vs, fleet, itl.Reading{}, line, capTokens, nil, 0.030)
	require.True(t, analytic)
	assert.InDelta(t, tail(eps), got, 1e-15, "the tail prices the pooled eps")

	d := pricingDetail{line: itl.Reading{Model: line}}
	assert.Equal(t, eps, a.decodeOf(in, fleet, "decode", d).SingleStepShare)
	assert.Zero(t, unset.decodeOf(in, fleet, "decode", d).SingleStepShare)

	agg := domain.VariantReplicaState{VariantName: "agg", Role: domain.RoleBoth}
	aggIn := domain.AnalyzerInput{Namespace: "ns", ModelID: "m", VariantStates: []domain.VariantReplicaState{agg}}
	assert.Zero(t, a.decodeOf(aggIn, fleet, "agg", d).SingleStepShare, "an aggregated variant is not priced on eps")
}

// A full fit's line is priced fitted again at the eps it is priced at
// (itl.Reading.StepMoments, stepShareLine): its readings sit at one to five
// sequences, so the line fitted without eps blends the two intercepts, and
// the tail and the decode read the batched one. A pinned line, or a reading
// that kept no moments, is priced as it stands.
func TestStepShare_TheLineIsFittedAtTheShare(t *testing.T) {
	const eps, capTokens = 0.055, 400000.0
	obs := make([]itl.Observation, 27)
	for i := range obs {
		k := 0.15 + 0.025*float64(i)
		n := k * 6.67
		obs[i] = itl.Observation{K: k, ITLSec: 0.0142*(1-eps*itl.SingleStepFraction(max(n, 1))) + 92.6e-6*n, Sequences: n}
	}
	line, ok := itl.Fit(obs)
	require.True(t, ok)
	full := itl.Reading{Model: line, Tier: itl.TierOLS, StepMoments: itl.FitMoments(obs)}
	refit := full.StepMoments.LineAt(line, eps)
	require.InDelta(t, 0.0142, refit.B, 1e-9, "premise: the refit's B is the batched intercept")
	require.Greater(t, refit.B/line.B-1, 0.04, "premise: the line's own B is the blend")

	fleet := fleetReading{shape: shape.New(100_000, 400, 0)}
	vs := domain.VariantReplicaState{VariantName: "decode", Role: domain.RoleDecode}
	in := domain.AnalyzerInput{Namespace: "ns", ModelID: "m", VariantStates: []domain.VariantReplicaState{vs}}
	tail := func(m itl.Model) float64 {
		return whatif.NewAnalyticTail(whatif.Decode{Line: m, CapacityTokens: capTokens, SingleStepShare: eps}, 0.95,
			fleet.shape.KVreq, fleet.shape.AvgOutputTokens, whatif.SpecDecode{}).MeanFor(0.030)
	}
	require.NotEqual(t, tail(line), tail(refit))
	a := New(nil, capacity.NewStore()).WithStepShares(fixedStepShares(eps))
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTPOTAnalyticTail: true}))
	got, _ := a.tpotMeanTarget(tpotPolicy(95), in, vs, fleet, full, line, capTokens, nil, 0.030)
	assert.InDelta(t, tail(refit), got, 1e-15, "the tail reads the line fitted at eps")
	assert.Equal(t, refit, a.decodeOf(in, fleet, "decode", pricingDetail{line: full}).Line, "so does the decode")

	pinned := full
	pinned.Tier = itl.TierPinnedB
	got, _ = a.tpotMeanTarget(tpotPolicy(95), in, vs, fleet, pinned, line, capTokens, nil, 0.030)
	assert.InDelta(t, tail(line), got, 1e-15, "a pinned line is priced as it stands")
	assert.Equal(t, line, a.decodeOf(in, fleet, "decode", pricingDetail{line: itl.Reading{Model: line, Tier: itl.TierOLS}}).Line,
		"a full fit that kept no moments is priced as it stands")
}
