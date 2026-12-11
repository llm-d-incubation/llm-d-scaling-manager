package whatif

import (
	"slices"
	"testing"
)

// servedDecode is olsSweep on two replicas, with no served rate.
func servedDecode() Decode {
	d := olsSweep()
	d.Replicas = 2
	return d
}

// A lab fleet's decode line read the knee at the count that ran under the
// rate that count served stably (5.95 r/s where 7-8 was served; 4.75 where
// 5.8-6.4 was), so every rate it served read Saturated, and every prefill
// count priced against it too. Held to the served rate, the knee is at least
// it at that count and in proportion at others, and a rate between the
// line's knee and the served one answers, flagged, with the replica's
// slots full.
func TestDecodeKneeIsHeldToTheRateServed(t *testing.T) {
	own := mustAnswer(t, KneeRate(servedDecode())).Value
	served := 1.26 * own // C3: 7.5 served over a 5.95 knee
	d := servedDecode()
	d.Served = ServedRate{Replicas: 2, Rate: served}

	k := mustAnswer(t, KneeRate(d))
	near(t, "knee at the count that ran", k.Value, served, 1e-9)
	if !k.HasFlag(DecodeServedFloor) || !slices.Equal(k.Basis.BoundBy, []Bound{BoundServed}) {
		t.Errorf("knee flags %v, bound %v; want DecodeServedFloor, %q", k.Flags, k.Basis.BoundBy, BoundServed)
	}
	// Another count holds the rate one replica served.
	d3 := d
	d3.Replicas = 3
	near(t, "knee at 3", mustAnswer(t, KneeRate(d3)).Value, 1.5*served, 1e-9)

	between := 1.15 * own
	f, ok := FillAtRate(d, between).(Answer)
	if !ok {
		t.Fatalf("fill at %.4g r/s (line knee %.4g, served %.4g): %#v", between, own, served, FillAtRate(d, between))
	}
	near(t, "fill past the line's knee is k_full", f.Value, d.full().fill, 0)
	if !f.HasFlag(DecodeServedFloor) {
		t.Errorf("fill flags %v, want DecodeServedFloor", f.Flags)
	}
	if _, ok := DecodeAdmission(d, between).(Admission); !ok {
		t.Errorf("admission at %.4g r/s: %#v", between, DecodeAdmission(d, between))
	}
	if r, ok := FillAtRate(d, served).(Unanswerable); !ok || r.Reason != Saturated {
		t.Errorf("at the served rate itself: %#v, want Saturated", FillAtRate(d, served))
	}

	// Prefill priced against the decode line answers at that rate too.
	fl := measuredFleet(0.04)
	fl.Prefill.VP = 1e6
	fl.Decode = &d
	if _, ok := TTFTAt(fl, between, 0.9).(TTFT); !ok {
		t.Errorf("TTFT at %.4g r/s with the served decode: %#v", between, TTFTAt(fl, between, 0.9))
	}
}

// The served rate moves no figure under the line's own knee but the chain's
// near-full states, and never a TPOT: no step is read faster than the line
// prices it (a step speed-up would lower TPOT at every count, the unsafe
// direction). A served rate under the line's knee moves nothing at all.
func TestDecodeServedRateLowersNoTPOT(t *testing.T) {
	base := servedDecode()
	own := mustAnswer(t, KneeRate(base)).Value
	held := base
	held.Served = ServedRate{Replicas: 2, Rate: 1.3 * own}
	for _, h := range []float64{0.3, 0.6, 0.9} {
		a, b := SLOAtReplicas(base, ReplicasQuery{Rate: h * own}), SLOAtReplicas(held, ReplicasQuery{Rate: h * own})
		near(t, "mean TPOT at the same rate", tpotOf(t, b), tpotOf(t, a), 0)
	}
	// Past the line's knee the TPOT is the line's at k_full: what the base
	// reads past its knee (PastKneeFlags), not lower.
	past := SLOAtReplicas(held, ReplicasQuery{Rate: 1.1 * own})
	sat := SLOAtReplicas(base, ReplicasQuery{Rate: 1.1 * own})
	if tpotOf(t, past) < tpotOf(t, sat) {
		t.Errorf("TPOT past the line's knee %.6g under the saturated one %.6g", tpotOf(t, past), tpotOf(t, sat))
	}

	under := base
	under.Served = ServedRate{Replicas: 2, Rate: 0.8 * own}
	k := mustAnswer(t, KneeRate(under))
	near(t, "a served rate under the knee", k.Value, own, 0)
	if k.HasFlag(DecodeServedFloor) {
		t.Errorf("flags %v: a served rate under the knee holds nothing", k.Flags)
	}
	for _, r := range []float64{0.5 * own, 0.95 * own} {
		a, b := DecodeAdmission(base, r), DecodeAdmission(under, r)
		if a.(Admission).WaitProbability != b.(Admission).WaitProbability {
			t.Errorf("admission at %.4g moved: %v -> %v", r, a, b)
		}
	}
}

// tpotOf is the mean TPOT of an SLOAtReplicas answer, in seconds.
func tpotOf(t *testing.T, s DecodeSLO) float64 {
	t.Helper()
	a, ok := s.MeanTPOT.(Answer)
	if !ok {
		t.Fatalf("mean TPOT: %#v", s.MeanTPOT)
	}
	return a.Value
}
