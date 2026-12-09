package saturation

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The analytic TPOT tail is registered and on from the constructor, as in
// the planner's replay, and can be turned off. The planner's fill and the
// class prior stay off: an overshoot at a start is never taken back.
func TestDecodeC39Readers_OnFromTheConstructor(t *testing.T) {
	for _, name := range []string{SwitchDecodeAtPlannerFill, SwitchDecodeClassPrior} {
		require.False(t, *NewSaturationAnalyzer(nil).switchFields()[name], "%s stays off from the constructor", name)
	}
	for _, name := range []string{SwitchTPOTAnalyticTail} {
		fields := NewSaturationAnalyzer(nil).switchFields()
		require.Contains(t, fields, name)
		assert.True(t, *fields[name], "%s on from the constructor", name)

		a := NewSaturationAnalyzer(nil)
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{name: false}))
		assert.False(t, a.SwitchValues()[name], "%s can be turned off", name)
	}
}

// A p95 objective of 32 ms is sized at the mean the analytic tail gives for
// it, below 32 ms, and the k2 bound holds the replica at the lower fill that
// mean reaches. Off, or with a mean objective, the objective stands. The
// mean is the same fill the planner's percentile search finds on the same
// tail (whatif.RateForTPOT with TPOTRatio.Analytic), so the controller and
// the planner size one replica alike.
func TestTPOTAnalyticTail_SizesAtTheMeanThatMeetsThePercentile(t *testing.T) {
	sw := map[string]bool{SwitchK2BatchAtITLTarget: true, SwitchTPOTAnalyticTail: false}
	off := fillGateCycle(t, sw, domain.RoleDecode, "", true)
	off.cfg.SLO.TPOT.Percentile = 95
	rm := fillGateRow()
	assert.Equal(t, 0.032, off.tpotMeanTarget(rm, 1250, 500, nil), "off: the objective as a mean")

	sw[SwitchTPOTAnalyticTail] = true
	on := fillGateCycle(t, sw, domain.RoleDecode, "", true)
	assert.Equal(t, 0.032, on.tpotMeanTarget(rm, 1250, 500, nil), "a mean objective stands")

	on.cfg.SLO.TPOT.Percentile = 95
	mean := on.tpotMeanTarget(rm, 1250, 500, nil)
	line := on.itlModels["v"]
	tail := whatif.NewAnalyticTail(whatif.Decode{Line: line, CapacityTokens: float64(rm.TotalKvCapacityTokens)}, 0.95, 1250, 500,
		whatif.SpecDecode{})
	assert.InDelta(t, tail.MeanFor(0.032), mean, 1e-15)
	require.Less(t, mean, 0.032)

	bOff, bOn := on.k2ITLBoundAt("v", 0.032), on.k2ITLBoundAt("v", mean)
	require.True(t, bOff.applies() && bOn.applies(), "premise: %+v %+v", bOff, bOn)
	assert.Less(t, bOn.fill, bOff.fill, "the percentile holds the replica at a lower fill")

	// The planner's percentile search on the same tail finds the same fill.
	lo, hi := on.cfg.ITLBand()
	d := whatif.Decode{Line: line, Band: whatif.FillBand{Lo: lo, Hi: hi}, CapacityTokens: float64(rm.TotalKvCapacityTokens),
		KVPerRequest: 1250, OutputTokens: 500, ReplicaCap: 256, Replicas: 1}
	byMean, ok := whatif.RateForTPOT(d, whatif.RateQuery{Target: whatif.TPOTTarget{Seconds: mean}, Headroom: 1}).(whatif.Answer)
	require.True(t, ok)
	byTail, ok := whatif.RateForTPOT(d, whatif.RateQuery{Target: whatif.TPOTTarget{Seconds: 0.032, Percentile: 0.95,
		Ratio: whatif.TPOTRatio{Analytic: &tail}}, Headroom: 1}).(whatif.Answer)
	require.True(t, ok, "the percentile search answers")
	assert.InDelta(t, byMean.Basis.Fill, byTail.Basis.Fill, 1e-6)
}

// The policy's percentile reads 0 for a mean objective.
func TestTPOTAnalyticTail_PolicyPercentile(t *testing.T) {
	cfg := tpotFillPolicy(32 * time.Millisecond)
	assert.Equal(t, 0, cfg.SLO.TPOTPercentile())
	cfg.SLO.TPOT.Percentile = config.SLOPercentile(90)
	assert.Equal(t, 90, cfg.SLO.TPOTPercentile())
}
