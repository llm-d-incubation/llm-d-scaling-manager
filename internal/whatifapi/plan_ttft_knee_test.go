package whatifapi

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The plan's cap reads the TTFT's own knee rate on the prefill side, off
// the plan's TTFT rate (Limits.Prefill's TTFTBasis.KneeRate), held to the
// prefill knee, as the planner's fleet limit is headroom times it
// (fleetRate): it carries decode's part of the TTFT. The prefill knee
// marker still shows the prefill knee. Prefill knee 20 r/s, decode's knee
// 40: with the TTFT's at 15 the cap is 0.85 x 15; at 25, above the prefill
// knee (a rate fallback, an always-answer at-least rate), 0.85 x 20, where
// it read 0.85 x 25. With no TTFT basis to read, the cap reads the prefill
// knee.
func TestPlanCapReadsTheTTFTsOwnKnee(t *testing.T) {
	decode := whatif.Answer{Value: 40}
	cs := &curveSet{prefillKnee: whatif.Answer{Value: 20}, decodeKnee: decode, decode: whatif.KneeEdge(decode, 0, false),
		tpotAsked: true, prefillRole: true}
	cs.capRefused = cs.capRefusal()
	ttft := func(knee float64) whatif.Answer {
		return whatif.Answer{Value: 1000, Basis: whatif.Basis{TTFT: &whatif.TTFTBasis{KneeRate: knee}}}
	}

	m := cs.withTTFTKnee(ttft(15)).markers(0.85)
	require.NotNil(t, m.OperatingCap.Value, "%+v", m.OperatingCap.Refused)
	assert.InDelta(t, 0.85*15, *m.OperatingCap.Value, 1e-12, "the TTFT's knee")
	require.NotNil(t, m.PrefillKnee.Value)
	assert.InDelta(t, 20.0, *m.PrefillKnee.Value, 1e-12, "the prefill knee is shown")

	m = cs.withTTFTKnee(ttft(25)).markers(0.85)
	require.NotNil(t, m.OperatingCap.Value, "%+v", m.OperatingCap.Refused)
	assert.InDelta(t, 0.85*20, *m.OperatingCap.Value, 1e-12, "a TTFT knee above the prefill knee: the prefill knee")

	m = cs.withTTFTKnee(whatif.Unanswerable{Reason: whatif.TargetBelowFloor}).markers(0.85)
	require.NotNil(t, m.OperatingCap.Value)
	assert.InDelta(t, 0.85*20, *m.OperatingCap.Value, 1e-12, "no TTFT knee read: the prefill knee")
	require.NotNil(t, cs.markers(0.85).OperatingCap.Value)
	assert.InDelta(t, 0.85*20, *cs.markers(0.85).OperatingCap.Value, 1e-12, "the cached set is not changed")
}

// HeldPrefillKnee, the rule the cap, the fleet limit and the report read
// the prefill side by: the lower of the TTFT's knee and the prefill knee
// where both read a finite positive rate; the TTFT's where the prefill
// knee reads none; the prefill knee where the TTFT's reads none.
func TestHeldPrefillKnee(t *testing.T) {
	refused := whatif.Unanswerable{Reason: whatif.NoPrefillCapacity}
	for name, c := range map[string]struct {
		ttft, prefill whatif.Result
		want          whatif.Result
	}{
		"the TTFT's under":      {whatif.Answer{Value: 15}, whatif.Answer{Value: 20}, whatif.Answer{Value: 15}},
		"the TTFT's above":      {whatif.Answer{Value: 25}, whatif.Answer{Value: 20}, whatif.Answer{Value: 20}},
		"a tie":                 {whatif.Answer{Value: 20, Flags: []whatif.Flag{"T"}}, whatif.Answer{Value: 20}, whatif.Answer{Value: 20, Flags: []whatif.Flag{"T"}}},
		"the TTFT's at 0":       {whatif.Answer{Value: 0}, whatif.Answer{Value: 20}, whatif.Answer{Value: 20}},
		"no TTFT knee":          {nil, whatif.Answer{Value: 20}, whatif.Answer{Value: 20}},
		"the prefill refused":   {whatif.Answer{Value: 25}, refused, whatif.Answer{Value: 25}},
		"the prefill at 0":      {whatif.Answer{Value: 25}, whatif.Answer{Value: 0}, whatif.Answer{Value: 25}},
		"neither reads a rate":  {whatif.Answer{Value: 0}, refused, refused},
		"no prefill knee":       {whatif.Answer{Value: 25}, nil, whatif.Answer{Value: 25}},
		"nothing at all":        {nil, nil, nil},
		"the TTFT's above +Inf": {whatif.Answer{Value: 25}, whatif.Answer{Value: math.Inf(1)}, whatif.Answer{Value: 25}},
	} {
		assert.Equal(t, c.want, HeldPrefillKnee(c.ttft, c.prefill), name)
	}
	got, ok := HeldPrefillKnee(whatif.Answer{Value: math.NaN()}, whatif.Answer{Value: 20}).(whatif.Answer)
	if assert.True(t, ok) {
		assert.InDelta(t, 20.0, got.Value, 0, "the TTFT's at NaN: the prefill knee")
	}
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
// at its target), 15 r/s here, held to the bucket's prefill knee
// (HeldPrefillKnee): 0.85 x the lower of the two at every bucket whose
// decode knee does not set the cap. A bucket whose prefill knee is under
// the stub's TTFT knee is checked too: before, its cap read 0.85 x 15,
// past its prefill knee.
func TestPlanPerBucketCapReadsTheTTFTsOwnKnee(t *testing.T) {
	r := &stubResolver{ttftKneeRate: 15}
	h := New(Config{Resolver: r, WhatifSchema: "schema-v3"}).Handler()
	out, body := plan(t, h, PlanRequest{InputsID: inputsOf(t, h), Fleet: &FleetKnob{Prefill: intp(2), Decode: intp(2)},
		SLO: &SLORequest{TTFT: looseTTFT, TPOT: &Objective{Statistic: "none"}}, Views: &ViewRequest{AllTrafficPerBucket: true}})
	require.NotEmpty(t, out.TTFT.PerBucket, "%s", body)
	under, above := 0, 0
	for _, l := range out.TTFT.PerBucket {
		require.NotNil(t, l.Knees, l.Bucket)
		pk, dk, oc := l.Knees.PrefillKnee, l.Knees.DecodeKnee, l.Knees.OperatingCap
		require.True(t, pk != nil && pk.Value != nil && dk != nil && dk.Value != nil, "%s: the knees price", l.Bucket)
		prefill := min(15, *pk.Value)
		if *dk.Value <= prefill {
			// Decode's knee sets the cap: not the prefill side's.
			continue
		}
		if *pk.Value < 15 {
			above++
		} else {
			under++
		}
		require.NotNil(t, oc, l.Bucket)
		require.NotNil(t, oc.Value, "%s: %+v", l.Bucket, oc.Refused)
		assert.InDelta(t, 0.85*prefill, *oc.Value, 1e-9, "%s: the lower of the bucket's TTFT knee 15 and its prefill knee %.4g", l.Bucket, *pk.Value)
	}
	require.Positive(t, under, "a bucket whose TTFT knee is under its prefill and decode knees")
	require.Positive(t, above, "a bucket whose TTFT knee is above its prefill knee")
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
