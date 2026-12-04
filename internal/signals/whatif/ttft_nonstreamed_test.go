package whatif

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// mixTerm is a term on the learned rest with a non-streamed mix learned off
// the streaming label (share, 400 output tokens), and coord the rest's own
// share behind a coordinator (0 for the router's streamed TTFT).
func mixTerm(share, coord float64, split bool) DecodeTerm {
	source := ""
	if coord > 0 {
		source = domain.TTFTSourceCoordinator
	}
	est := prefill.DecodeTermEstimate{Decode: prefill.DecodeFit{Base: 0.002, PerToken: 3e-6, PerStep: 5},
		Hop:       prefill.HopFit{Refused: prefill.TooFewHopWindows},
		Rest:      prefill.RestFit{Level: 0.15, Windows: 30, Share: coord, OutputTokens: 400, Source: source},
		StreamMix: prefill.StreamMixFit{Share: share, OutputTokens: 400, Windows: 30, Source: prefill.StreamMixFromLabel}}
	t := TermFromEstimate(est)
	t.StreamSplit = split
	return t
}

// splitFleets is the same fleet with the split off and on.
func splitFleets(share, coord float64) (off, on TTFTFleet) {
	a, b := mixTerm(share, coord, false), mixTerm(share, coord, true)
	return termFleet(&a), termFleet(&b)
}

// generationAt is O * ITL at the fill a request sees at rate.
func generationAt(t *testing.T, fl TTFTFleet, rate, out float64) float64 {
	t.Helper()
	d := *fl.Decode
	k, ok := d.fillAtReplicaRate(rate / float64(d.Replicas))
	if !ok {
		t.Fatal("no fill")
	}
	return out * d.itlAt(d.seenFill(k))
}

var splitQs = []float64{0, 0.5, 0.9, 0.95}

// With the split on and no share mixed in (the router's streamed TTFT), the
// TTFT is the one priced with it off, field by field, at every rate and
// percentile: the non-streamed requests sit beside it and move nothing.
func TestStreamSplit_TheStreamedTTFTDoesNotMove(t *testing.T) {
	off, on := splitFleets(0.05, 0)
	for _, rate := range []float64{1, 8, 12} {
		for _, q := range splitQs {
			a, b := mustTTFT(t, ttftAt(t, off, rate, q)), mustTTFT(t, ttftAt(t, on, rate, q))
			if a.NonStreamed != nil {
				t.Fatalf("split off priced the non-streamed requests: %+v", a.NonStreamed)
			}
			if b.NonStreamed == nil || b.NonStreamed.Refused != "" {
				t.Fatalf("rate %g q %g: split on priced none: %+v", rate, q, b.NonStreamed)
			}
			b.NonStreamed = nil
			if !reflect.DeepEqual(a, b) {
				t.Errorf("rate %g q %g: the streamed TTFT moved:\noff %+v\non  %+v", rate, q, a, b)
			}
		}
	}
}

// Behind a coordinator the split takes the share out of the TTFT: the figure
// is the streamed one the split-off price kept beside the mixture (the mean;
// a percentile mixes only under the front law), and no part of it is the
// non-streamed generation.
func TestStreamSplit_TheCoordinatorShareLeavesTheTTFT(t *testing.T) {
	off, on := splitFleets(0.05, 0.05)
	for _, q := range []float64{0, 0.9} {
		a, b := mustTTFT(t, ttftAt(t, off, 8, q)), mustTTFT(t, ttftAt(t, on, 8, q))
		want := a.Seconds
		if q == 0 {
			if !(a.Streamed > 0) || !(a.Seconds > a.Streamed) || !(a.Parts.NonStreamed > 0) {
				t.Fatalf("split off mixes no share: %+v", a)
			}
			want = a.Streamed
		}
		if b.Seconds != want {
			t.Errorf("q %g: split on %g, want the streamed %g", q, b.Seconds, want)
		}
		if b.Streamed != 0 || b.Parts.NonStreamed != 0 {
			t.Errorf("q %g: split on still mixes: streamed %g, part %g", q, b.Streamed, b.Parts.NonStreamed)
		}
		if ns, ok := stepNamed(b.Steps, StepNonStreamed); !ok || ns.Seconds != 0 || ns.Replicas != "" {
			t.Errorf("q %g: non-streamed step %+v", q, ns)
		}
	}
}

// A non-streamed request's end-to-end time is the streamed TTFT at the
// percentile plus its generation, O tokens at the ITL of the fill.
func TestStreamSplit_E2EIsTheStreamedTTFTPlusTheGeneration(t *testing.T) {
	_, on := splitFleets(0.05, 0)
	const rate = 8.0
	ns := mustTTFT(t, ttftAt(t, on, rate, 0.9)).NonStreamed
	if ns == nil || ns.Refused != "" {
		t.Fatalf("no figure: %+v", ns)
	}
	g := generationAt(t, on, rate, 400)
	nearRel(t, "generation", ns.Generation, g, 1e-12)
	for i, got := range []float64{ns.Mean, ns.P50, ns.P90, ns.P95} {
		want := mustTTFT(t, ttftAt(t, on, rate, splitQs[i])).Seconds + g
		nearRel(t, "e2e", got, want, 1e-12)
	}
	if ns.Share != 0.05 || ns.OutputTokens != 400 || ns.Source != prefill.StreamMixFromLabel {
		t.Errorf("mix %+v", ns)
	}
	if !(ns.P95 > ns.P90 && ns.P90 > ns.P50) {
		t.Errorf("percentiles not rising: %+v", ns)
	}
}

// With no end-to-end target the rate is the TTFT target's, as with the split
// off: the non-streamed requests' latency adds no replica.
func TestStreamSplit_NoTargetAddsNoReplica(t *testing.T) {
	off, on := splitFleets(0.2, 0)
	tg := TTFTTarget{Seconds: 2, Percentile: 0.9}
	a, b := rateForTTFT(t, off, tg), rateForTTFT(t, on, tg)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("the rate moved: off %+v, on %+v", a, b)
	}
	// A target every rate meets does not move it either.
	on.E2E, on.E2ESizing = E2ETarget{Seconds: 1e4, Percentile: 0.9}, true
	if c := rateForTTFT(t, on, tg); !reflect.DeepEqual(a, c) {
		t.Errorf("a lenient end-to-end target moved the rate: %+v, %+v", a, c)
	}
}

// An end-to-end target under what the TTFT target's rate gives holds the
// rate down, bound by it, at the rate whose end-to-end time meets it.
func TestStreamSplit_AnE2ETargetHoldsTheRate(t *testing.T) {
	_, on := splitFleets(0.05, 0)
	tg := TTFTTarget{Seconds: 2, Percentile: 0.9}
	free := mustAnswer(t, rateForTTFT(t, on, tg))
	at := mustTTFT(t, ttftAt(t, on, free.Value, 0.9))
	floor := mustTTFT(t, ttftAt(t, on, 0, 0.9)).Seconds + generationAt(t, on, 0, 400)
	// Half-way between the floor and the end-to-end time at the free rate.
	on.E2E = E2ETarget{Seconds: (floor + at.Seconds + generationAt(t, on, free.Value, 400)) / 2, Percentile: 0.9}
	// Without E2ESizing (the default) the target is judged, never sized on.
	if got := mustAnswer(t, rateForTTFT(t, on, tg)); got.Value != free.Value || slices.Contains(got.Basis.BoundBy, BoundE2E) {
		t.Fatalf("sized on with E2ESizing off: %+v, free %g", got, free.Value)
	}
	if ns := mustTTFT(t, ttftAt(t, on, free.Value, 0.9)).NonStreamed; ns == nil || ns.Met {
		t.Fatalf("not judged with E2ESizing off: %+v", ns)
	}
	on.E2ESizing = true
	held := mustAnswer(t, rateForTTFT(t, on, tg))
	if !(held.Value < free.Value) {
		t.Fatalf("held %g, free %g", held.Value, free.Value)
	}
	if !reflect.DeepEqual(held.Basis.BoundBy, []Bound{BoundE2E}) {
		t.Errorf("bound by %v", held.Basis.BoundBy)
	}
	ns := mustTTFT(t, ttftAt(t, on, held.Value, 0.9)).NonStreamed
	if ns == nil || !ns.Met || ns.Target != on.E2E {
		t.Fatalf("verdict at the held rate %+v", ns)
	}
	nearRel(t, "end-to-end at the held rate", ns.AtTarget, on.E2E.Seconds, 1e-3)
	if miss := mustTTFT(t, ttftAt(t, on, free.Value, 0.9)).NonStreamed; miss.Met {
		t.Errorf("met at the free rate: %+v", miss)
	}
}

// A target the end-to-end time at no load already reaches is refused: no
// replica count meets it.
func TestStreamSplit_AnE2ETargetUnderTheFloorIsRefused(t *testing.T) {
	_, on := splitFleets(0.05, 0)
	on.E2E, on.E2ESizing = E2ETarget{Seconds: 0.5, Percentile: 0.9}, true
	u, ok := rateForTTFT(t, on, TTFTTarget{Seconds: 2, Percentile: 0.9}).(Unanswerable)
	if !ok || u.Reason != TargetBelowFloor || !strings.Contains(u.Detail, "at or below their floor") {
		t.Fatalf("got %+v", u)
	}
}

// With a target but nothing to price it on, the figure says why, and the
// rate is the TTFT target's.
func TestStreamSplit_ATargetWithNoMixSaysWhy(t *testing.T) {
	off, on := splitFleets(0, 0)
	if ns := mustTTFT(t, ttftAt(t, on, 8, 0.9)).NonStreamed; ns != nil {
		t.Fatalf("no mix and no target: %+v", ns)
	}
	tg := TTFTTarget{Seconds: 2, Percentile: 0.9}
	want := rateForTTFT(t, on, tg)
	for _, fl := range []TTFTFleet{off, on} {
		fl.E2E = E2ETarget{Seconds: 10, Percentile: 0.9}
		ns := mustTTFT(t, ttftAt(t, fl, 8, 0.9)).NonStreamed
		if ns == nil || ns.Refused == "" || ns.Met {
			t.Errorf("no reason given: %+v", ns)
		}
		if got := rateForTTFT(t, fl, tg); !reflect.DeepEqual(got, want) {
			t.Errorf("an unpriced target moved the rate: %+v, %+v", got, want)
		}
	}
}

// A target no question can ask is a usage error.
func TestStreamSplit_AnInvalidTargetIsRefused(t *testing.T) {
	_, on := splitFleets(0.05, 0)
	for _, e := range []E2ETarget{{Seconds: -1}, {Seconds: 1, Percentile: 1.5}} {
		on.E2E = e
		if u, ok := ttftAt(t, on, 8, 0.9).(Unanswerable); !ok || u.Reason != InvalidInput {
			t.Errorf("%+v: %+v", e, u)
		}
		if u, ok := rateForTTFT(t, on, TTFTTarget{Seconds: 2}).(Unanswerable); !ok || u.Reason != InvalidInput {
			t.Errorf("%+v: %+v", e, u)
		}
	}
}
