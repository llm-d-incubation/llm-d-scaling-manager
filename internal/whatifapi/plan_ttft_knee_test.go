package whatifapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The plan's cap reads the TTFT's own knee rate on the prefill side, off
// the plan's TTFT rate (Limits.Prefill's TTFTBasis.KneeRate), as the
// planner's fleet limit is headroom times it (fleetRate): it carries
// decode's part of the TTFT. The prefill knee marker still shows the
// prefill knee. Prefill knee 20 r/s, the TTFT's 25, decode's knee 40: the
// cap is 0.85 x 25, where it read 0.85 x 20 off the prefill knee. With no
// TTFT basis to read, the cap reads the prefill knee.
func TestPlanCapReadsTheTTFTsOwnKnee(t *testing.T) {
	decode := whatif.Answer{Value: 40}
	cs := &curveSet{prefillKnee: whatif.Answer{Value: 20}, decodeKnee: decode, decode: whatif.KneeEdge(decode, 0, false),
		tpotAsked: true, prefillRole: true}
	cs.capRefused = cs.capRefusal()
	ttft := whatif.Answer{Value: 1000, Basis: whatif.Basis{TTFT: &whatif.TTFTBasis{KneeRate: 25}}}

	m := cs.withTTFTKnee(ttft).markers(0.85)
	require.NotNil(t, m.OperatingCap.Value, "%+v", m.OperatingCap.Refused)
	assert.InDelta(t, 0.85*25, *m.OperatingCap.Value, 1e-12, "the TTFT's knee")
	require.NotNil(t, m.PrefillKnee.Value)
	assert.InDelta(t, 20.0, *m.PrefillKnee.Value, 1e-12, "the prefill knee is shown")

	m = cs.withTTFTKnee(whatif.Unanswerable{Reason: whatif.TargetBelowFloor}).markers(0.85)
	require.NotNil(t, m.OperatingCap.Value)
	assert.InDelta(t, 0.85*20, *m.OperatingCap.Value, 1e-12, "no TTFT knee read: the prefill knee")
	require.NotNil(t, cs.markers(0.85).OperatingCap.Value)
	assert.InDelta(t, 0.85*20, *cs.markers(0.85).OperatingCap.Value, 1e-12, "the cached set is not changed")
}

// OperatingCap reads the cap as the plan does: the prefill knee, and the
// TTFT's own knee off the plan's TTFT rate where one is given
// (CapInput.TTFT, through withTTFTKnee). Prefill knee 20 r/s, the TTFT's
// 15, decode's knee 40: 0.85 x 15; with no TTFT rate, or one that carries
// no TTFT basis, 0.85 x 20.
func TestOperatingCapReadsTheTTFTRateAsThePlanDoes(t *testing.T) {
	decode := whatif.Answer{Value: 40}
	in := CapInput{Prefill: whatif.Answer{Value: 20}, PrefillRole: true, DecodeKnee: decode,
		Decode: whatif.KneeEdge(decode, 0, false), TPOTAsked: true}
	for name, c := range map[string]struct {
		ttft whatif.Result
		want float64
	}{
		"the TTFT's knee": {whatif.Answer{Value: 1000, Basis: whatif.Basis{TTFT: &whatif.TTFTBasis{KneeRate: 15}}}, 0.85 * 15},
		"no TTFT rate":    {nil, 0.85 * 20},
		"a refused TTFT":  {whatif.Unanswerable{Reason: whatif.TargetBelowFloor}, 0.85 * 20},
		"no TTFT basis":   {whatif.Answer{Value: 1000}, 0.85 * 20},
	} {
		in.TTFT = c.ttft
		got := OperatingCap(in, 0.85)
		if assert.NotNil(t, got.Value, "%s: %+v", name, got.Refused) {
			assert.InDelta(t, c.want, *got.Value, 1e-12, name)
		}
	}
}

// Each bucket's line of the all-traffic view reads its cap as the plan's
// does: off the bucket's own TTFT knee (withTTFTKnee on the bucket's rate
// at its target), 0.85 x 15 here, not 0.85 x the bucket's prefill knee.
// Before, the bucket lines read the cached curve set, the prefill knee.
func TestPlanPerBucketCapReadsTheTTFTsOwnKnee(t *testing.T) {
	r := &stubResolver{ttftKneeRate: 15}
	h := New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
	out, body := plan(t, h, PlanRequest{InputsID: inputsOf(t, h), Fleet: &FleetKnob{Prefill: intp(2), Decode: intp(2)},
		SLO: &SLORequest{TTFT: looseTTFT, TPOT: &Objective{Statistic: "none"}}, Views: &ViewRequest{AllTrafficPerBucket: true}})
	require.NotEmpty(t, out.TTFT.PerBucket, "%s", body)
	checked := 0
	for _, l := range out.TTFT.PerBucket {
		require.NotNil(t, l.Knees, l.Bucket)
		pk, dk, oc := l.Knees.PrefillKnee, l.Knees.DecodeKnee, l.Knees.OperatingCap
		require.True(t, pk != nil && pk.Value != nil && dk != nil && dk.Value != nil, "%s: the knees price", l.Bucket)
		if *pk.Value <= 15 || *dk.Value <= 15 {
			// The stub's TTFT knee is 15 r/s at every bucket; where the
			// bucket's prefill knee is lower it is not the TTFT's knee.
			continue
		}
		checked++
		require.NotNil(t, oc, l.Bucket)
		require.NotNil(t, oc.Value, "%s: %+v", l.Bucket, oc.Refused)
		assert.InDelta(t, 0.85*15, *oc.Value, 1e-9, "%s: the bucket's TTFT knee, under its prefill knee %.4g", l.Bucket, *pk.Value)
	}
	require.Positive(t, checked, "a bucket whose TTFT knee is under its prefill and decode knees")
}

// Through the plan: 2 prefill (knee 20 r/s) and 2 decode (24 r/s), the
// TTFT's own knee at 15 r/s, under both: the plan's cap marker is 0.85 x
// 15, the knee the planner's fleet limit reads, and the prefill knee's
// marker still shows 20.
func TestPlanCapMarkerReadsTheTTFTsOwnKnee(t *testing.T) {
	r := &stubResolver{ttftKneeRate: 15}
	h := New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
	out, body := plan(t, h, PlanRequest{InputsID: inputsOf(t, h), Fleet: &FleetKnob{Prefill: intp(2), Decode: intp(2)},
		SLO: &SLORequest{TTFT: looseTTFT, TPOT: &Objective{Statistic: "none"}}})
	oc := out.TTFT.Markers.OperatingCap
	require.NotNil(t, oc, "%s", body)
	require.NotNil(t, oc.Value, "%+v", oc.Refused)
	assert.InDelta(t, 0.85*15, *oc.Value, 1e-9, "the TTFT's own knee")
	if pk := out.TTFT.Markers.PrefillKnee; assert.NotNil(t, pk) && assert.NotNil(t, pk.Value) {
		assert.InDelta(t, 20.0, *pk.Value, 1e-9, "the prefill knee is shown")
	}
}
