package saturation

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// The floor's trust on a role whose backlog is shrinking
// (SwitchFloorTrustOnShrinkingQueue): a lambda under what the role completes
// is a drop, not a lag, once the queue only falls.

// stepDownP, stepDownMu and stepDownPerReq are run 10's X decode role: a
// replica's capacity, its learned mu, and the residency charge a queued
// request carried (3 506 523 tokens on 3 165 queued at 08:51:00).
const (
	stepDownP      = 32_961.0
	stepDownMu     = 4.6
	stepDownPerReq = 1108.0
)

// stepDownCycle is one cycle of a decode role of five replicas, p0 holding
// queue requests behind a full batch of 32 and completing mu, the other four
// with no queue, each holding a batch of the given size and completing rate; lambda is
// the router's arrival rate. It returns the role's demand after the floor,
// occupancy's figure, and the log lines.
func stepDownCycle(t *testing.T, a *SaturationAnalyzer, lambda float64, queue, running int, rate float64) (got, occupancy float64, lines []string) {
	t.Helper()
	rows := []domain.ReplicaMetrics{{PodName: "p0", VariantName: "v", RequestRate: stepDownMu, RequestRateKnown: true,
		RunningRequests: 32, RunningRequestsKnown: true, AvgServiceTime: 32 / stepDownMu, QueueLength: queue}}
	charge := float64(queue) * stepDownPerReq
	rcs := []capacity.ReplicaCapacity{{VariantName: "v", PodName: "p0", QueueLength: queue,
		LocalQueueDemand: int64(charge), SaturatedThroughput: stepDownMu, SaturatedThroughputSamples: 2}}
	occupancy = stepDownP + float64(int64(charge))
	for i := 1; i < 5; i++ {
		pod := fmt.Sprintf("p%d", i)
		rows = append(rows, domain.ReplicaMetrics{PodName: pod, VariantName: "v", RequestRate: rate, RequestRateKnown: true,
			RunningRequests: running, RunningRequestsKnown: true, AvgServiceTime: float64(running) / rate})
		rcs = append(rcs, capacity.ReplicaCapacity{VariantName: "v", PodName: pod,
			SaturatedThroughput: stepDownMu, SaturatedThroughputSamples: 2})
		occupancy += float64(running) / 32 * stepDownP
	}
	in := makeAnalyzerInput(rows, nil)
	in.ArrivalRate = lambda
	vcs := []domain.VariantCapacity{{VariantName: "v", Role: domain.RoleDecode, ReplicaCount: 5, PerReplicaCapacity: stepDownP}}
	logger := funcr.New(func(_, args string) { lines = append(lines, args) }, funcr.Options{})
	got = a.applyThroughputFloor(in, in.Config.(*config.ScalingPolicy), rcs, vcs, occupancy, nil, nil, 0, false, logger)
	return got, occupancy, lines
}

// stepDown runs the load step: three cycles at 18 req/s with 4 000 queued on
// p0 and every replica busy (the queue standing: 18 arrive, 18 complete),
// then four at 2 req/s, the new arrivals on the four idle replicas and p0
// draining its queue at mu, 69 a cycle. It returns the demand after the step,
// per cycle, in replicas of P, and occupancy's.
func stepDown(t *testing.T, switches map[string]bool) (after, occupancy []float64, lines []string) {
	t.Helper()
	a := NewSaturationAnalyzer(capacity.NewStore())
	require.NoError(t, a.SetSwitchesForReplay(switches))
	clock := time.Date(2026, 11, 27, 8, 50, 0, 0, time.UTC)
	a.now = func() time.Time { return clock }
	for range 3 {
		got, occ, _ := stepDownCycle(t, a, 18, 4000, 23, (18-stepDownMu)/4)
		t.Logf("lambda 18, queue 4000: demand %.2f replicas, occupancy %.2f", got/stepDownP, occ/stepDownP)
		clock = clock.Add(15 * time.Second)
	}
	q := 4000
	for range 4 {
		q -= int(math.Round(stepDownMu * 15))
		got, occ, l := stepDownCycle(t, a, 2, q, 4, 0.5)
		t.Logf("lambda 2, queue %d: demand %.2f replicas, occupancy %.2f", q, got/stepDownP, occ/stepDownP)
		after, occupancy, lines = append(after, got/stepDownP), append(occupancy, occ/stepDownP), append(lines, l...)
		clock = clock.Add(15 * time.Second)
	}
	return after, occupancy, lines
}

// Run 10 of the GPU-sharing experiment, X at P2: the load fell from 18 to
// 2 req/s with a queue pinned on one replica, and the floor's trust read the
// drop as a lag (lambda / completed about 0.3): the queue stayed charged as
// resident KV, 4 456 609 tokens against a supply of 164 485 at 08:51:15. On,
// the shrinking queue says the drop is real: demand is the drain price, at
// most two replicas -- lambda / mu plus the one replica the pinned queue can
// use. Off, as before, the whole queue stands, over 20 times the supply.
func TestFloorTrustOnShrinkingQueue_AStepDownPricesTheDrain(t *testing.T) {
	on, occupancy, lines := stepDown(t, map[string]bool{SwitchFloorTrustOnShrinkingQueue: true})
	for i, got := range on {
		assert.LessOrEqual(t, got, 2.0, "cycle %d after the drop: %.2f replicas of demand", i+1, got)
		assert.Less(t, got, occupancy[i], "cycle %d after the drop: under occupancy", i+1)
	}
	logged := 0
	for _, l := range lines {
		if strings.Contains(l, `"backlogShrank"=true`) && strings.Contains(l, `"floorTrust"=1`) {
			logged++
		}
	}
	assert.Equal(t, len(on), logged, "every cycle after the drop logs throughput-demand-floor with the shrink: %q", lines)

	off, _, offLines := stepDown(t, map[string]bool{SwitchFloorTrustOnShrinkingQueue: false})
	for i, got := range off {
		assert.Greater(t, got, 20*5.0, "off, cycle %d after the drop: the queue charged as resident", i+1)
		assert.InDelta(t, occupancy[i], got, 1e-9, "off, cycle %d: occupancy stands", i+1)
	}
	for _, l := range offLines {
		assert.NotContains(t, l, "backlogShrank", "off, the line is as before the switch")
	}
}

// The step up the trust was built for still does not swap: the two-namespace
// rerun's 0.8 req/s against a full replica of mu 6 with 160 queued, standing
// over five cycles, keeps occupancy's 499 446 with the switch on. A queue
// that stands is not shrinking.
func TestFloorTrustOnShrinkingQueue_AStepUpStillDoesNotSwap(t *testing.T) {
	const mu, resident, charge = 6.0, 260_123.0, 239_323.0
	a := NewSaturationAnalyzer(capacity.NewStore())
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchFloorTrustOnShrinkingQueue: true}))
	clock := time.Date(2026, 10, 23, 11, 20, 9, 0, time.UTC)
	a.now = func() time.Time { return clock }
	for i := range 5 {
		in := makeAnalyzerInput([]domain.ReplicaMetrics{{PodName: "p", VariantName: "v", RequestRate: mu, RequestRateKnown: true}}, nil)
		in.ArrivalRate = 0.8
		rcs := []capacity.ReplicaCapacity{{VariantName: "v", PodName: "p", QueueLength: 160, LocalQueueDemand: int64(charge),
			SaturatedThroughput: mu, SaturatedThroughputSamples: 2}}
		vcs := []domain.VariantCapacity{{VariantName: "v", Role: domain.RoleDecode, ReplicaCount: 1, PerReplicaCapacity: 260_622}}
		got := a.applyThroughputFloor(in, in.Config.(*config.ScalingPolicy), rcs, vcs,
			resident+charge, nil, nil, 0, false, logr.Discard())
		assert.InDelta(t, resident+charge, got, 1, "cycle %d: the occupancy and queue demand stands", i)
		clock = clock.Add(15 * time.Second)
	}
	// And the growing step: demand never falls under its pre-step figure,
	// and is priced at the true arrivals, as with the switch off.
	growingQueueKeepsDemandWith(t, map[string]bool{SwitchQueuePricedAsDrain: true, SwitchFloorTrustOnShrinkingQueue: true}, true)
}

// The case a full trust could under-order: a step UP whose scale-out has just
// landed. Four replicas each complete mu (18.4 req/s in all), the true
// arrivals are 15 req/s, and the router's lambda still lags at 6. The old
// queue on p0 falls by what the role completes over what arrives, 51 a
// cycle, so backlogShrank reads true and the trust goes to 1 from the second
// cycle on. The standing drain price holds the role at what it completes
// plus its signed growth, 18.4 - 3.4 = 15 req/s: never under 15 / mu
// replicas, so the trusted lambda of 6 does not release a replica the
// arrivals need. On whole-node shapes that replica is a node.
//
// The three landed replicas hold half a batch each, so what is resident
// (2.5 replicas of P) is under the arrivals' 3.26: only the standing price
// holds the role there, not its occupancy.
func TestFloorTrustOnShrinkingQueue_AStepUpWithALandedScaleOutHoldsTheArrivals(t *testing.T) {
	const arrivals, lambda, replicas = 15.0, 6.0, 4
	completes := replicas * stepDownMu
	drain := int(math.Round((completes - arrivals) * 15))
	a := NewSaturationAnalyzer(capacity.NewStore())
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchFloorTrustOnShrinkingQueue: true}))
	clock := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return clock }
	q := 2000
	for i := range 6 {
		rows := make([]domain.ReplicaMetrics, 0, replicas)
		rcs := make([]capacity.ReplicaCapacity, 0, replicas)
		occupancy := 0.0
		for p := range replicas {
			pod := fmt.Sprintf("p%d", p)
			queue, running := 0, 16
			if p == 0 {
				queue, running = q, 32
			}
			rows = append(rows, domain.ReplicaMetrics{PodName: pod, VariantName: "v", RequestRate: stepDownMu, RequestRateKnown: true,
				RunningRequests: running, RunningRequestsKnown: true, AvgServiceTime: float64(running) / stepDownMu, QueueLength: queue})
			charge := float64(queue) * stepDownPerReq
			rcs = append(rcs, capacity.ReplicaCapacity{VariantName: "v", PodName: pod, QueueLength: queue,
				LocalQueueDemand: int64(charge), SaturatedThroughput: stepDownMu, SaturatedThroughputSamples: 2})
			occupancy += float64(running)/32*stepDownP + float64(int64(charge))
		}
		in := makeAnalyzerInput(rows, nil)
		in.ArrivalRate = lambda
		vcs := []domain.VariantCapacity{{VariantName: "v", Role: domain.RoleDecode, ReplicaCount: replicas, PerReplicaCapacity: stepDownP}}
		var lines []string
		logger := funcr.New(func(_, args string) { lines = append(lines, args) }, funcr.Options{})
		got := a.applyThroughputFloor(in, in.Config.(*config.ScalingPolicy), rcs, vcs, occupancy, nil, nil, 0, false, logger)
		t.Logf("cycle %d, queue %d: demand %.2f replicas, occupancy %.2f, need %.2f", i+1, q, got/stepDownP,
			occupancy/stepDownP, arrivals/stepDownMu)
		if i > 0 {
			shrank := false
			for _, l := range lines {
				shrank = shrank || (strings.Contains(l, `"backlogShrank"=true`) && strings.Contains(l, `"floorTrust"=1`))
			}
			assert.True(t, shrank, "cycle %d: the shrink is read and lambda trusted in full: %q", i+1, lines)
			assert.GreaterOrEqual(t, got/stepDownP, arrivals/stepDownMu,
				"cycle %d: demand holds the true arrivals, not the lagging lambda", i+1)
		}
		q -= drain
		clock = clock.Add(15 * time.Second)
	}
}

// backlogShrank: a queue that only falls, by more than
// BacklogGrowthMinRequests, is shrinking; a standing queue, its jitter, a
// growing queue and a fall within the band are not.
func TestBacklogShrank(t *testing.T) {
	for _, c := range []struct {
		name     string
		readings []float64
		want     bool
	}{
		{"falling", []float64{4000, 3931, 3862, 3793, 3724}, true},
		{"falling-then-flat", []float64{300, 280, 280, 280, 280}, true},
		{"standing", []float64{160, 160, 160, 160, 160}, false},
		{"jitter", []float64{160, 161, 160, 161, 160}, false},
		{"jitter-wide", []float64{106, 100, 106, 100, 100}, false},
		{"growing", []float64{40, 85, 130, 175, 220}, false},
		{"within-the-band", []float64{160, 160, 159, 159, 158}, false},
		{"one-reading", []float64{4000}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := NewSaturationAnalyzer(capacity.NewStore())
			clock := time.Date(2026, 11, 27, 8, 50, 0, 0, time.UTC)
			a.now = func() time.Time { return clock }
			var got map[string]bool
			for _, b := range c.readings {
				a.noteBacklogGrowth("ns", "m", map[string]float64{domain.RoleDecode: b}, defaultTuning)
				got = a.backlogShrank("ns", "m", defaultTuning)
				clock = clock.Add(15 * time.Second)
			}
			assert.Equal(t, c.want, got[domain.RoleDecode], "%v", c.readings)
		})
	}
}

// shrinkingTrust raises the trust only with a shrinking backlog, a lambda to
// trust and completions on record.
func TestShrinkingTrust(t *testing.T) {
	assert.Equal(t, 1.0, shrinkingTrust(0, true, 2, 6.6))
	assert.Equal(t, 0.25, shrinkingTrust(0.25, false, 2, 6.6), "not shrinking: as read")
	assert.Equal(t, 0.0, shrinkingTrust(0, true, 2, 0), "no completions: no evidence")
	assert.Equal(t, 0.0, shrinkingTrust(0, true, math.NaN(), 6.6))
	assert.Equal(t, 0.0, shrinkingTrust(0, true, math.Inf(1), 6.6))
	assert.Equal(t, 0.0, shrinkingTrust(0, true, 0, 6.6))
}

// It reads nothing without the standing drain price it relies on: with
// SwitchFloorTrustReadsCompletions or SwitchQueuePricedAsDrain off, the step
// down prices as with it off.
func TestFloorTrustOnShrinkingQueue_NeedsTheStandingPrice(t *testing.T) {
	for _, other := range []string{SwitchFloorTrustReadsCompletions, SwitchQueuePricedAsDrain} {
		t.Run(other, func(t *testing.T) {
			on, _, _ := stepDown(t, map[string]bool{SwitchFloorTrustOnShrinkingQueue: true, other: false})
			off, _, _ := stepDown(t, map[string]bool{SwitchFloorTrustOnShrinkingQueue: false, other: false})
			assert.Equal(t, off, on)
		})
	}
}
