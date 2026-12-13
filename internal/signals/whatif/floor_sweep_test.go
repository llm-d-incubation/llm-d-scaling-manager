package whatif

import (
	"fmt"
	"slices"
	"testing"
)

// liveBucketSized is the rate the day plan sized the live bucket of
// liveBucketDecode at.
const liveBucketSized = 6.628068294985682

// floorSweepStep is one target of a sweep: the fewest decode replicas whose
// rate at it reaches the sized rate, the answer there, and the mean TPOT
// those replicas price at the sized rate; or, where no count from 1 to 256
// answers, the reason 256 replicas were refused.
type floorSweepStep struct {
	ms      float64
	needed  int
	answer  Answer
	priced  float64
	refused Reason
}

// sweepNeeded sweeps mean TPOT targets from lo to hi hundredths of a ms on
// decode made by mk, sizing each at liveBucketSized on 1 to 256 replicas.
func sweepNeeded(mk func(int) Decode, lo, hi int) []floorSweepStep {
	var out []floorSweepStep
	for c := lo; c <= hi; c++ {
		s := floorSweepStep{ms: float64(c) / 100}
		tgt := TPOTTarget{Seconds: s.ms / 1000}
		for n := 1; n <= 256; n++ {
			if a, ok := RateForTPOT(mk(n), RateQuery{Target: tgt, Headroom: 0.85}).(Answer); ok && a.Value >= liveBucketSized {
				s.needed, s.answer = n, a
				break
			}
		}
		if s.needed > 0 {
			if m, ok := SLOAtReplicas(mk(s.needed), ReplicasQuery{Rate: liveBucketSized}).MeanTPOT.(Answer); ok {
				s.priced = m.Value
			}
		} else if u, ok := RateForTPOT(mk(256), RateQuery{Target: tgt, Headroom: 0.85}).(Unanswerable); ok {
			s.refused = u.Reason
		}
		out = append(out, s)
	}
	return out
}

// The decode a mean TPOT target needs on the live bucket never rises as the
// target loosens, never steps by more than 2 replicas between targets 0.01
// ms apart, every target the replicas it names do not meet as priced says
// so (TargetWithinFloorError), and every target no count answers is refused
// as at the floor (TargetNearFloor, TargetBelowFloor), as is every tighter
// one. Swept from 10 to 12 ms, across the floor (11.12 ms at the fewest
// sequences its readings ran, 3.02 a replica), the line's own error under
// it (0.42 ms) and the floor extrapolated to no sequences (10.26 ms). On a
// line read within 0.1 ms the extrapolated floor is read nearly down to
// 10.26 ms, where the decode a target needs grows without bound: there the
// need is checked to never rise as the target loosens, not for its step.
//
// The negative control is the parent, 8fdd01aab: the need went 11, 22 and
// then none between 10.70, 10.69 and 10.68 ms.
func TestTheDecodeATPOTTargetNeedsHasNoCliffAtTheFloor(t *testing.T) {
	for _, c := range []struct {
		name       string
		errSeconds float64
		step       bool
	}{{"the line's own error", 0, true}, {"an error of 0.1 ms", 0.0001, false}} {
		t.Run(c.name, func(t *testing.T) {
			mk := func(n int) Decode {
				d := liveBucketDecode(n)
				if c.errSeconds > 0 {
					d.FloorError = c.errSeconds
				}
				return d
			}
			steps := sweepNeeded(mk, 1000, 1200)
			var bad []string
			for i, s := range steps {
				if s.needed == 0 {
					if s.refused != TargetNearFloor && s.refused != TargetBelowFloor {
						bad = append(bad, fmt.Sprintf("%.2f ms: no count from 1 to 256 answers, refused %q, not as at the floor", s.ms, s.refused))
					}
					if i > 0 && steps[i-1].needed == 0 {
						continue
					}
					for _, l := range steps[:i] {
						if l.needed > 0 {
							bad = append(bad, fmt.Sprintf("%.2f ms is refused, and the tighter %.2f ms needs %d", s.ms, l.ms, l.needed))
							break
						}
					}
					continue
				}
				if s.priced > s.ms/1000*(1+1e-9) && !slices.Contains(s.answer.Flags, TargetWithinFloorError) {
					bad = append(bad, fmt.Sprintf("%.2f ms: %d decode price %.3f ms, over the target, flags %v: reported met", s.ms, s.needed, 1000*s.priced, s.answer.Flags))
				}
				if i == 0 || steps[i-1].needed == 0 {
					continue
				}
				prev := steps[i-1]
				if s.needed > prev.needed {
					bad = append(bad, fmt.Sprintf("%.2f ms needs %d, more than %d at %.2f ms", s.ms, s.needed, prev.needed, prev.ms))
				}
				if c.step && prev.needed-s.needed > 2 {
					bad = append(bad, fmt.Sprintf("%.2f ms needs %d against %d at %.2f ms: a step of %d", s.ms, s.needed, prev.needed, prev.ms, prev.needed-s.needed))
				}
			}
			for i, b := range bad {
				if i == 12 {
					t.Errorf("... and %d more", len(bad)-i)
					break
				}
				t.Error(b)
			}
			for _, s := range steps {
				if int(s.ms*100+0.5)%10 == 0 {
					t.Logf("%.2f ms: needs %d (priced %.3f ms, flags %v), refused %q", s.ms, s.needed, 1000*s.priced, s.answer.Flags, s.refused)
				}
			}
		})
	}
}
