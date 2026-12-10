package whatif

import (
	"math"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// liveFallbackDecode is the decode role of a live P/D fleet as the planner
// priced it on its fallback line: 11 replicas at 9-12% KV, every reading
// below the band, the floor below it 10.41 ms read at 1.6 to 4.3 sequences
// a replica, and the engines' floors by count rising 1.305 ms a sequence. The line's fill axis reads well above the fill Little's law
// gives, so the line itself reads under every floor at the fleet's rate:
// the TPOT is the floor's.
func liveFallbackDecode(replicas int) Decode {
	return Decode{
		Line:           itl.Model{A: 0.12183139801176206, B: 0.002026051449291884},
		Band:           DefaultBand(),
		CapacityTokens: 31616736,
		KVPerRequest:   80575,
		OutputTokens:   1129.9,
		ReplicaCap:     256,
		Replicas:       replicas,
		Tier:           TierFallback,
		BelowBand: BelowBand{Read: true, LeastITL: 0.010414663008574328, LeastSequences: 1.6000931917653598,
			MostSequences: 4.313751814836952, ByCount: itl.Model{A: 0.0013050639881809073, B: 0.007831711748098234}},
	}
}

// liveFallbackRate is the rate the fleet ran at, requests a second.
const liveFallbackRate = 5.7

// A replica running more sequences steps slower: above the fewest sequences
// the floor was read at, the mean TPOT rises with them as the engines' own
// floors by count do where those read above the lowest-count floor, so it
// rises as the fleet shrinks, up to the line at the band's bottom and the
// floor by count at the most sequences read. The
// negative control
// is the floor held at the lowest-count reading above those sequences, as
// before: every fleet of 3 to 10 replicas read 10.41 ms, and a TPOT target
// the 11 replicas that ran met was met by 4.
func TestMeanTPOTRisesWithTheCountAboveTheFloorsLeast(t *testing.T) {
	prev, prevSeqs := 0.0, 0.0
	for n := 11; n >= 3; n-- {
		d := liveFallbackDecode(n)
		k, ok := FillAtRate(d, liveFallbackRate).(Answer)
		if !ok {
			t.Fatalf("%d replicas: no fill at %g r/s", n, liveFallbackRate)
		}
		got := d.MeanTPOT(k.Value)
		seqs := CappedSequences(d.seenFill(k.Value), d.CapacityTokens, d.KVPerRequest, float64(d.ReplicaCap))
		m := d.BelowBand.ByCount
		byCount := m.A*min(seqs, d.BelowBand.MostSequences) + m.B
		rises := seqs >= d.BelowBand.LeastSequences && byCount > d.BelowBand.LeastITL
		// Past the most sequences read the floor is held flat (the test below).
		flat := prevSeqs > d.BelowBand.MostSequences
		if n < 11 && (got < prev || rises && !flat && !(got > prev)) {
			t.Errorf("%d replicas (%.2f sequences each): mean TPOT %.4f ms, %.4f ms at one more", n, seqs, 1000*got, 1000*prev)
		}
		// The floor is read no higher than the line at the band's bottom.
		top := d.Line.A*d.Band.Lo + d.Line.B
		if want := min(byCount, top); rises && math.Abs(got-want) > 1e-9 {
			t.Errorf("%d replicas (%.2f sequences each): mean TPOT %.4f ms, want the floor by count %.4f ms", n, seqs, 1000*got, 1000*want)
		}
		prev, prevSeqs = got, seqs
	}
}

// The rate at a TPOT target is the one whose mean TPOT is the target, where
// the floor by count above the fewest sequences sets the TPOT: the target's
// inversion reads the floor the forward reads.
func TestRateForTPOTReadsTheFloorAboveTheFloorsLeast(t *testing.T) {
	d := liveFallbackDecode(8)
	target := 0.0108
	r, ok := RateForTPOT(d, RateQuery{Target: TPOTTarget{Seconds: target}, Headroom: 1}).(Answer)
	if !ok {
		t.Fatalf("refused: %+v", RateForTPOT(d, RateQuery{Target: TPOTTarget{Seconds: target}, Headroom: 1}))
	}
	k, ok := FillAtRate(d, r.Value).(Answer)
	if !ok {
		t.Fatalf("no fill at the answered %g r/s", r.Value)
	}
	if got := d.MeanTPOT(k.Value); math.Abs(got-target) > 1e-6 {
		t.Errorf("at the answered %.4g r/s the mean TPOT is %.4f ms, want the target %.4f ms", r.Value, 1000*got, 1000*target)
	}
}

// The floor by count is a line through floors read between the fewest and
// the most sequences a replica ran: past the most it is read at the most,
// held flat, never extrapolated up to the line at the band's bottom, and
// with the most unknown it raises nothing above LeastITL. The negative
// control is the floor by count read at any count: a fleet whose replicas
// each run more than any reading did prices the extrapolated line.
func TestMeanTPOTHoldsTheFloorByCountAboveTheMostSequences(t *testing.T) {
	m := liveFallbackDecode(11).BelowBand.ByCount
	for n := 10; n >= 3; n-- {
		d := liveFallbackDecode(n)
		k, ok := FillAtRate(d, liveFallbackRate).(Answer)
		if !ok {
			t.Fatalf("%d replicas: no fill at %g r/s", n, liveFallbackRate)
		}
		seqs := CappedSequences(d.seenFill(k.Value), d.CapacityTokens, d.KVPerRequest, float64(d.ReplicaCap))
		most := (d.BelowBand.LeastSequences + seqs) / 2
		if !(m.A*most+m.B > d.BelowBand.LeastITL) {
			continue
		}
		d.BelowBand.MostSequences = most
		if got, want := d.MeanTPOT(k.Value), m.A*most+m.B; math.Abs(got-want) > 1e-9 {
			t.Errorf("%d replicas (%.2f sequences each, most read %.2f): mean TPOT %.4f ms, want the floor by count at the most, %.4f ms",
				n, seqs, most, 1000*got, 1000*want)
		}
		d.BelowBand.MostSequences = 0
		if got, want := d.MeanTPOT(k.Value), d.BelowBand.LeastITL; math.Abs(got-want) > 1e-9 {
			t.Errorf("%d replicas, most unknown: mean TPOT %.4f ms, want LeastITL %.4f ms", n, 1000*got, 1000*want)
		}
	}
}
