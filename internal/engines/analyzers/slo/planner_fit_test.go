package slo

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/aggregation"
)

// stubFitter answers every query with ans, ok, and keeps the queries.
type stubFitter struct {
	ans PlannerFitAnswer
	ok  bool
	got []PlannerFitQuery
}

func (s *stubFitter) SizeOnFit(_ context.Context, q PlannerFitQuery) (PlannerFitAnswer, bool) {
	s.got = append(s.got, q)
	return s.ans, s.ok
}

// replicasAt is the count the composite reads off an entry: its role's
// demand over the per-replica capacity at the scale-up threshold, rounded
// up.
func replicasAt(t *testing.T, res *domain.AnalyzerResult, vc domain.VariantCapacity, scaleUp float64) int {
	t.Helper()
	demand, ok := aggregation.DemandForRole(res, domain.RoleOfVC(vc))
	require.True(t, ok)
	require.Greater(t, vc.PerReplicaCapacity, 0.0)
	n := demand / (vc.PerReplicaCapacity * scaleUp)
	c := int(n)
	if float64(c) < n-1e-9 {
		c++
	}
	return c
}

// Off from the constructor, and off it sizes nothing. On, each role the
// fitter sized is entered at exactly its count, labelled planner-sized, and
// the fitter is asked for the cycle's decode and prefill variants; where the
// fitter has no count, nothing of this analyzer's sizes (saturation's count
// stands, the prior), and the sizing says so.
func TestPlannerFit_EntersTheFittersCounts(t *testing.T) {
	assert.False(t, New(nil, nil).sizesOnPlannerFit, "off from the constructor")
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	in := plannerCycle(20)
	cfg := policy(30*time.Millisecond, 0)
	scaleUp, _ := cfg.AnalyzerThresholds(domain.SaturationAnalyzerName)
	if !(scaleUp > 0 && scaleUp <= 1) {
		scaleUp = 1
	}
	ctx := context.Background()

	a := plannerAnalyzer(t, false)
	fit := &stubFitter{ans: PlannerFitAnswer{Decode: 7, Prefill: 3, Sized: 21, Source: PlannerFitFull, Trusted: true}, ok: true}
	a.SetPlannerFitter(fit)
	res := plannerResult()
	require.Nil(t, a.sizeOnPlannerFit(ctx, in, cfg, readFleet(in), []generatingLine{plannerLine()}, res, now), "off: no sizing")
	assert.Equal(t, "slo-own", res.VariantCapacities[1].Reason, "off: the result is untouched")
	assert.Empty(t, fit.got, "off: the fitter is not asked")

	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchSizesOnPlannerFit: true}))
	require.True(t, a.SizesOnPlannerFit())
	res = plannerResult()
	got := a.sizeOnPlannerFit(ctx, in, cfg, readFleet(in), []generatingLine{plannerLine()}, res, now)
	require.NotNil(t, got)
	assert.Empty(t, got.Unmet)
	require.Len(t, fit.got, 1)
	assert.Equal(t, PlannerFitQuery{Namespace: "ns", ModelID: "m", Now: now, Decode: "d1", Prefill: "p1"}, fit.got[0])
	assert.Equal(t, 7, got.Decode)
	assert.Equal(t, 3, got.Prefill)
	assert.Equal(t, PlannerFitFull, got.Source)
	assert.True(t, got.Fit.Trusted)
	for _, vc := range res.VariantCapacities {
		assert.Equal(t, ReasonPlannerSized, vc.Reason, vc.VariantName)
		want := map[string]int{"d1": 7, "p1": 3}[vc.VariantName]
		assert.Equal(t, want, replicasAt(t, res, vc, scaleUp), "%s: the composite reads the fitter's count", vc.VariantName)
	}
	assert.Equal(t, got.Decode, a.PlannerSizings()["ns|m"].Decode, "kept as the model's last sizing")

	// No count: nothing sized, every variant no-data, the prior labelled.
	fit.ok, fit.ans = false, PlannerFitAnswer{}
	res = plannerResult()
	got = a.sizeOnPlannerFit(ctx, in, cfg, readFleet(in), []generatingLine{plannerLine()}, res, now.Add(15*time.Second))
	require.NotNil(t, got)
	assert.Equal(t, plannerUnmetNoFit, got.Unmet)
	assert.Equal(t, PlannerFitPrior, got.Source)
	assert.Zero(t, got.Decode)
	for _, vc := range res.VariantCapacities {
		assert.Equal(t, domain.ReasonNoData, vc.Reason, vc.VariantName)
	}

	// No fitter: the same, and why.
	a.SetPlannerFitter(nil)
	res = plannerResult()
	got = a.sizeOnPlannerFit(ctx, in, cfg, readFleet(in), []generatingLine{plannerLine()}, res, now.Add(30*time.Second))
	assert.Equal(t, plannerUnmetNoFitter, got.Unmet)
}

// With no output length read yet (the analyzer set no demand), a count from
// the fitter is still entered, at the arrival rate as its demand: the first
// cycle has a count.
func TestPlannerFit_SizesBeforeAnyShape(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	in := plannerCycle(20)
	cfg := policy(30*time.Millisecond, 0)
	a := plannerAnalyzer(t, false)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchSizesOnPlannerFit: true}))
	a.SetPlannerFitter(&stubFitter{ans: PlannerFitAnswer{Decode: 5, Sized: 20, Source: PlannerFitFallback}, ok: true})
	res := plannerResult()
	res.TotalDemand, res.RoleDemand = 0, nil
	res.VariantCapacities[1].TotalDemand = 0
	got := a.sizeOnPlannerFit(context.Background(), in, cfg, readFleet(in), []generatingLine{plannerLine()}, res, now)
	require.NotNil(t, got)
	assert.Equal(t, 5, got.Decode)
	assert.Zero(t, got.Prefill, "the fitter sized no prefill")
	d := res.VariantCapacities[1]
	assert.Equal(t, ReasonPlannerSized, d.Reason)
	assert.Equal(t, 20.0, d.TotalDemand)
	scaleUp, _ := cfg.AnalyzerThresholds(domain.SaturationAnalyzerName)
	if !(scaleUp > 0 && scaleUp <= 1) {
		scaleUp = 1
	}
	assert.Equal(t, 5, replicasAt(t, res, d, scaleUp))
	assert.Equal(t, domain.ReasonNoData, res.VariantCapacities[0].Reason, "prefill not sized")
}
