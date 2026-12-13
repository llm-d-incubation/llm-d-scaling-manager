package whatif

import (
	"slices"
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
// answered between the floor and the floor extended below the counts it
// saw, flagged TargetWithinFloorError: 10 decode carry less than at the
// floor and more than at the error's far edge, and the bucket needs more
// than the 11 the floor needs and fewer than the 22 that edge needs. A
// target under the floor by more than the error (here, the same target on
// a line read within 0.1 ms) is read below the counts, flagged so.
//
// The negative control is 5599afe8f: at 11 ms, 10 decode read 3.06 r/s,
// flagged ExtrapolatedBelowFloor, and the bucket needed 22.
func TestATargetWithinTheFloorsErrorIsPricedBetweenTheFloors(t *testing.T) {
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
	top, edge := rate(10, TPOTTarget{Seconds: 0.01113}), rate(10, TPOTTarget{Seconds: 0.0107})
	if !(at10.Value < top.Value && at10.Value > edge.Value) {
		t.Errorf("10 decode at 11 ms carry %.3f r/s, want under the %.3f at 11.13 ms and over the %.3f at 10.70 ms", at10.Value, top.Value, edge.Value)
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
	if needed <= 11 || needed >= 22 {
		t.Errorf("the bucket at %.3f r/s needs %d decode at 11 ms, want 12 to 21", sized, needed)
	}

	// Had the line read within 0.1 ms, 11 ms would be 0.12 ms under the
	// floor, past the error: read below the counts the floor saw, as before.
	tight := liveBucketDecode(10)
	tight.FloorError = 0.0001
	below := priced(tight, target)
	if slices.Contains(below.Flags, TargetWithinFloorError) || !slices.Contains(below.Flags, ExtrapolatedBelowFloor) {
		t.Errorf("10 decode at 11 ms, error 0.1 ms: flags %v, want ExtrapolatedBelowFloor alone", below.Flags)
	}
	if !(below.Value < at10.Value/1.5) {
		t.Errorf("10 decode at 11 ms, error 0.1 ms: %.3f r/s, want well under the %.3f r/s held at the floor", below.Value, at10.Value)
	}
	// 12 ms clears the floor: the line's own rate, unflagged.
	above := rate(10, TPOTTarget{Seconds: 0.012})
	if slices.Contains(above.Flags, TargetWithinFloorError) || !(above.Value > at10.Value) {
		t.Errorf("10 decode at 12 ms: %.3f r/s flags %v, want more than at 11 ms and no TargetWithinFloorError", above.Value, above.Flags)
	}
}
