package slo

import (
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// roleInputsAt is a priced prefill variant, flow control on, with the test
// decode role behind it, at 40 r/s against a p90 target of 200 ms. There two
// decode pods are above the decode onset at any prefill count, and four
// price under the target from two prefill pods: the decode side binds.
func roleInputsAt() *roleInputs {
	in := ttftInputsAt(4, 0)
	in.flow = whatif.FlowControl{State: whatif.FlowControlOn, QueueThreshold: whatif.FlowControlQueueThreshold,
		KVThreshold: whatif.FlowControlKVThreshold}
	in.decode = testDecode()
	return &roleInputs{in: in, rate: 40, target: whatif.TTFTTarget{Seconds: 0.2, Percentile: 0.9}, prefill: "p", decode: "d"}
}

var oneGPU = whatif.RoleCosts{Prefill: 1, Decode: 1}

// The binding role grows first: from four prefill and two decode pods the
// pair grows decode and shrinks prefill, and while the new decode pods are
// not Ready prefill is asked at its running count. Once they serve, the
// shrink is asked.
func TestRoles_TheBindingRoleGrowsFirst(t *testing.T) {
	r := roleInputsAt()
	got, ok := decideRoles(r, whatif.RoleCounts{Prefill: 4, Decode: 2}, 2, oneGPU)
	require.True(t, ok)
	t.Logf("from (4, 2): ask %+v publish %+v held %q rebalance %+v", got.sizing.Ask, got.publish, got.held, got.sizing.Rebalance)
	require.NotNil(t, got.sizing.Rebalance, "decode binds and prefill has slack: a rebalance")
	assert.Equal(t, domain.RoleDecode, got.sizing.Binding)
	assert.Greater(t, got.sizing.Ask.Decode, 2)
	assert.Less(t, got.sizing.Ask.Prefill, 4)
	assert.Equal(t, whatif.RoleCounts{Prefill: 4, Decode: got.sizing.Ask.Decode}, got.publish,
		"prefill held at its running count until decode's new pods serve")
	assert.Equal(t, domain.RolePrefill, got.held)

	// The new decode pods Ready: the shrink is asked.
	served, ok := decideRoles(r, whatif.RoleCounts{Prefill: 4, Decode: got.sizing.Ask.Decode}, 2, oneGPU)
	require.True(t, ok)
	t.Logf("from (4, %d): ask %+v publish %+v held %q", got.sizing.Ask.Decode, served.sizing.Ask, served.publish, served.held)
	assert.Empty(t, served.held)
	assert.Equal(t, served.sizing.Ask, served.publish)
	assert.Less(t, served.publish.Prefill, 4)
}

// Decode is never asked under its own need, and an unread need never lets
// it shrink; an unread GPU count sizes nothing.
func TestRoles_DecodesOwnNeedIsItsFloor(t *testing.T) {
	r := roleInputsAt()
	got, ok := decideRoles(r, whatif.RoleCounts{Prefill: 4, Decode: 6}, 5, oneGPU)
	require.True(t, ok)
	assert.GreaterOrEqual(t, got.sizing.Ask.Decode, 5)
	got, ok = decideRoles(r, whatif.RoleCounts{Prefill: 4, Decode: 6}, 0, oneGPU)
	require.True(t, ok)
	assert.GreaterOrEqual(t, got.sizing.Ask.Decode, 6)
	_, ok = decideRoles(r, whatif.RoleCounts{Prefill: 4, Decode: 2}, 2, whatif.RoleCosts{Prefill: 1})
	assert.False(t, ok, "no decode GPU count read: nothing sized")
}

// sizeRoles writes the published pair: prefill in requests per second at
// its count, decode in its own tokens and only above its own need.
func TestRoles_SizeRolesWritesThePublishedPair(t *testing.T) {
	r := roleInputsAt()
	fleet := fleetReading{
		variants: []domain.VariantReplicaState{
			{VariantName: "d", Role: domain.RoleDecode, GPUsPerReplica: 1},
			{VariantName: "p", Role: domain.RolePrefill, GPUsPerReplica: 1},
		},
		ready: map[string]int{"p": 4, "d": 2},
	}
	result := func() *domain.AnalyzerResult {
		return &domain.AnalyzerResult{VariantCapacities: []domain.VariantCapacity{
			{VariantName: "d", Role: domain.RoleDecode, TotalDemand: 1000, PerReplicaCapacity: 500, ObservedReplicas: 2},
			{VariantName: "p", Role: domain.RolePrefill, Reason: domain.ReasonNoData, ObservedReplicas: 4},
		}}
	}
	res := result()
	sizeRoles(logr.Discard(), domain.AnalyzerInput{}, res, r, fleet)
	want, ok := decideRoles(r, whatif.RoleCounts{Prefill: 4, Decode: 2}, 2, oneGPU)
	require.True(t, ok)
	d, p := res.VariantCapacities[0], res.VariantCapacities[1]
	assert.Equal(t, want.publish.Decode, d.SizedReplicas)
	assert.InDelta(t, 1000/float64(want.publish.Decode), d.PerReplicaCapacity, 1e-9)
	assert.Equal(t, reasonTTFTSized, d.Reason)
	assert.Equal(t, want.publish.Prefill, p.SizedReplicas)
	assert.InDelta(t, r.rate/float64(want.publish.Prefill), p.PerReplicaCapacity, 1e-9)
	assert.Equal(t, r.rate, res.RoleDemand[domain.RolePrefill])

	// A decode the pair asks at its own need keeps its own figures.
	fleet.ready["d"] = 6
	res = result()
	res.VariantCapacities[0].PerReplicaCapacity = 1000.0 / 6
	sizeRoles(logr.Discard(), domain.AnalyzerInput{}, res, r, fleet)
	assert.Zero(t, res.VariantCapacities[0].SizedReplicas)
	assert.Empty(t, res.VariantCapacities[0].Reason)
}

// Through Analyze, on #131's short-prompt fleet (2 prefill, 3 decode, 30 r/s,
// 300 ms p90), which has no decode line: the decode engine's measured TTFT
// stands for the decode side, which no decode count moves, so the switch on
// sizes nothing of its own and the result is sizes-prefill's, byte for byte.
func TestTTFT_TheSizesDecodeSwitchNeedsADecodeLine(t *testing.T) {
	run := func(on bool) *domain.AnalyzerResult {
		r := jointRun(t, shortPromptEstimate(), true)
		require.NoError(t, r.a.SetSwitchesForReplay(map[string]bool{SwitchTTFTSizesPrefill: true, SwitchTTFTSizesDecode: on}))
		r.in.ArrivalRate = 30
		r.in.Config = policy(0, 300*time.Millisecond)
		r.cycles(t, 0, 19)
		r.in.ReplicaMetrics = jointRows(19)
		res, _ := r.analyze(t)
		return res
	}
	off, on := run(false), run(true)
	assert.Equal(t, reasonTTFTSized, variantCapacity(t, off, "pre").Reason, "sizes-prefill sized it")
	assert.Equal(t, off.VariantCapacities, on.VariantCapacities)
	assert.Equal(t, off.RoleDemand, on.RoleDemand)
}

func TestTTFT_TheSizesDecodeOffFromTheConstructor(t *testing.T) {
	assert.False(t, New(nil, nil).ttftSizesDecode)
	assert.Contains(t, ReplaySwitchNames(), SwitchTTFTSizesDecode)
}
