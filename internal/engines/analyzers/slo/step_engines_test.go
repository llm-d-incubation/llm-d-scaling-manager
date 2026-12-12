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

// groupStepShares prices every decode variant at eps over engines engines.
type groupStepShares struct {
	eps     float64
	engines int
}

func (g groupStepShares) StepShare(_, _, _, role string) float64 {
	return fixedStepShares(g.eps).StepShare("", "", "", role)
}

func (g groupStepShares) StepShareEngines(_, _, _, _ string) int { return g.engines }

// A decode replica of four engines, its group read engine by engine, is
// priced as its engines step: the analytic tail's mean for a p95 and the
// decode the TTFT reads take eps and the spread at one engine's sequences,
// the figures of a one-engine replica of a quarter of its KV.
func TestStepEngines_TheTailAndTheDecodeReadOneEngine(t *testing.T) {
	line := itl.Model{A: 0.012, B: 0.008}
	fleet := fleetReading{shape: shape.New(100_000, 400, 0)}
	const capTokens, eps = 400000.0, 0.06
	vs := domain.VariantReplicaState{VariantName: "decode", Role: domain.RoleDecode}
	in := domain.AnalyzerInput{Namespace: "ns", ModelID: "m", VariantStates: []domain.VariantReplicaState{vs}}
	at := func(s StepShares, capTokens float64) float64 {
		a := New(nil, capacity.NewStore()).WithStepShares(s)
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchTPOTAnalyticTail: true}))
		got, analytic := a.tpotMeanTarget(tpotPolicy(95), in, vs, fleet, itl.Reading{}, line, capTokens, nil, 0.030)
		require.True(t, analytic)
		return got
	}
	engine := at(groupStepShares{eps, 1}, capTokens/4)
	group := at(groupStepShares{eps, 4}, capTokens)
	assert.InDelta(t, engine, group, 1e-15, "four engines: one engine's tail")
	require.NotEqual(t, engine, at(groupStepShares{eps, 1}, capTokens), "premise: the replica's batch prices another mean")
	assert.InDelta(t, at(fixedStepShares(eps), capTokens), at(groupStepShares{eps, 1}, capTokens), 1e-15,
		"a source that does not read engines prices one")

	d := pricingDetail{line: itl.Reading{Model: line}}
	decode := func(engines int) whatif.Decode {
		return New(nil, capacity.NewStore()).WithStepShares(groupStepShares{eps, engines}).decodeOf(in, fleet, "decode", d)
	}
	tail := func(dec whatif.Decode, capTokens float64) float64 {
		dec.CapacityTokens = capTokens
		return whatif.NewAnalyticTail(dec, 0.95, fleet.shape.KVreq, fleet.shape.AvgOutputTokens, whatif.SpecDecode{}).MeanFor(0.030)
	}
	assert.InDelta(t, tail(decode(1), capTokens/4), tail(decode(4), capTokens), 1e-15, "the TTFT's decode reads one engine too")
}
