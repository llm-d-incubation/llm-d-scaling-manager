package saturation

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// holdRouter is a router TTFT histogram whose p90 interpolates to 2.8 s: half
// the requests under 2 s, all of them under 3 s.
func holdRouter() *domain.RouterLatency {
	return &domain.RouterLatency{WindowSeconds: 60, TTFTBuckets: []domain.LatencyBucket{
		{UpperBound: 1, Rate: 0}, {UpperBound: 2, Rate: 50}, {UpperBound: 3, Rate: 100}, {UpperBound: math.Inf(1), Rate: 100}}}
}

func holdPolicy(target time.Duration) func(*config.ScalingPolicy) {
	return func(p *config.ScalingPolicy) {
		p.SLO = &config.SLOPolicy{TTFT: &config.SLOObjective{Target: config.SLODuration{Duration: target}, Percentile: 90}}
	}
}

// prefillHeldReplicas runs five prefill replicas at 0.8 r/s each, 0.25 s in
// the engine (a busy share of 0.2), for 13 cycles under the router and the
// policy given, and returns the prefill demand in replicas of its own
// capacity at the scale-down boundary: the count the release test keeps.
func prefillHeldReplicas(t *testing.T, router *domain.RouterLatency, policy func(*config.ScalingPolicy)) float64 {
	t.Helper()
	res := prefillHoldResult(t, router, policy)
	for _, vc := range res.VariantCapacities {
		if vc.VariantName == "p" && vc.PerReplicaCapacity > 0 {
			return res.RoleDemand[domain.RolePrefill] / vc.PerReplicaCapacity / 0.7
		}
	}
	t.Fatal("no prefill variant capacity in the result")
	return 0
}

// prefillHoldResult is the last of prefillHeldReplicas' 13 cycles' results.
func prefillHoldResult(t *testing.T, router *domain.RouterLatency, policy func(*config.ScalingPolicy)) *domain.AnalyzerResult {
	t.Helper()
	r := rand.New(rand.NewPCG(1, 2))
	rig := newPropRig()
	rig.policy = policy
	rig.input = func(in *domain.AnalyzerInput) { in.RouterLatency = router }
	var res *domain.AnalyzerResult
	for range 13 {
		var err error
		if res, err = rig.analyze(belowTheKneeCycle(r, 5, 4, 0.25), belowTheKneeStates(5), 4, propCycle); err != nil {
			t.Fatal(err)
		}
	}
	return res
}

// The throughput floor alone prices this fleet at about one replica (4 r/s
// over a busy-share rate of 4 r/s each), and the composite would release it
// to two. At two the same arrivals put each replica at a busy share of 0.5,
// and the measured p90 TTFT of 2.8 s grows by 2.30 x 0.25 s x 0.6 to 3.15 s,
// over a 3 s target; at three it reads 2.92 s. So the role is held at three:
// its demand is above two replicas at the scale-down boundary and at most
// three.
func TestPrefillIsNotReleasedBelowTheMeasuredTTFT(t *testing.T) {
	got := prefillHeldReplicas(t, holdRouter(), holdPolicy(3*time.Second))
	if !(got > 2 && got <= 3) {
		t.Errorf("prefill demand holds %.2f replicas at the scale-down boundary, want above 2 and at most 3", got)
	}
}

// The result says the TTFT hold set prefill's count, and at what count
// (AnalyzerResult.RoleTTFTHold): the demand alone reads as load, and the
// panel named saturation as what sized prefill on every cycle the TTFT
// target moved it. Where nothing is held, it says nothing.
func TestPrefillTTFTHoldIsNamedInTheResult(t *testing.T) {
	held := prefillHoldResult(t, holdRouter(), holdPolicy(3*time.Second))
	if got := held.RoleTTFTHold[domain.RolePrefill]; got != 3 {
		t.Errorf("RoleTTFTHold = %v, want prefill held at 3", held.RoleTTFTHold)
	}
	if free := prefillHoldResult(t, holdRouter(), nil); free.RoleTTFTHold != nil {
		t.Errorf("RoleTTFTHold = %v with no TTFT objective, want nil", free.RoleTTFTHold)
	}
}

// Without a TTFT objective, or without the router's histogram, nothing is
// held: the floor's own figure stands.
func TestPrefillTTFTHoldNeedsAnObjectiveAndAMeasurement(t *testing.T) {
	for name, c := range map[string]struct {
		router *domain.RouterLatency
		policy func(*config.ScalingPolicy)
	}{
		"no objective": {holdRouter(), nil},
		"no router":    {nil, holdPolicy(3 * time.Second)},
	} {
		if got := prefillHeldReplicas(t, c.router, c.policy); got > 2 {
			t.Errorf("%s: prefill demand holds %.2f replicas at the scale-down boundary, want the floor's, at most 2", name, got)
		}
	}
}

// A measured TTFT already over the target releases nothing: the role is held
// at the five it runs.
func TestPrefillTTFTHoldKeepsTheFleetWhileMissing(t *testing.T) {
	got := prefillHeldReplicas(t, holdRouter(), holdPolicy(2500*time.Millisecond))
	if !(got > 4 && got <= 5) {
		t.Errorf("prefill demand holds %.2f replicas at the scale-down boundary, want above 4 and at most 5", got)
	}
}

func TestBucketQuantile(t *testing.T) {
	for _, c := range []struct {
		q    float64
		want float64
		ok   bool
	}{{0.9, 2.8, true}, {0.5, 2, true}, {0.25, 1.5, true}} {
		got, ok := bucketQuantile(holdRouter().TTFTBuckets, c.q)
		if ok != c.ok || math.Abs(got-c.want) > 1e-9 {
			t.Errorf("q %g: %g, %v; want %g, %v", c.q, got, ok, c.want, c.ok)
		}
	}
	tail := []domain.LatencyBucket{{UpperBound: 1, Rate: 10}, {UpperBound: math.Inf(1), Rate: 100}}
	if _, ok := bucketQuantile(tail, 0.9); ok {
		t.Error("a quantile in the +Inf bucket read as a figure")
	}
	if _, ok := bucketQuantile(tail[:1], 0.5); ok {
		t.Error("a histogram with no +Inf bucket read as a figure")
	}
}

// holdRouterAt is holdRouter with its p90 at 2 s plus (90 - below) / (100 -
// below) of the next second: below = 50 reads 2.8 s, below = 75 reads 2.6 s.
func holdRouterAt(below float64) *domain.RouterLatency {
	return &domain.RouterLatency{WindowSeconds: 60, TTFTBuckets: []domain.LatencyBucket{
		{UpperBound: 1, Rate: 0}, {UpperBound: 2, Rate: below}, {UpperBound: 3, Rate: 100}, {UpperBound: math.Inf(1), Rate: 100}}}
}

// A measured TTFT that moves by its noise does not move the hold. At a 3 s
// target the fleet of prefillHeldReplicas reads T(2) = 3.15 s at a p90 of
// 2.8 s and 2.95 s at 2.6 s: without the band the hold went 3, 2, 3, 2 on
// alternate cycles, a count priced 2 % inside the target. Held at 3, 2 must
// clear the policy's margin (0.70 / 0.85 of 3 s, 2.47 s), which neither
// reading does, so it stays at 3.
func TestPrefillTTFTHold_NoiseAtTheTargetDoesNotMoveIt(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	rig := newPropRig()
	rig.policy = holdPolicy(3 * time.Second)
	cycle := 0
	rig.input = func(in *domain.AnalyzerInput) {
		in.RouterLatency = holdRouterAt(50)
		if cycle%2 == 1 {
			in.RouterLatency = holdRouterAt(75)
		}
	}
	var held []int
	for ; cycle < 12; cycle++ {
		res, err := rig.analyze(belowTheKneeCycle(r, 5, 4, 0.25), belowTheKneeStates(5), 4, propCycle)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, res.RoleTTFTHold[domain.RolePrefill])
	}
	for i, n := range held {
		if n != 3 {
			t.Fatalf("cycle %d: the hold is %d, want 3 on every cycle; by cycle %v", i, n, held)
		}
	}
}

// The band holds a count, not a floor: a measured TTFT that falls far enough
// lets the hold go lower, and one that misses the target raises it at once.
func TestPrefillTTFTHold_TheBandLetsARealMoveThrough(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	rig := newPropRig()
	rig.policy = holdPolicy(3 * time.Second)
	router := holdRouterAt(50)
	rig.input = func(in *domain.AnalyzerInput) { in.RouterLatency = router }
	at := func() int {
		t.Helper()
		res, err := rig.analyze(belowTheKneeCycle(r, 5, 4, 0.25), belowTheKneeStates(5), 4, propCycle)
		if err != nil {
			t.Fatal(err)
		}
		return res.RoleTTFTHold[domain.RolePrefill]
	}
	if n := at(); n != 3 {
		t.Fatalf("at a p90 of 2.8 s the hold is %d, want 3", n)
	}
	// A p90 of 1.9 s: T(2) = 2.25 s, under 2.47 s.
	router = &domain.RouterLatency{WindowSeconds: 60, TTFTBuckets: []domain.LatencyBucket{
		{UpperBound: 1, Rate: 0}, {UpperBound: 2, Rate: 100}, {UpperBound: math.Inf(1), Rate: 100}}}
	if n := at(); n != 2 {
		t.Errorf("at a p90 of 1.9 s the hold is %d, want 2", n)
	}
	// Back at 2.8 s, T(2) = 3.15 s misses the target: held at 3 again.
	router = holdRouterAt(50)
	if n := at(); n != 3 {
		t.Errorf("back at a p90 of 2.8 s the hold is %d, want 3", n)
	}
}

// A mean objective is held at the router's mean TTFT, its histogram's sum
// over its count (1.8 s here), with k = 1: at two replicas the busy share of
// 0.5 adds 0.25 s x 0.6 to 1.95 s, over a 1.9 s mean target; at three it
// reads 1.85 s. So the role is held at three. Read at the default p90 (2.8 s,
// over the target) it would be held at the five it runs.
func TestPrefillTTFTHold_AMeanObjectiveIsHeldAtTheMean(t *testing.T) {
	router := holdRouter()
	router.TTFTSumRate, router.TTFTCountRate = 180, 100
	mean := func(p *config.ScalingPolicy) {
		p.SLO = &config.SLOPolicy{TTFT: &config.SLOObjective{Target: config.SLODuration{Duration: 1900 * time.Millisecond}, Mean: true}}
	}
	got := prefillHeldReplicas(t, router, mean)
	if !(got > 2 && got <= 3) {
		t.Errorf("prefill demand holds %.2f replicas at the scale-down boundary, want above 2 and at most 3", got)
	}
	if held := prefillHoldResult(t, router, mean).RoleTTFTHold[domain.RolePrefill]; held != 3 {
		t.Errorf("RoleTTFTHold prefill = %d, want 3", held)
	}
	router.TTFTSumRate, router.TTFTCountRate = 0, 0
	if got := prefillHeldReplicas(t, router, mean); got > 2 {
		t.Errorf("no router mean: prefill demand holds %.2f replicas, want the floor's, at most 2", got)
	}
}
