package whatifapi

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A day plan asked nothing of its models prices with the ones its inputs
// carry, as a size on the same inputs does: a bucket at the inputs' shape
// needs the fleet a size at the bucket's sized rate answers, so the day plan,
// the fleets table and the What-if agree. classicModels asks for the
// planner's own, and cannot be asked beside experimentalModels.
func TestDayPlan_PricesWithTheInputsModelsAsASizeDoes(t *testing.T) {
	s0, e0 := shapeEntry(t, func(int) bool { return false }, 1, true)
	require.NotNil(t, e0.models(), "setup: the inputs carry a model")
	// Every bucket at the inputs' own shape, the one a size prices.
	e := *e0
	e.series = slices.Clone(e0.series)
	for i := range e.series {
		e.series[i].HasShape = false
	}
	s := New(Config{Resolver: s0.resolver, WhatifSchema: "schema-v3"})
	s.inputs.add(e.id, &e)
	slo := &SLORequest{TTFT: &Objective{Statistic: "p90", Target: f64(shapeTarget(t, &e))}}
	day := func(req DayPlanRequest) DayPlanResponse {
		t.Helper()
		req.InputsID, req.SLO = e.id, slo
		body, err := s.dayPlan(context.Background(), req)
		require.NoError(t, err)
		var out DayPlanResponse
		require.NoError(t, json.Unmarshal(body, &out))
		return out
	}
	plain, asked := day(DayPlanRequest{}), day(DayPlanRequest{ExperimentalModels: true})
	require.Len(t, plain.Buckets, len(asked.Buckets))
	compared := 0
	for i, b := range plain.Buckets {
		assert.Equal(t, asked.Buckets[i].Needed, b.Needed, "bucket %d: unset prices as the models asked", i)
		if b.Needed == nil || b.SizedRate == nil || b.Needed.Prefill == nil {
			continue
		}
		if compared >= 3 {
			continue
		}
		body, err := s.size(context.Background(), SizeRequest{InputsID: e.id, SLO: slo,
			Traffic: &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: b.SizedRate}}}})
		require.NoError(t, err)
		var z SizeResponse
		require.NoError(t, json.Unmarshal(body, &z))
		require.NotNil(t, z.Answer, "%s", body)
		assert.Equal(t, FleetCounts{Prefill: *b.Needed.Prefill, Decode: b.Needed.Decode}, z.Answer.Fleet,
			"bucket %d at %.3g r/s: the day plan's need is the size's fleet", i, *b.SizedRate)
		compared++
	}
	require.Positive(t, compared, "buckets compared with a size")

	_, err := s.dayPlan(context.Background(), DayPlanRequest{InputsID: e.id, SLO: slo, ExperimentalModels: true, ClassicModels: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ask for one")
	classic := day(DayPlanRequest{ClassicModels: true})
	assert.NotEqual(t, plain.DayPlanID, classic.DayPlanID, "the planner's own is another plan")
}
