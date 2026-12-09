package whatif

import (
	"math"
	"slices"
	"testing"
)

// The knee is held at the fill the line's readings reached (Decode.FitTop):
// the slots stop at the sequences that fill holds, the bound says so, and
// every reader of the saturation point (the fill at a rate, the admission
// chain, the TPOT at a rate) saturates at the same rate. With no fit top, or
// one at or above what binds already, the knee is the band's or the batch
// cap's, to the last bit.
func TestKneeRate_HeldAtTheFitTop(t *testing.T) {
	open := olsSweep()
	open.ReplicaCap = 1 << 20 // the band's top binds, not the cap
	base := mustAnswer(t, KneeRate(open))
	if !slices.Equal(base.Basis.BoundBy, []Bound{BoundBandTop}) {
		t.Fatalf("bound %v, want the band's top", base.Basis.BoundBy)
	}

	held := open
	held.FitTop = 0.4
	knee := mustAnswer(t, KneeRate(held))
	if !slices.Equal(knee.Basis.BoundBy, []Bound{BoundFitTop}) {
		t.Fatalf("bound %v, want the fit top", knee.Basis.BoundBy)
	}
	slots := math.Floor(0.4 * held.CapacityTokens / held.KVPerRequest)
	fill := slots * held.KVPerRequest / held.CapacityTokens
	near(t, "the knee's fill", knee.Basis.Fill, fill, 1e-12)
	near(t, "the knee", knee.Value, slots/(held.OutputTokens*held.Line.ITLAt(fill)), 1e-9)
	if !(knee.Value < base.Value) {
		t.Errorf("knee %.4g, want under the band top's %.4g", knee.Value, base.Value)
	}

	// Past the held knee nothing carries the rate; under it the fill is the
	// line's, as before.
	between := (knee.Value + base.Value) / 2
	if _, ok := FillAtRate(held, between).(Unanswerable); !ok {
		t.Errorf("FillAtRate at %.4g r/s, past the held knee: want refused", between)
	}
	if _, ok := DecodeAdmission(held, between).(Unanswerable); !ok {
		t.Errorf("DecodeAdmission at %.4g r/s, past the held knee: want refused", between)
	}
	// The forward never refuses: the rate is refused, and the mean TPOT is
	// the one at the held knee's fill, flagged past the knee.
	past := SLOAtReplicas(held, ReplicasQuery{Rate: between})
	if _, ok := past.Rate.(Unanswerable); !ok {
		t.Errorf("the rate %.4g r/s, past the held knee: want refused", between)
	}
	mean := mustAnswer(t, past.MeanTPOT)
	near(t, "the mean TPOT past the held knee", mean.Value, held.Line.ITLAt(fill), 1e-12)
	if !slices.Contains(mean.Flags, RefusedReason(Saturated)) {
		t.Errorf("the mean TPOT past the held knee: flags %v, want %s", mean.Flags, RefusedReason(Saturated))
	}
	under := 0.5 * knee.Value
	near(t, "the fill under the held knee", mustAnswer(t, FillAtRate(held, under)).Value,
		mustAnswer(t, FillAtRate(open, under)).Value, 1e-12)

	// A fit top at or above the band's top, unknown, or not finite holds
	// nothing; one under the band's bottom is read at the bottom.
	for _, top := range []float64{0, -1, math.NaN(), math.Inf(1), open.Band.Hi, 0.95} {
		d := open
		d.FitTop = top
		if got := mustAnswer(t, KneeRate(d)); got.Value != base.Value || !slices.Equal(got.Basis.BoundBy, base.Basis.BoundBy) {
			t.Errorf("FitTop %g: knee %.6g by %v, want %.6g by %v", top, got.Value, got.Basis.BoundBy, base.Value, base.Basis.BoundBy)
		}
	}
	low := open
	low.FitTop = open.Band.Lo / 2
	atLo := open
	atLo.FitTop = open.Band.Lo
	near(t, "a fit top under the band", mustAnswer(t, KneeRate(low)).Value, mustAnswer(t, KneeRate(atLo)).Value, 0)

	// The batch cap below the fit top still binds.
	capped := held
	capped.ReplicaCap = 8
	if got := mustAnswer(t, KneeRate(capped)); !slices.Equal(got.Basis.BoundBy, []Bound{BoundBatchCap}) {
		t.Errorf("bound %v, want the batch cap", got.Basis.BoundBy)
	}
}
