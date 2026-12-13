package whatif

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
)

// liveBucketSized is the rate the day plan sized the live bucket of
// liveBucketDecode at.
const liveBucketSized = 6.628068294985682

// floorSweepStep is one target of a sweep: the fewest decode replicas whose
// rate at it reaches the sized rate, the answer there, and the mean TPOT
// those replicas price at the sized rate; or, where no count from 1 to 256
// answers, the refusal at 256 replicas.
type floorSweepStep struct {
	ms      float64
	needed  int
	answer  Answer
	priced  float64
	refused Unanswerable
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
			s.priced = forwardMeanTPOT(mk(s.needed))
		} else if u, ok := RateForTPOT(mk(256), RateQuery{Target: tgt, Headroom: 0.85}).(Unanswerable); ok {
			s.refused = u
		}
		out = append(out, s)
	}
	return out
}

// forwardMeanTPOT is the mean TPOT d prices at liveBucketSized
// (SLOAtReplicas), +Inf where it prices none: the forward read.
func forwardMeanTPOT(d Decode) float64 {
	if m, ok := SLOAtReplicas(d, ReplicasQuery{Rate: liveBucketSized}).MeanTPOT.(Answer); ok {
		return m.Value
	}
	return math.Inf(1)
}

// The decode a mean TPOT target needs on the live bucket is a count the
// planner's own forward read (SLOAtReplicas, at the sized rate) agrees
// with: it prices the target or under, or it prices the measured floor and
// the answer says so (TargetWithinFloorError); and no smaller count prices
// as low. The need never rises as the target loosens, and a target no
// count answers is refused as at the floor, as is every tighter one; under
// the measured floor by more than the error, in plain words
// (TPOTFloorUnreachable).
// Swept from 10 to 12 ms across the floor (11.12 ms at the fewest
// sequences its readings ran, 3.02 a replica) and the line's own error
// under it (0.42 ms; and 0.1 ms, as if the line read tighter).
//
// The negative control is the parent, 22d7b7658: at 11 ms the bucket
// needed 14 decode, which the forward read priced at 11.12 ms as it priced
// 12 and 13.
func TestTheDecodeATPOTTargetNeedsIsACountTheForwardReadPricesAtIt(t *testing.T) {
	mean := TPOTTarget{Seconds: 0.011}
	r, _, u := mean.ratio()
	if u != nil {
		t.Fatalf("the mean's ratio: %v", *u)
	}
	for _, c := range []struct {
		name       string
		errSeconds float64
	}{{"the line's own error", 0}, {"an error of 0.1 ms", 0.0001}} {
		t.Run(c.name, func(t *testing.T) {
			mk := func(n int) Decode {
				d := liveBucketDecode(n)
				if c.errSeconds > 0 {
					d.FloorError = c.errSeconds
				}
				return d
			}
			floor, edge, ok := mk(1).floorWindow(r)
			if !ok {
				t.Fatal("premise: the live bucket's floor is measured")
			}
			steps := sweepNeeded(mk, 1000, 1200)
			var bad []string
			for i, s := range steps {
				if s.needed == 0 {
					if s.refused.Reason != TargetNearFloor && s.refused.Reason != TargetBelowFloor {
						bad = append(bad, fmt.Sprintf("%.2f ms: no count from 1 to 256 answers, refused %q, not as at the floor", s.ms, s.refused.Reason))
					}
					if s.ms/1000 < edge && !strings.Contains(s.refused.Detail, TPOTFloorUnreachable) {
						bad = append(bad, fmt.Sprintf("%.2f ms: under the measured floor %.3f ms by more than the error, refused as %q, not in its words", s.ms, 1000*floor, s.refused.Detail))
					}
					for _, l := range steps[:i] {
						if l.needed > 0 {
							bad = append(bad, fmt.Sprintf("%.2f ms is refused, and the tighter %.2f ms needs %d", s.ms, l.ms, l.needed))
							break
						}
					}
					continue
				}
				target := s.ms / 1000
				atFloor := slices.Contains(s.answer.Flags, TargetWithinFloorError) && s.priced <= floor*(1+1e-9)
				if s.priced > target*(1+1e-9) && !atFloor {
					bad = append(bad, fmt.Sprintf("%.2f ms: %d decode price %.3f ms, over the target and not flagged at the %.3f ms floor (flags %v)",
						s.ms, s.needed, 1000*s.priced, 1000*floor, s.answer.Flags))
				}
				for m := 1; m < s.needed; m++ {
					if fm := forwardMeanTPOT(mk(m)); fm <= s.priced*(1+1e-9) {
						bad = append(bad, fmt.Sprintf("%.2f ms needs %d, priced %.3f ms, and %d price %.3f ms: no better than a smaller count",
							s.ms, s.needed, 1000*s.priced, m, 1000*fm))
						break
					}
				}
				if i > 0 && steps[i-1].needed > 0 && s.needed > steps[i-1].needed {
					bad = append(bad, fmt.Sprintf("%.2f ms needs %d, more than %d at %.2f ms", s.ms, s.needed, steps[i-1].needed, steps[i-1].ms))
				}
			}
			for _, b := range bad {
				t.Error(b)
			}
			for _, s := range steps {
				if int(s.ms*100+0.5)%10 == 0 {
					t.Logf("%.2f ms: needs %d (priced %.3f ms, flags %v), refused %q %s", s.ms, s.needed, 1000*s.priced, s.answer.Flags, s.refused.Reason, s.refused.Detail)
				}
			}
		})
	}
}
