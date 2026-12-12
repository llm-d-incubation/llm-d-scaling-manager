package whatif

import (
	"slices"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// liveMTPDecode is the decode role of a live P/D fleet of four-engine
// replicas running a speculating engine, as the planner priced it from a
// 78-minute window: the pinned-B line (A = 36.39 ms, B = 9.27 ms, per
// token), C = 31.6M tokens a replica, and the floor below the band, 10.04
// ms, with its floors by count kept at the replica's sequences (four
// engines each).
func liveMTPDecode(replicas int) Decode {
	return Decode{
		Line:           itl.Model{A: 0.03638614, B: 0.009265594},
		Band:           DefaultBand(),
		CapacityTokens: 31616736,
		KVPerRequest:   116837,
		OutputTokens:   1173,
		ReplicaCap:     256,
		Replicas:       replicas,
		Tier:           TierPinnedB,
		BelowBand: BelowBand{Read: true, LeastITL: 0.0100448, LeastSequences: 4 * 0.756, MostSequences: 4 * 3.986,
			ByCount: itl.Model{A: 0.00189596 / 4, B: 0.00715348}},
	}
}

// A TPOT held to a floor that does not move with the decode count says so
// (AtTPOTFloor), and one that falls as decode replicas are added does not:
// at 5.9 r/s, across 2 to 30 replicas, a flagged TPOT reads the same on one
// replica more, and an unflagged one reads lower. On 20 replicas each runs
// between the counts the floor by count reads under the lowest floor (held
// at 10.04 ms); on 10 it does not hold. On 3 each runs past the most
// sequences the floor was read at, and the floor is carried on at the
// line's slope, so one replica more reads lower and it is not flagged (it
// was held at 14.71 ms, and flagged, before the floor was carried on). The
// negative control is the parent: no figure said which TPOTs more decode
// replicas cannot lower.
//
// The flag reads the floor at the fill one replica more would run at,
// N/(N+1) of this one's; the fleet's own fill falls a little less than
// that (its TPOT feeds back into the sequences it holds), so a flagged
// TPOT may still fall by floorFlatTolerance or less: 14.71 to 14.62 ms
// from 4 replicas to 5 here.
func TestTPOTAtItsFloorSaysMoreReplicasDoNotLowerIt(t *testing.T) {
	const floorFlatTolerance = 0.01
	const rate = 5.9
	mean := func(n int) Answer {
		t.Helper()
		got := SLOAtReplicas(liveMTPDecode(n), ReplicasQuery{Rate: rate})
		a, ok := got.MeanTPOT.(Answer)
		if !ok {
			t.Fatalf("%d replicas: no mean TPOT: %+v", n, got.MeanTPOT)
		}
		return a
	}
	flagged := map[int]bool{}
	for n := 2; n <= 30; n++ {
		a, next := mean(n), mean(n+1)
		flagged[n] = slices.Contains(a.Flags, AtTPOTFloor)
		switch {
		case flagged[n] && !(next.Value >= a.Value*(1-floorFlatTolerance)):
			t.Errorf("%d replicas: %.4f ms flagged AtTPOTFloor, but %d read %.4f ms", n, 1000*a.Value, n+1, 1000*next.Value)
		case !flagged[n] && !(next.Value < a.Value):
			t.Errorf("%d replicas: %.4f ms not flagged, but %d read %.4f ms, no lower", n, 1000*a.Value, n+1, 1000*next.Value)
		}
	}
	for n, want := range map[int]bool{3: false, 10: false, 20: true} {
		if flagged[n] != want {
			t.Errorf("%d replicas (%.3f ms): flagged %v, want %v", n, 1000*mean(n).Value, flagged[n], want)
		}
	}
}
