package slo

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/metrics"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The report-only v2 figures carry the planner's band for a figure its
// model priced only with SwitchLatencyEstimates on: off (the controller's
// constructor) no figure has one; on, each is the default envelope's cell
// for its class (a P/D model, one prefill pod), the values pinned from
// envelope.json so a class or a calibration read wrongly fails here. No
// figure moves. Only the planner's own TPOT (learner slo) is banded.
func TestLatencyEstimates_TheV2FiguresCarryThePlannersBand(t *testing.T) {
	// The refit runs in the foreground: a background one, started by
	// ObserveModelInputs, raced the switches this test sets and the TPOT it
	// writes below, and could land after them (the refit's zero default
	// ratio then dropped the planner's TPOT p90 and p95).
	a := tableOff(t, New(nil, nil).WithModelRefits(ModelRefitEvery, false))
	// The v2 TTFT fitted as the planner's default, v2nl-line, before the
	// window opens.
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchV2NLLine: true}))
	in, router := modelInputsCycle()
	in.ArrivalRate = 2
	in.ReplicaMetrics[1].KvUsageInstant, in.ReplicaMetrics[1].KvUsageInstantKnown = 0.5, true
	lines := map[string]whatif.Decode{"d1": {Line: itl.Model{A: 0.02, B: 0.01}}}
	a.beginCycle()
	a.ObserveModelInputs(in, router)
	a.mu.Lock()
	w := a.models[reportModel("ns", "m")]
	w.now.ttft = map[string]float64{constants.SLOStatisticMean: 0.1, constants.SLOStatisticP90: 0.2, constants.SLOStatisticP95: 0.3}
	w.tpot = tpotLearner{fit: pricedTPOT(), fittedAt: time.Now(), defaultRatio: [2]float64{1.5, 1.8}}
	require.Equal(t, 1, w.lastPrefillPods, "one serving prefill pod: the single-pod class, which no cell names")
	a.mu.Unlock()

	off := a.modelPredictions(in, lines)
	require.Len(t, off, 8)
	for _, p := range off {
		assert.Nil(t, p.Band, "off from the constructor: %s %s %s", p.Objective, p.Statistic, p.Learner)
	}

	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchLatencyEstimates: true, SwitchV2NLLine: true}))
	on := a.modelPredictions(in, lines)
	a.mu.Lock()
	a.v2NLLine = false
	a.mu.Unlock()
	for _, p := range a.modelPredictions(in, lines) {
		if p.Objective == constants.SLOObjectiveTTFT {
			assert.Nil(t, p.Band, "a v2 TTFT not fitted as v2nl-line is not the figure the band rests on")
		} else if p.Learner == learn.SLO {
			assert.NotNil(t, p.Band, "the TPOT is banded whatever the TTFT recipe")
		}
	}
	// With the class table, which does not read SwitchV2NLLine, the recipe
	// is the model that priced the TTFT.
	ttftBanded := func(v2NLLine bool, model whatif.QueueModel) (n int) {
		a.mu.Lock()
		a.classTable, a.v2NLLine = true, v2NLLine
		a.models[reportModel("ns", "m")].ttft.sel = whatif.ModelSelection{Model: string(model)}
		a.mu.Unlock()
		for _, p := range a.modelPredictions(in, lines) {
			if p.Objective == constants.SLOObjectiveTTFT && p.Band != nil {
				n++
			}
		}
		return n
	}
	assert.Equal(t, 3, ttftBanded(false, whatif.QueueRankMixtureNLLine), "the table priced v2nl-line: banded")
	assert.Zero(t, ttftBanded(true, whatif.QueueRankMixture), "the table priced the rank mixture as shipped: no band")
	a.mu.Lock()
	a.classTable, a.v2NLLine = false, true
	a.models[reportModel("ns", "m")].ttft.sel = whatif.ModelSelection{}
	a.mu.Unlock()
	require.Len(t, on, len(off))
	// The pooled row of each family and statistic (envelope.json): the
	// bands are calibrated per MoE class, which the slo analyzer does not
	// read, so it reads the pool; a TPOT percentile's is pooled over every
	// statistic. Each was tested held out.
	want := map[string]struct {
		q           float64
		calibration string
	}{
		"ttft/mean": {0.4419, whatif.EstimateCalibratedPooled},
		"ttft/p90":  {0.2581, whatif.EstimateCalibratedPooled},
		"ttft/p95":  {0.145, whatif.EstimateCalibratedPooled},
		"tpot/mean": {0.1843, whatif.EstimateCalibratedPooled},
		"tpot/p90":  {0.1843, whatif.EstimateCalibratedPooled},
		"tpot/p95":  {0.1843, whatif.EstimateCalibratedPooled},
	}
	for i, p := range on {
		assert.Equal(t, off[i].Seconds, p.Seconds, "the figure does not move")
		if p.Learner == learn.TPOTDistribution {
			assert.Nil(t, p.Band, "the v2 distribution's %s is not the planner's TPOT: no band", p.Statistic)
			continue
		}
		cell, ok := want[p.Objective+"/"+p.Statistic]
		require.True(t, ok, p.Objective+"/"+p.Statistic)
		require.NotNil(t, p.Band, "%s %s %s", p.Objective, p.Statistic, p.Learner)
		assert.Equal(t, metrics.SLOPredictionBand{Lower: p.Seconds * math.Exp(-cell.q), Upper: p.Seconds * math.Exp(cell.q),
			Calibration: cell.calibration, Reason: string(whatif.EstimateModel)}, *p.Band, "%s %s %s", p.Objective, p.Statistic, p.Learner)
	}
}

// An aggregated model's TPOT reads the pooled cell, as a P/D one does: the
// cells are MoE classes, which the slo analyzer does not read. A family no
// cell calibrates has no band.
func TestPredictionBand_ReadsTheClassAndAbstainsWithNoCell(t *testing.T) {
	assert.Nil(t, predictionBand(false, whatif.EstimateTPOT, constants.SLOStatisticMean, 0.02, true, 2), "off: no band")
	agg := predictionBand(true, whatif.EstimateTPOT, constants.SLOStatisticMean, 0.02, false, 0)
	require.NotNil(t, agg)
	assert.InDelta(t, 0.02*math.Exp(-0.1843), agg.Lower, 1e-12)
	assert.Equal(t, whatif.EstimateCalibratedPooled, agg.Calibration, "no MoE class read: the pool")
	p99 := predictionBand(true, whatif.EstimateTTFT, "p99", 1, true, 1)
	require.NotNil(t, p99, "the objective's own percentile reads the pooled cell")
	assert.InDelta(t, math.Exp(-0.4713), p99.Lower, 1e-12)
	assert.Nil(t, predictionBand(true, "itl", constants.SLOStatisticMean, 0.02, true, 2), "no cell for the family")
}

// A model with a prefill role is P/D for its band however many variants
// serve the role; with the bands calibrated per MoE class, which the slo
// analyzer does not read, a P/D TPOT reads the pooled row at its statistic,
// as an aggregated one does.
func TestHasPrefillRole_ReadsTheRoleNotThePair(t *testing.T) {
	two := []domain.VariantReplicaState{{VariantName: "p1", Role: domain.RolePrefill},
		{VariantName: "p2", Role: domain.RolePrefill}, {VariantName: "d1", Role: domain.RoleDecode}}
	assert.True(t, hasPrefillRole(two))
	assert.False(t, hasPrefillRole([]domain.VariantReplicaState{{VariantName: "a", Role: domain.RoleBoth}}))
	pd := predictionBand(true, whatif.EstimateTPOT, constants.SLOStatisticMean, 0.02, hasPrefillRole(two), 0)
	require.NotNil(t, pd)
	assert.Equal(t, whatif.EstimateCalibratedPooled, pd.Calibration, "the pooled row at its statistic")
	agg := predictionBand(true, whatif.EstimateTPOT, constants.SLOStatisticMean, 0.02, false, 0)
	assert.Equal(t, *agg, *pd, "the same row either way")
}
