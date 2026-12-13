package whatif

import (
	"slices"
	"strings"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// liveBucketDecode is decode on one 5-minute bucket of a live P/D window as
// the day plan priced it, held to the TPOT the router measured there
// (StepScale): 10 decode served 6.29 r/s at a mean TPOT of 11.12 ms, and
// the floor below the band, scaled with the steps, is 11.12 ms from 3.02 to
// 6.1 sequences a replica. The line's own error is 0.42 ms. The day plan
// sized the bucket at 6.628 r/s.
func liveBucketDecode(replicas int) Decode {
	return Decode{
		Line:           itl.Model{A: 0.040283503032260616, B: 0.010258042447938914},
		Band:           FillBand{Lo: 0.15, Hi: 0.8},
		CapacityTokens: 3.1616736e+07,
		StepScale:      1.1071111813395493,
		KVPerRequest:   103186.53682083185,
		OutputTokens:   926,
		ReplicaCap:     256,
		Replicas:       replicas,
		Tier:           TierPinnedB,
		BelowBand: BelowBand{Read: true, LeastITL: 0.011120676510009286, LeastSequences: 3.0238164017735345,
			MostSequences: 15.94523535092348, ByCount: itl.Model{A: 0.000524760800168587, B: 0.007919697670966166},
			KVPerRequest: 116837.2268446892},
		FloorError: 0.00042357781513366045,
		FitTop:     0.12117425403297444,
	}
}

// A mean TPOT target 1% under the floor, inside the line's own error, is
// met at the floor: 10 decode carry about what they measured carrying at
// 11.12 ms, and the bucket needs 11, not the 22 that reading the floor by
// count below every count it saw asked (each replica then held to fewer
// than 3.02 sequences, 0.31 r/s a replica). A target under the floor by
// more than the error (here, the same target on a line read within 0.1 ms)
// is refused: not reachable by adding replicas.
//
// The negative control for the first half is 5599afe8f: at 11 ms, 10
// decode read 3.06 r/s, flagged ExtrapolatedBelowFloor, and the bucket
// needed 22. For the refusal it is 22d7b7658, which read that target below
// the counts.
func TestATargetWithinTheFloorsErrorIsMetAtTheFloor(t *testing.T) {
	const sized = 6.628068294985682
	target := TPOTTarget{Seconds: 0.011}
	priced := func(d Decode, tgt TPOTTarget) Answer {
		t.Helper()
		a, ok := RateForTPOT(d, RateQuery{Target: tgt, Headroom: 0.85}).(Answer)
		if !ok {
			t.Fatalf("%d replicas at %g ms: no rate: %v", d.Replicas, 1000*tgt.Seconds, RateForTPOT(d, RateQuery{Target: tgt, Headroom: 0.85}))
		}
		return a
	}
	rate := func(n int, tgt TPOTTarget) Answer {
		t.Helper()
		return priced(liveBucketDecode(n), tgt)
	}

	at10 := rate(10, target)
	if !(at10.Value >= 6) {
		t.Errorf("10 decode at 11 ms carry %.3f r/s, want at least 6 (they served 6.29 at 11.12 ms)", at10.Value)
	}
	if !slices.Contains(at10.Flags, TargetWithinFloorError) || slices.Contains(at10.Flags, ExtrapolatedBelowFloor) {
		t.Errorf("10 decode at 11 ms: flags %v, want TargetWithinFloorError and not ExtrapolatedBelowFloor", at10.Flags)
	}
	needed := 0
	for n := 1; n <= 40; n++ {
		if rate(n, target).Value >= sized {
			needed = n
			break
		}
	}
	if needed < 1 || needed > 12 {
		t.Errorf("the bucket at %.3f r/s needs %d decode at 11 ms, want 1 to 12", sized, needed)
	}

	// Had the line read within 0.1 ms, 11 ms would be 0.12 ms under the
	// floor, past the error: no reading ran a replica at a lower TPOT, so
	// it is refused as below the measured floor, in plain words, at any
	// count, not read below the counts the floor saw.
	for _, n := range []int{10, 40} {
		tight := liveBucketDecode(n)
		tight.FloorError = 0.0001
		got := RateForTPOT(tight, RateQuery{Target: target, Headroom: 0.85})
		if u, ok := got.(Unanswerable); !ok || u.Reason != TargetBelowFloor || !strings.Contains(u.Detail, TPOTFloorUnreachable) {
			t.Errorf("%d decode at 11 ms, error 0.1 ms: %v, want TargetBelowFloor saying %q", n, got, TPOTFloorUnreachable)
		}
	}
	// 12 ms clears the floor: the line's own rate, unflagged.
	above := rate(10, TPOTTarget{Seconds: 0.012})
	if slices.Contains(above.Flags, TargetWithinFloorError) || !(above.Value > at10.Value) {
		t.Errorf("10 decode at 12 ms: %.3f r/s flags %v, want more than at 11 ms and no TargetWithinFloorError", above.Value, above.Flags)
	}
}
