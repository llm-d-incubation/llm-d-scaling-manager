package whatifapi

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A What-if at a stated prefix hit under the hits the source's TTFT trend
// was measured at (here 0.94 to 0.97) does not read that trend in place of
// a prefill figure the model refused: the TTFT at the rate, the prefill
// limit and the fleet's limit carry no estimate value, each saying the hit
// is outside the measured range, and the headroom none. Read there, the
// trend priced a hit of 0.5 at the bucket's own 0.957: the fleet's limit was
// the decode limit, 5.90 r/s, and the TTFT under its 3 s target, where the
// model priced the prefill limit at 0.8 at 0.09 r/s. At a hit inside the
// range, or none stated, the trend stands as before. The negative control
// is the parent, 8fdd01aab (withHit returning ts unchanged): at 0.8, 0.5 and
// 0.0 the TTFT read 0.55 s and the fleet's limit 4.5 r/s.
func TestATTFTTrendDoesNotStandInAtAHitOutsideTheMeasuredRange(t *testing.T) {
	p90, _, ok := whatif.FitTrend([]whatif.TrendPoint{{X: 1, Y: 0.2}, {X: 2, Y: 0.3}, {X: 3, Y: 0.4}, {X: 4, Y: 0.5}})
	require.True(t, ok)
	tpot, _, ok := whatif.FitTrend([]whatif.TrendPoint{{X: 1, Y: 0.006}, {X: 2, Y: 0.007}, {X: 3, Y: 0.008}, {X: 4, Y: 0.009}})
	require.True(t, ok)
	measured := &trendSet{trends: map[trendKey]whatif.Trend{{whatif.EstimateTTFT, 0.9}: p90, {whatif.EstimateTPOT, 0}: tpot},
		why: map[trendKey]string{}, pd: true, hitLo: 0.94, hitHi: 0.97, hitOK: true}
	refused := Figure{Refused: &Refusal{Reason: string(whatif.TargetBelowFloor), Detail: "stub: the computed prompt alone exceeds the target"}}
	p := &planner{sc: Scenario{TTFT: ResolvedObjective{Statistic: "p90", Target: 0.25}, TPOT: &ResolvedObjective{Statistic: "mean", Target: 0.0075}}}
	priced := func(hit *float64) (*PlanResponse, *Estimate) {
		k := Knobs{Prefill: 3, Decode: 5, TTFTPercentile: 0.9, PrefixHit: hit}
		decode := Figure{Value: ptr(12.5), Unit: unitRate}
		o := &PlanResponse{Limits: Limits{Prefill: refused, Decode: &decode, Fleet: FleetLimit{Figure: refused},
			Chosen: Chosen{Rate: 2, Headroom: refused}}}
		ts := measured.withHit(k)
		p.limitEstimates(ts, o, k)
		x, _ := loadPerPod(whatif.EstimateTTFT, true, 2, 3, 5)
		return o, ts.estimate(refused, whatif.EstimateTTFT, 0.9, x, true, 3, 0)
	}
	for _, h := range []float64{0.8, 0.5, 0} {
		t.Run(fmt.Sprint(h), func(t *testing.T) {
			o, ttft := priced(&h)
			lim := o.Limits
			require.NotNil(t, lim.Prefill.Estimate)
			assert.Nil(t, lim.Prefill.Estimate.Value, "the prefill limit: %s", lim.Prefill.Estimate.Reason)
			assert.Contains(t, lim.Prefill.Estimate.Reason, "hit outside the measured range")
			require.NotNil(t, lim.Fleet.Estimate)
			assert.Nil(t, lim.Fleet.Estimate.Value, "the fleet's limit is not the decode limit: %s", lim.Fleet.Estimate.Reason)
			assert.Contains(t, lim.Fleet.Estimate.Reason, "hit outside the measured range")
			assert.Nil(t, lim.Chosen.Headroom.Estimate, "no headroom off a limit not known")
			assert.Nil(t, ttft.Value, "the TTFT at the rate: %s", ttft.Reason)
			assert.Contains(t, ttft.Reason, "hit outside the measured range: ")
		})
	}
	for name, hit := range map[string]*float64{"inside the range": ptr(0.957), "none stated": nil} {
		t.Run(name, func(t *testing.T) {
			o, ttft := priced(hit)
			require.NotNil(t, o.Limits.Prefill.Estimate.Value, o.Limits.Prefill.Estimate.Reason)
			require.NotNil(t, o.Limits.Fleet.Estimate.Value, o.Limits.Fleet.Estimate.Reason)
			require.NotNil(t, ttft.Value, ttft.Reason)
		})
	}
}
