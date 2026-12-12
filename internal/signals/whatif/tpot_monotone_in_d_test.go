package whatif

import (
	"fmt"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// moeFloorHeld is a decode role whose TPOT is held at the floor kept by count
// at every count the panel draws (synthetic, at the scale of a large MoE
// fleet): a steep line over a high intercept, a few sequences a rank, the
// floor read at 4 to 40 sequences. A fleet's Running and Planned counts are
// priced on one such line, so the panel's two predictions differ only by
// the count.
func moeFloorHeld() Decode {
	return Decode{
		Line:           itl.Model{A: 0.036386, B: 0.0092656},
		Band:           DefaultBand(),
		CapacityTokens: 31616736,
		KVPerRequest:   116837,
		OutputTokens:   900,
		ReplicaCap:     256,
		Tier:           TierHeld,
		BelowBand: BelowBand{Read: true, LeastITL: 0.0105, LeastSequences: 4, MostSequences: 40,
			ByCount: itl.Model{A: 0.0001, B: 0.0101}},
	}
}

// The mean TPOT priced at a fixed rate and shape on one line never falls as
// the decode replicas fall: fewer pods carry more sequences each, and every
// reader of the floor rises with the count (readFill). Once a count is past
// its knee, every count under it is too. The panel draws its predictions at
// Running, Planned and Needed from one plan each on this pricing, so a
// Planned count under Running never predicts a faster TPOT.
func TestMeanTPOT_NeverFallsAsTheDecodeReplicasFall(t *testing.T) {
	for name, base := range map[string]Decode{
		"0.6B warm-up, first fold": zeroSixBFold1(8000, 31.5),
		"floor held by count":      moeFloorHeld(),
	} {
		for _, rate := range []float64{0.5, 2, 6, 10, 20, 40} {
			t.Run(fmt.Sprintf("%s/%g r/s", name, rate), func(t *testing.T) {
				prev, prevN, past := 0.0, 0, false
				for n := 16; n >= 1; n-- {
					d := base
					d.Replicas = n
					r := SLOAtReplicas(d, ReplicasQuery{Rate: rate}).MeanTPOT
					a, ok := r.(Answer)
					if !ok || PastKnee(r) {
						past = true
						continue
					}
					if past {
						t.Fatalf("%d replicas answer %.6f s after a larger count was past its knee", n, a.Value)
					}
					if prevN > 0 && a.Value < prev-1e-12 {
						t.Errorf("%d replicas: mean TPOT %.6f s, under %.6f s at %d replicas", n, a.Value, prev, prevN)
					}
					prev, prevN = a.Value, n
				}
				if prevN == 0 && !past {
					t.Fatal("premise: no count answered")
				}
			})
		}
	}
}
