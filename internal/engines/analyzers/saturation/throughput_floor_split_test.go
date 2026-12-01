package saturation

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// The claim a share split reads for a growing queue
// (SwitchShareSplitCappedBacklog): the drain price, each engine queue capped
// at what its replica drains, not the floor's whole queue.

// pinnedP, pinnedMu and pinnedPerReq are run 10's X (arm 3, phase 3): a
// replica's capacity, mu, and the residency charge a queued request carried.
// pinnedLambda is its arrival rate there, about 3 replicas' worth.
const (
	pinnedP      = 32_961.0
	pinnedMu     = 4.52
	pinnedPerReq = 1108.0
	pinnedLambda = 13.7
)

// pinnedQueueCycle is one cycle of an aggregated model of two replicas, both at a
// full batch of 32 completing mu, with queue requests waiting on p0 alone. It
// returns the model's demand after the floor, the cut the split claim makes
// (nil with the switch off) and the log lines.
func pinnedQueueCycle(t *testing.T, a *SaturationAnalyzer, queue int) (got float64, cut map[string]float64, lines []string) {
	t.Helper()
	rows := make([]domain.ReplicaMetrics, 0, 2)
	rcs := make([]capacity.ReplicaCapacity, 0, 2)
	occupancy := 0.0
	for i := range 2 {
		pod, q := fmt.Sprintf("p%d", i), 0
		if i == 0 {
			q = queue
		}
		charge := float64(q) * pinnedPerReq
		rows = append(rows, domain.ReplicaMetrics{PodName: pod, VariantName: "v", RequestRate: pinnedMu, RequestRateKnown: true,
			RunningRequests: 32, RunningRequestsKnown: true, AvgServiceTime: 32 / pinnedMu, QueueLength: q})
		rcs = append(rcs, capacity.ReplicaCapacity{VariantName: "v", PodName: pod, QueueLength: q,
			LocalQueueDemand: int64(charge), SaturatedThroughput: pinnedMu, SaturatedThroughputSamples: 2})
		occupancy += pinnedP + float64(int64(charge))
	}
	in := makeAnalyzerInput(rows, nil)
	in.ArrivalRate = pinnedLambda
	vcs := []domain.VariantCapacity{{VariantName: "v", ReplicaCount: 2, PerReplicaCapacity: pinnedP}}
	logger := funcr.New(func(_, args string) { lines = append(lines, args) }, funcr.Options{})
	got, cut = a.applyThroughputFloorSplit(in, in.Config.(*config.ScalingPolicy), rcs, vcs, occupancy, nil, nil, 0, false, logger)
	return got, cut, lines
}

// pinnedQueueRun grows p0's queue by 80 requests a cycle of 15 s (5.3 a second,
// run 10's rate: 98 to 3 138 over ten minutes) from 98, and returns per cycle
// the demand and the split claim (the demand less the cut), in replicas of P.
func pinnedQueueRun(t *testing.T, switches map[string]bool, cycles int) (demand, split []float64, lines []string) {
	t.Helper()
	a := NewSaturationAnalyzer(capacity.NewStore())
	require.NoError(t, a.SetSwitchesForReplay(switches))
	clock := time.Date(2026, 11, 27, 10, 45, 39, 0, time.UTC)
	a.now = func() time.Time { return clock }
	q := 98
	for i := range cycles {
		got, cut, l := pinnedQueueCycle(t, a, q)
		c := cut[domain.RoleBoth]
		t.Logf("cycle %d, queue %d: demand %.2f replicas, split claim %.2f", i, q, got/pinnedP, (got-c)/pinnedP)
		demand, split, lines = append(demand, got/pinnedP), append(split, (got-c)/pinnedP), append(lines, l...)
		q += 80
		clock = clock.Add(15 * time.Second)
	}
	return demand, split, lines
}

// Run 10, arm 3, phase 3: X's queue grew on one pod, and the floor charged it
// whole. Its demand climbed with the queue (3.3 to 15.2 replicas there) while
// the drain price, each queue capped at what its replica drains in the
// horizon, stayed near 4.1. On, the split claim is that drain price: lambda /
// mu plus the replica the pinned queue can use and the queue's growth, and it
// does not climb with the queue. The demand itself does not move.
func TestShareSplitCappedBacklog_AGrowingPinnedQueueIsCapped(t *testing.T) {
	const cycles = 40 // ten minutes: 98 to 3 218 queued
	on, split, lines := pinnedQueueRun(t, map[string]bool{SwitchShareSplitCappedBacklog: true}, cycles)
	off, offSplit, offLines := pinnedQueueRun(t, map[string]bool{SwitchShareSplitCappedBacklog: false}, cycles)
	assert.Equal(t, off, on, "the demand is the same with the switch on and off")
	assert.Equal(t, off, offSplit, "off, no cut: the claim is the demand")

	for i := range cycles {
		if i < 3 {
			continue // the queue has not yet outrun what p0 drains in the horizon
		}
		// The arrivals need 3.03 replicas, the queue's growth 1.18 more, and
		// the pinned pod drains one: 5.2 at most.
		assert.LessOrEqual(t, split[i], (pinnedLambda+80.0/15)/pinnedMu+1, "cycle %d: the split claim is the drain price", i)
		assert.GreaterOrEqual(t, split[i], pinnedLambda/pinnedMu, "cycle %d: never under the arrivals", i)
		assert.GreaterOrEqual(t, split[i], 2.0, "cycle %d: never under the resident KV", i)
	}
	assert.Greater(t, on[cycles-1], 3*split[cycles-1], "the floor's demand climbs with the queue, far past the claim")
	assert.InDelta(t, split[cycles-1], split[cycles/2], 0.5, "the claim does not climb with the queue")

	logged := 0
	for _, l := range lines {
		if strings.Contains(l, `"backlogGrew"=true`) && strings.Contains(l, `"shareSplitDemand"=`) {
			logged++
		}
	}
	assert.Positive(t, logged, "the floor line logs the split claim while the queue grows")
	for _, l := range offLines {
		assert.NotContains(t, l, "shareSplitDemand", "off, the line is as before the switch")
	}
}

// A queue that does not grow publishes no claim: the floor already caps each
// engine queue at what its replica drains (backlogFor), so there is nothing
// to cut.
func TestShareSplitCappedBacklog_AStandingQueueHasNoClaim(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchShareSplitCappedBacklog: true}))
	clock := time.Date(2026, 11, 27, 10, 45, 39, 0, time.UTC)
	a.now = func() time.Time { return clock }
	for i := range 6 {
		_, cut, _ := pinnedQueueCycle(t, a, 2_000)
		assert.Nil(t, cut, "cycle %d: a standing queue has no split claim", i)
		clock = clock.Add(15 * time.Second)
	}
}

// splitCut cuts only a growing queue the growing region priced, to a finite
// positive price under the demand.
func TestSplitCut(t *testing.T) {
	growing := drainPriced{region: drainGrowing, capped: 4}
	c, ok := splitCut(true, true, growing, 15)
	assert.True(t, ok)
	assert.Equal(t, 11.0, c)
	for name, tc := range map[string]struct {
		on, grew bool
		dp       drainPriced
		want     float64
	}{
		"switch off":             {false, true, growing, 15},
		"not growing":            {true, false, growing, 15},
		"standing region":        {true, true, drainPriced{region: drainStanding, capped: 4}, 15},
		"haircut held":           {true, true, drainPriced{region: drainHaircutHeld, capped: 4}, 15},
		"no price":               {true, true, drainPriced{region: drainGrowing}, 15},
		"price at the demand":    {true, true, growing, 4},
		"price over the demand":  {true, true, growing, 3},
		"demand not a number":    {true, true, growing, math.NaN()},
		"price not a number":     {true, true, drainPriced{region: drainGrowing, capped: math.NaN()}, 15},
		"demand not positive":    {true, true, growing, 0},
		"price negative, demand": {true, true, drainPriced{region: drainGrowing, capped: -1}, 15},
	} {
		_, ok := splitCut(tc.on, tc.grew, tc.dp, tc.want)
		assert.False(t, ok, name)
	}
}

// roleSplitDemand takes the cut off each role's final demand, so a raise after
// the floor (a hot rank's keep) stays in the claim; it leaves out a held role
// and a role with no demand, and keys an aggregated model by RoleBoth on its
// total.
func TestRoleSplitDemand(t *testing.T) {
	assert.Nil(t, roleSplitDemand(nil, nil, nil, 10))
	assert.Equal(t, map[string]float64{domain.RoleBoth: 4},
		roleSplitDemand(map[string]float64{domain.RoleBoth: 11}, nil, nil, 15), "aggregated: the total less the cut")
	assert.Nil(t, roleSplitDemand(map[string]float64{domain.RoleDecode: 11}, nil, nil, 15), "aggregated: no other role")
	got := roleSplitDemand(map[string]float64{domain.RoleDecode: 11, domain.RolePrefill: 2},
		map[string]float64{domain.RolePrefill: 1}, map[string]float64{domain.RoleDecode: 17, domain.RolePrefill: 5}, 22)
	assert.Equal(t, map[string]float64{domain.RoleDecode: 6}, got, "decode keeps the raise after the floor; held prefill has none")
	assert.Equal(t, map[string]float64{domain.RoleDecode: 0},
		roleSplitDemand(map[string]float64{domain.RoleDecode: 20}, nil, map[string]float64{domain.RoleDecode: 17}, 17), "never negative")
	assert.Nil(t, roleSplitDemand(map[string]float64{domain.RoleDecode: 1}, nil, map[string]float64{domain.RolePrefill: 3}, 3),
		"a role with no demand has none")
}

// Through Analyze, on the uneven-routing fleet (three replicas of mu about 1
// at 3 req/s): one replica's queue grows 30 a cycle while the others hold
// none. On, the result publishes the split claim for the aggregated model
// (RoleSplitDemand, keyed by RoleBoth) once the queue outruns what that
// replica drains, under the model's demand; off, it publishes none. The
// demand and the variants are the same either way.
func TestShareSplitCappedBacklog_ThroughAnalyze(t *testing.T) {
	run := func(on bool) []*domain.AnalyzerResult {
		a, clock := unevenSeed(t)
		require.NoError(t, a.SetSwitchesForReplay(map[string]bool{SwitchShareSplitCappedBacklog: on}))
		states := []domain.VariantReplicaState{{VariantName: "agg-v", AcceleratorName: "H200", CurrentReplicas: 3, GPUsPerReplica: 1}}
		var out []*domain.AnalyzerResult
		for i := 1; i <= 20; i++ {
			rows := []domain.ReplicaMetrics{imbRow("r0", "agg-v", 0.95, 30*i, 1000, 1000, 1),
				imbRow("r1", "agg-v", 0.95, 0, 1000, 1000, 1), imbRow("r2", "agg-v", 0.95, 0, 1000, 1000, 1)}
			in := makeAnalyzerInput(rows, states)
			in.ArrivalRate = 3
			r, err := a.Analyze(context.Background(), in)
			require.NoError(t, err)
			out = append(out, r)
			*clock = clock.Add(15 * time.Second)
		}
		return out
	}
	on, off := run(true), run(false)
	for i := range on {
		assert.Equal(t, off[i].TotalDemand, on[i].TotalDemand, "cycle %d: the demand does not move", i)
		assert.Equal(t, off[i].VariantCapacities, on[i].VariantCapacities, "cycle %d: nor the variants", i)
		assert.Nil(t, off[i].RoleSplitDemand, "cycle %d: off, no split claim", i)
	}
	last := on[len(on)-1]
	p := imbVariant(t, last, "agg-v").PerReplicaCapacity
	split, ok := last.RoleSplitDemand[domain.RoleBoth]
	require.True(t, ok, "the last cycle publishes a split claim: %v", last.RoleSplitDemand)
	t.Logf("queue 600 on r0: demand %.2f replicas of P, split claim %.2f", last.TotalDemand/p, split/p)
	assert.Less(t, split, 0.6*last.TotalDemand, "the claim is well under the demand that charged the whole queue")
	assert.GreaterOrEqual(t, split/p, 3.0, "never under the arrivals")
}
