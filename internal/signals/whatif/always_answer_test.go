package whatif

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every refusal but an input error is answered at its safe edge, with a
// band and its reason as a flag: below the floor 0, with an at-least rate
// that rate over the factor, with nothing known 0.
func TestAnswerRefused_EveryRefusalAtItsSafeEdge(t *testing.T) {
	reasons := []Reason{TargetBelowFloor, TargetNearFloor, NoLine, NoCapacity, NoBatchCap, NoTraffic, NoTPOTHistogram,
		Saturated, NoDecodeReplicas, NoFixedLatency, NoPrefillCapacity, PastLowerBoundKnee}
	for _, r := range reasons {
		for _, atLeast := range []float64{0, 12} {
			got := AnswerRefused(Unanswerable{Reason: r, Flags: []Flag{AssumedVP}}, atLeast, true)
			a, ok := got.(Answer)
			require.True(t, ok, "%s answers", r)
			require.NotNil(t, a.Band, r)
			require.NotNil(t, a.Basis.TTFT, r)
			assert.True(t, a.HasFlag(AnsweredRefusal), r)
			assert.True(t, a.HasFlag(RefusedReason(r)), r)
			assert.True(t, a.HasFlag(AssumedVP), "%s keeps the refusal's flags", r)
			assert.LessOrEqual(t, a.Band.Lo, a.Value, r)
			assert.GreaterOrEqual(t, a.Band.Hi, a.Value, r)
			assert.LessOrEqual(t, a.Value, atLeast, "%s: never above the at-least rate", r)
			switch {
			case r == TargetBelowFloor || r == TargetNearFloor:
				assert.Zero(t, a.Value, r)
				assert.True(t, a.HasFlag(SLOBelowFloor), r)
				assert.Equal(t, atLeast, a.Band.Hi, r)
			case atLeast > 0:
				assert.InDelta(t, atLeast/AlwaysAnswerFactor, a.Value, 1e-12, r)
				assert.InDelta(t, atLeast/AlwaysAnswerFactor/AlwaysAnswerFactor, a.Band.Lo, 1e-12, r)
				assert.True(t, a.HasFlag(AtLeastFromKnee), r)
			default:
				assert.Zero(t, a.Value, r)
				assert.True(t, a.HasFlag(NothingKnown), r)
			}
		}
	}

	in := Unanswerable{Reason: InvalidInput}
	assert.Equal(t, Result(in), AnswerRefused(in, 12, true), "an input error stands")
	ans := Answer{Value: 3}
	assert.Equal(t, Result(ans), AnswerRefused(ans, 12, true), "an answer stands")
	a := AnswerRefused(Unanswerable{Reason: NoLine}, 12, false).(Answer)
	assert.Nil(t, a.Basis.TTFT, "a decode rate carries no TTFT basis")
}

// The prefill role's at-least rate: its V_P, else the fallback's, else the
// fallback's served peak, over the busiest pod's prompt work.
func TestAtLeastKneeRate_FromVPThenTheFallback(t *testing.T) {
	fl := TTFTFleet{Prefill: Prefill{VP: 8000, Replicas: 2, PromptTokens: 4000, Imbalance: 1.25}}
	assert.InDelta(t, 2*8000/(4000*1.25), fl.AtLeastKneeRate(), 1e-12)
	fl.Prefill.Imbalance = 0
	assert.InDelta(t, 4.0, fl.AtLeastKneeRate(), 1e-12, "an imbalance under 1 is read as 1")

	fl.Prefill.VP = 0
	assert.Zero(t, fl.AtLeastKneeRate())
	fl.Fallback = &FallbackPrefill{ServedVP: 6000}
	assert.InDelta(t, 3.0, fl.AtLeastKneeRate(), 1e-12)
	fl.Fallback.From.VP = 10000
	assert.InDelta(t, 5.0, fl.AtLeastKneeRate(), 1e-12)
	fl.Prefill.PromptTokens = 0
	assert.Zero(t, fl.AtLeastKneeRate())
}
