package whatif

import (
	"math"
	"slices"
	"strings"
	"testing"
)

// A TPOT p90 target inside the histogram bucket the floor's p90 is read
// from is not "not reachable by adding replicas": R_q reads that bucket at
// its upper edge, so the priced floor is an upper bound on the p90 there.
// On the live window a p90 of 12 ms read "not reachable" against a p90
// floor of 12.8-14.1 ms that was the 10-15 ms bucket's edge read through
// R_q. Such a target is refused, no count shown to meet it, flagged
// TPOTPercentileUnresolved, in its own words; one under the bucket's lower
// edge too is still not reachable.
func TestATPOTPercentileInsideTheFloorsBucketIsUnresolved(t *testing.T) {
	ratio := TPOTRatio{Value: 1.25, Lower: 0.9}
	ask := func(seconds float64) Result {
		return RateForTPOT(liveBucketDecode(10), RateQuery{Target: TPOTTarget{Seconds: seconds, Percentile: 0.9, Ratio: ratio}, Headroom: 0.85})
	}
	// The p90 floor is 11.12 ms x 1.25 = 13.9 ms, its edge 13.37 ms; the
	// bucket's lower edge there is 13.37 / 1.25 x 0.9 = 9.63 ms.
	got := ask(0.012)
	u, ok := got.(Unanswerable)
	if !ok || u.Reason != TargetBelowFloor || !slices.Contains(u.Flags, TPOTPercentileUnresolvedFlag) {
		t.Fatalf("p90 12 ms inside the floor's bucket: %+v, want TargetBelowFloor flagged TPOTPercentileUnresolved", got)
	}
	if strings.Contains(u.Detail, TPOTFloorUnreachable) || !strings.Contains(u.Detail, TPOTPercentileUnresolved) {
		t.Errorf("p90 12 ms inside the floor's bucket reads %q, want the unresolved words, not %q", u.Detail, TPOTFloorUnreachable)
	}
	if !strings.Contains(u.Detail, "between 10.01 and 13.9 ms") {
		t.Errorf("the words name the bucket's span at the floor: %q", u.Detail)
	}
	under := ask(0.009)
	if v, ok := under.(Unanswerable); !ok || v.Reason != TargetBelowFloor || slices.Contains(v.Flags, TPOTPercentileUnresolvedFlag) ||
		!strings.Contains(v.Detail, TPOTFloorUnreachable) {
		t.Errorf("p90 9 ms, under the bucket's lower edge too: %+v, want not reachable", under)
	}
	// The mean has no bucket: a mean target under the floor's edge stays
	// not reachable.
	mean := RateForTPOT(liveBucketDecode(10), RateQuery{Target: TPOTTarget{Seconds: 0.0105}, Headroom: 0.85})
	if v, ok := mean.(Unanswerable); !ok || slices.Contains(v.Flags, TPOTPercentileUnresolvedFlag) {
		t.Errorf("a mean 10.5 ms target: %+v, want no unresolved flag", mean)
	}
}

// TPOTRatioFromWindows carries the q bucket's lower edge over the mean, the
// least R_q the histogram allows, beside R_q read at its upper edge.
func TestTPOTRatioCarriesTheBucketsLowerEdge(t *testing.T) {
	// 100 requests, mean 11 ms: 80 in (5, 10] ms, 20 in (10, 15] ms, so
	// the p90 is in the (10, 15] bucket.
	w := TPOTWindow{Buckets: []HistogramBucket{{UpperEdge: 0.005, Count: 0}, {UpperEdge: 0.010, Count: 80}, {UpperEdge: 0.015, Count: 100},
		{UpperEdge: math.Inf(1), Count: 100}}, Sum: 1.1, Count: 100, SumMeasured: true}
	r, _, u := TPOTRatioFromWindows([]TPOTWindow{w}, 0.9)
	if u != nil {
		t.Fatalf("refused: %v", u)
	}
	if want := 0.010 / 0.011; math.Abs(r.Lower-want) > 1e-9 || !(r.Lower < r.Value) {
		t.Errorf("Lower %v, want %v under R_q %v", r.Lower, want, r.Value)
	}
}
