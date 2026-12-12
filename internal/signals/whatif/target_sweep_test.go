package whatif

import (
	"fmt"
	"strings"
	"testing"
)

// The decode replicas a p90 TPOT target needs fall smoothly as the target
// loosens: on the live fleet of liveMTPDecode at 5.9 r/s, R_q 1.35 (the
// p90 its 312 TPOT windows read), sweeping the target from 14 to 20 ms in
// 0.5 ms steps, the count never rises and never falls by more than 2 from
// one step to the next. The negative control is the parent: the floor kept
// by count was held flat past the most sequences its readings ran and at
// the line's value at the band's bottom, so 3, 4 and 5 replicas read one
// p90 (19.86 ms), and the count fell from 6 at 19.5 ms to 3 at 20 ms.
func TestTPOTTargetSweep_NeededDecodeFallsSmoothly(t *testing.T) {
	const rate, ratio, maxReplicas, maxDrop = 5.9, 1.350019200957696, 32, 2
	p90 := func(n int) (float64, bool) {
		got := SLOAtReplicas(liveMTPDecode(n), ReplicasQuery{Rate: rate,
			PercentileTarget: &TPOTTarget{Percentile: 0.9, Ratio: TPOTRatio{Value: ratio}}})
		a, ok := got.PercentileTPOT.(Answer)
		return a.Value, ok
	}
	needed := func(target float64) int {
		for n := 1; n <= maxReplicas; n++ {
			if v, ok := p90(n); ok && v <= target {
				return n
			}
		}
		return maxReplicas + 1
	}
	var table strings.Builder
	prev := 0
	for i := 0; i <= 12; i++ {
		target := 0.014 + 0.0005*float64(i)
		n := needed(target)
		v, _ := p90(n)
		fmt.Fprintf(&table, "  %.1f ms: %d replicas (p90 %.2f ms)\n", 1000*target, n, 1000*v)
		if i > 0 {
			if n > prev {
				t.Errorf("target %.1f ms needs %d replicas, more than the %d a tighter target needed", 1000*target, n, prev)
			}
			if prev-n > maxDrop {
				t.Errorf("target %.1f ms needs %d replicas, %d fewer than at %.1f ms", 1000*target, n, prev-n, 1000*(target-0.0005))
			}
		}
		prev = n
	}
	t.Logf("needed decode by p90 TPOT target:\n%s", table.String())
}

// Fewer decode replicas than the floor's readings ever ran read a higher
// TPOT, not the same one: on liveMTPDecode at 5.9 r/s each count from 2 to
// 6 reads a higher mean TPOT than one replica more. On the parent 3 and 4
// replicas each read 14.71 ms, the floor kept by count held at the most
// sequences its readings ran.
func TestTPOTPastTheMostSequencesRisesAsReplicasFall(t *testing.T) {
	const rate = 5.9
	mean := func(n int) float64 {
		a, ok := SLOAtReplicas(liveMTPDecode(n), ReplicasQuery{Rate: rate}).MeanTPOT.(Answer)
		if !ok {
			t.Fatalf("%d replicas: no mean TPOT", n)
		}
		return a.Value
	}
	for n := 2; n <= 6; n++ {
		if a, b := mean(n), mean(n+1); !(a > b) {
			t.Errorf("%d replicas read %.3f ms, %d read %.3f ms: fewer replicas read no higher", n, 1000*a, n+1, 1000*b)
		}
	}
}
