package whatif

import (
	"fmt"
	"math"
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

// KneeEdge is the one rule a knee holds a fleet by: an answer at a known
// safe edge is read there; any other knee (refused, read at no finite
// positive rate, banded with no known safe edge, or answered in place of a
// refusal) is held as a refused one at the rate served over the factor
// squared; with nothing served, at 0 with always answer on and refused
// with it off. A refusal that stands has no edge.
func TestKneeEdge_OneRuleForEveryKnee(t *testing.T) {
	const served = 30.0
	held := served / AlwaysAnswerFactor / AlwaysAnswerFactor
	pinned := Unanswerable{Reason: PinnedDefaultB, Flags: []Flag{BelowFittedBand}}
	// written is an answer always answer gives in place of pinned with nothing
	// known, its flags written out by hand rather than built by AnswerRefused,
	// so that a change to the flags AnswerRefused writes is caught here.
	written := Answer{Value: 0, Band: &Interval{}, Flags: []Flag{"BelowFittedBand", "AnsweredRefusal", "RefusedPinnedDefaultB", "NothingKnown"}}
	for name, c := range map[string]struct {
		knee   Result
		served float64
		edge   float64
		how    KneeHow
	}{
		"no band":                       {Answer{Value: 12}, served, 12, KneeKnown},
		"band below the point":          {Answer{Value: 12, Band: &Interval{Lo: 8, Hi: 14}}, served, 8, KneeKnown},
		"band above the point":          {Answer{Value: 12, Band: &Interval{Lo: 13, Hi: 15}}, served, 12, KneeKnown},
		"point NaN, band from 8":        {Answer{Value: math.NaN(), Band: &Interval{Lo: 8, Hi: 14}}, served, held, KneeHeldAsRefused},
		"point NaN, nothing served":     {Answer{Value: math.NaN(), Band: &Interval{Lo: 8, Hi: 14}}, 0, 0, KneeHeldAsRefused},
		"point 0":                       {Answer{Value: 0}, served, held, KneeHeldAsRefused},
		"point -3, band from 8":         {Answer{Value: -3, Band: &Interval{Lo: 8, Hi: 14}}, served, held, KneeHeldAsRefused},
		"point +Inf":                    {Answer{Value: math.Inf(1)}, served, held, KneeHeldAsRefused},
		"band from 0":                   {Answer{Value: 12, Band: &Interval{Lo: 0, Hi: 14}}, served, held, KneeHeldAsRefused},
		"band from NaN":                 {Answer{Value: 12, Band: &Interval{Lo: math.NaN(), Hi: 14}}, served, held, KneeHeldAsRefused},
		"refused":                       {pinned, served, held, KneeHeldAsRefused},
		"refused, nothing served":       {pinned, 0, 0, KneeHeldAsRefused},
		"answered refusal":              {written, served, held, KneeHeldAsRefused},
		"answered refusal, nothing":     {written, 0, 0, KneeHeldAsRefused},
		"answered refusal, at a served": {AnswerRefused(pinned, served, false), served, held, KneeHeldAsRefused},
		"no knee":                       {nil, served, held, KneeHeldAsRefused},
		"a refusal that stands":         {Unanswerable{Reason: InvalidInput}, served, 0, KneeRefused},
	} {
		for _, always := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, always answer %t", name, always), func(t *testing.T) {
				r := KneeEdge(c.knee, c.served, always)
				if c.how == KneeHeldAsRefused && c.edge == 0 && !always {
					// Held at 0 is always answer's to give: off, the
					// knee's refusal stands, with no edge.
					assert.Equal(t, KneeRefused, r.How)
					assert.Zero(t, r.Edge)
					assert.Nil(t, r.Answer)
					u, _ := KneeRefusal(c.knee)
					require.NotNil(t, r.Refusal)
					assert.Equal(t, u.Reason, r.Refusal.Reason)
					assert.Equal(t, u.Flags, r.Refusal.Flags)
					return
				}
				kneeEdgeCase(t, c.knee, c.served, c.edge, c.how, r)
			})
		}
	}
	// An answer in place of a refusal is held for the refusal it stood in
	// for, its own flags kept, the stand-in's taken off.
	u, ok := KneeRefusal(written)
	require.True(t, ok)
	assert.Equal(t, PinnedDefaultB, u.Reason)
	assert.Equal(t, []Flag{BelowFittedBand}, u.Flags)
	r := KneeEdge(written, served, false)
	require.NotNil(t, r.Answer)
	assert.ElementsMatch(t, []Flag{"BelowFittedBand", "AnsweredRefusal", "RefusedPinnedDefaultB", "AtLeastFromKnee"}, r.Answer.Flags)
}

// kneeEdgeCase checks r, KneeEdge's reading of knee at served, against the
// edge and how a case wants.
func kneeEdgeCase(t *testing.T, knee Result, served, edge float64, how KneeHow, r KneeReading) {
	t.Helper()
	assert.Equal(t, how, r.How)
	assert.InDelta(t, edge, r.Edge, 1e-12)
	switch r.How {
	case KneeKnown:
		require.NotNil(t, r.Answer)
		assert.Equal(t, knee, *r.Answer, "read off the knee itself")
		assert.Nil(t, r.Refusal)
		_, refused := KneeRefusal(knee)
		assert.False(t, refused)
	case KneeHeldAsRefused:
		require.NotNil(t, r.Answer)
		require.NotNil(t, r.Refusal, "the refusal it stands in for")
		u, _ := KneeRefusal(knee)
		assert.Equal(t, u, *r.Refusal)
		a := *r.Answer
		assert.True(t, a.HasFlag(AnsweredRefusal), "%v", a.Flags)
		want := AtLeastFromKnee
		if served == 0 {
			want = NothingKnown
		}
		assert.True(t, a.HasFlag(want), "%v", a.Flags)
		assert.False(t, a.HasFlag(AtLeastFromKnee) && a.HasFlag(NothingKnown), "one stood-in kind: %v", a.Flags)
	case KneeRefused:
		assert.Nil(t, r.Answer)
		require.NotNil(t, r.Refusal)
		assert.Equal(t, knee, *r.Refusal, "the refusal that stands")
	}
}

// ReasonOf reads back the reason RefusedReason writes, for every reason;
// an answer standing in for a refusal (AnswerRefused) carries exactly one
// such flag, naming its refusal, and KneeRefusal reads that refusal back.
// No other flag names a reason.
func TestReasonOf_RoundTripsEveryReason(t *testing.T) {
	for _, r := range everyReason {
		got, ok := ReasonOf(RefusedReason(r))
		assert.True(t, ok, r)
		assert.Equal(t, r, got)
		if Stands(r) {
			continue
		}
		for _, atLeast := range []float64{0, 12} {
			a, ok := AnswerRefused(Unanswerable{Reason: r, Flags: []Flag{BelowFittedBand}}, atLeast, false).(Answer)
			require.True(t, ok, r)
			var named []Reason
			for _, f := range a.Flags {
				if x, ok := ReasonOf(f); ok {
					named = append(named, x)
				}
			}
			assert.Equal(t, []Reason{r}, named, "%s: %v", r, a.Flags)
			u, refused := KneeRefusal(a)
			assert.True(t, refused, r)
			assert.Equal(t, r, u.Reason, "%v", a.Flags)
			assert.Equal(t, []Flag{BelowFittedBand}, u.Flags, "%s: the stand-in's flags taken off", r)
		}
	}
	for _, f := range []Flag{"Refused", AnsweredRefusal, NothingKnown, AtLeastFromKnee, SLOBelowFloor, BelowFittedBand, "refusedSaturated"} {
		_, ok := ReasonOf(f)
		assert.False(t, ok, f)
	}
}

// FinitePositive is the one test of a rate a knee can be read at: the
// knee's own (KneeRefusal) and the panel's lower knee read it.
func TestFinitePositive(t *testing.T) {
	for _, x := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -1} {
		assert.False(t, FinitePositive(x), x)
	}
	for _, x := range []float64{1e-300, 12} {
		assert.True(t, FinitePositive(x), x)
	}
}

// A KneeHow nobody set is a refusal, never a knee known: a zero reading
// holds no fleet.
func TestKneeHow_ZeroIsRefused(t *testing.T) {
	var zero KneeHow
	assert.Equal(t, KneeRefused, zero)
	assert.Equal(t, KneeRefused, KneeReading{}.How)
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

// HoldsRate is true for a reading that holds a fleet under a finite
// positive rate, and KneeEdge never reads an Edge at no finite rate, what
// it is given: a NaN or infinite point, band edge or rate served.
func TestKneeReadingHoldsRate(t *testing.T) {
	a := &Answer{Value: 12}
	for name, c := range map[string]struct {
		r    KneeReading
		want bool
	}{
		"known":            {KneeReading{Edge: 8, How: KneeKnown, Answer: a}, true},
		"held as refused":  {KneeReading{Edge: 3, How: KneeHeldAsRefused, Answer: a}, true},
		"held at 0":        {KneeReading{How: KneeHeldAsRefused, Answer: a}, false},
		"refused":          {KneeReading{Edge: 8, How: KneeRefused, Answer: a}, false},
		"no answer":        {KneeReading{Edge: 8, How: KneeKnown}, false},
		"edge NaN":         {KneeReading{Edge: math.NaN(), How: KneeKnown, Answer: a}, false},
		"edge +Inf":        {KneeReading{Edge: math.Inf(1), How: KneeKnown, Answer: a}, false},
		"edge negative":    {KneeReading{Edge: -1, How: KneeKnown, Answer: a}, false},
		"the zero reading": {KneeReading{}, false},
	} {
		assert.Equal(t, c.want, c.r.HoldsRate(), name)
	}
	nan, inf := math.NaN(), math.Inf(1)
	knees := []Result{Answer{Value: nan}, Answer{Value: inf}, Answer{Value: 12, Band: &Interval{Lo: nan, Hi: 14}},
		Answer{Value: 12, Band: &Interval{Lo: inf, Hi: inf}}, Answer{Value: 12, Band: &Interval{Lo: 8, Hi: nan}},
		Unanswerable{Reason: PinnedDefaultB}, Answer{Value: 12}}
	for i, k := range knees {
		for _, served := range []float64{0, 15, nan, inf, -1} {
			for _, always := range []bool{false, true} {
				r := KneeEdge(k, served, always)
				assert.True(t, Finite(r.Edge) && r.Edge >= 0, "knee %d, served %g, always %t: edge %g", i, served, always, r.Edge)
			}
		}
	}
}
