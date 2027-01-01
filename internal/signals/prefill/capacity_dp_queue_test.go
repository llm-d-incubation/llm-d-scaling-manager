package prefill

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// What counts as a queue with Cycle.QueueByCapacity, on a pod of one rank
// or many (keyState.queued): the least over the minute of the pod's summed
// capacity wait (domain.ReplicaMetrics.CapacityQueueMin) where it is read,
// not its peak.

// briefWait marks rm as a minute in which one rank held one request waiting
// for capacity for one sample: the capacity peak is 1, and the capacity
// least, read or not, 0.
func briefWait(rm domain.ReplicaMetrics, minKnown bool) domain.ReplicaMetrics {
	rm.QueueLength, rm.QueueLengthKnown = 1, true
	rm.CapacityQueueKnown, rm.CapacityQueueLength = true, 1
	rm.CapacityQueueMinKnown, rm.CapacityQueueMin = minKnown, 0
	return rm
}

// A pod whose capacity waits never lasted the whole minute is not queued, of
// eight ranks or of one: five such minutes at 20k tok/s give no peak under a
// queue, and V_P is refused for want of one. A pod whose capacity least was
// never read (a recording from before the series) and the whole count
// (QueueByCapacity off) keep the peak: five queued minutes, V_P the 20k
// peak, a lower bound.
func TestCapacity_ABriefWaitOnOneRankIsNoQueue(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ranks    int
		minKnown bool
		byCap    bool
		queued   bool
	}{
		{"eight ranks, least read", 8, true, true, false},
		{"eight ranks, least not read", 8, false, true, true},
		{"one rank, least read", 1, true, true, false},
		{"one rank, least not read", 1, false, true, true},
		{"eight ranks, whole count", 8, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cycles := make([]Cycle, 0, 5)
			for i := range 5 {
				rm := queued("p-0", 20000, 1)
				rm.EngineRanks = tc.ranks
				c := cycle(t0.Add(time.Duration(i)*minute), briefWait(rm, tc.minKnown))
				c.QueueByCapacity = tc.byCap
				cycles = append(cycles, c)
			}
			est := run(NewObserver(), cycles...)
			assert.Zero(t, est.VPBusyMinutes, "no queue minimum above zero")
			if !tc.queued {
				assert.Zero(t, est.VPQueuedMinutes)
				assert.Equal(t, NoPrefillCapacity, est.VPRefused, "%+v", est)
				return
			}
			assert.Equal(t, 5, est.VPQueuedMinutes)
			assert.Equal(t, SourcePeakUnderQueue, est.VPSource, "%+v", est)
			assert.Equal(t, 20000.0, est.VP)
			assert.True(t, est.VPLowerBound)
		})
	}
}

// A rank that waited for capacity at every sample is a queue on a pod of
// eight ranks, as before: with the whole count's least above zero too, five
// such minutes are busy minutes, V_P their 24k, a lower bound for the ranks
// that may have idled (DataParallelRanks); without the whole count's least,
// three in a row are a peak under a queue.
func TestCapacity_ARankThatWaitedAllMinuteIsAQueue(t *testing.T) {
	sustained := func() domain.ReplicaMetrics {
		rm := queued("p-0", 24000, 3)
		rm.EngineRanks = 8
		rm.CapacityQueueKnown, rm.CapacityQueueLength = true, 3
		rm.CapacityQueueMinKnown, rm.CapacityQueueMin = true, 1
		return rm
	}
	for _, busy := range []bool{true, false} {
		t.Run(fmt.Sprintf("busy %v", busy), func(t *testing.T) {
			cycles := make([]Cycle, 0, MinBusyMinutes)
			for i := range MinBusyMinutes {
				c := cycle(t0.Add(time.Duration(i)*minute), sustained())
				c.QueueByCapacity = true
				if busy {
					c.QueueMin = map[string]float64{"p-0": 1}
				}
				cycles = append(cycles, c)
			}
			est := run(NewObserver(), cycles...)
			assert.Equal(t, MinBusyMinutes, est.VPQueuedMinutes)
			assert.Equal(t, 24000.0, est.VP)
			assert.True(t, est.VPLowerBound)
			if busy {
				assert.Equal(t, MinBusyMinutes, est.VPBusyMinutes)
				assert.Equal(t, SourceBusyMinutes, est.VPSource, "%+v", est)
				assert.Equal(t, DataParallelRanks, est.VPLowerBoundReason)
				return
			}
			assert.Zero(t, est.VPBusyMinutes)
			assert.Equal(t, SourcePeakUnderQueue, est.VPSource, "%+v", est)
		})
	}
}

// A pod of four ranks run far under capacity, its minutes on the service
// line, then three minutes with a brief capacity wait on one rank. With the
// capacity least read they are not queued, and V_P is the line's, not a
// bound: the pods were never seen at capacity. A rank that waited all of
// those minutes is a queue, and its peak under a queue stands under the line
// (issue llm-d-incubation/llm-d-scaling-manager#449), as does any peak where
// the least was not read.
func TestServiceLine_FillsADataParallelPodWithOnlyBriefWaits(t *testing.T) {
	const ranks = 4
	line := ranks * 2500 / (0.25 + 2500.0/20000)
	tail := func(minKnown bool, least float64) []Cycle {
		out := make([]Cycle, PeakRun)
		for i := range out {
			rm := briefWait(onLine(2500, 0.25, 20000, 0.3, ranks), minKnown)
			rm.CapacityQueueMin = least
			out[i] = cycle(time.Time{}, rm)
			out[i].QueueByCapacity = true
		}
		return out
	}
	withQueueByCapacity := func(cycles []Cycle) []Cycle {
		for i := range cycles {
			cycles[i].QueueByCapacity = true
		}
		return cycles
	}

	est := run(NewObserver(), withQueueByCapacity(lineWithTail(ranks, tail(true, 0)...))...)
	require.Empty(t, est.VPRefused, "%+v", est)
	assert.Zero(t, est.VPQueuedMinutes)
	assert.Equal(t, SourceServiceLine, est.VPSource, "%+v", est)
	assert.InDelta(t, line, est.VP, 1e-6)
	assert.False(t, est.VPLowerBound)

	for _, tc := range []struct {
		name     string
		minKnown bool
		least    float64
	}{
		{"some rank waited at every sample", true, 1},
		{"least not read", false, 0},
	} {
		est := run(NewObserver(), withQueueByCapacity(lineWithTail(ranks, tail(tc.minKnown, tc.least)...))...)
		assert.Equal(t, PeakRun, est.VPQueuedMinutes, tc.name)
		assert.Equal(t, SourcePeakUnderQueue, est.VPSource, "%s: %+v", tc.name, est)
		assert.True(t, est.VPLowerBound, tc.name)
		assert.InDelta(t, line, est.VPLine, 1e-6, "%s: recorded beside it", tc.name)
	}
}

// Where the line is refused, V_P from a pod with only brief waits stays a
// lower bound or is refused, never a point: minutes of one prompt size do
// not tell s0 from the tokens' time (NoPromptSpread), so the served peak of
// a fleet that never queued is V_P, flagged NeverQueued, with
// Cycle.VPServedUnqueued, and V_P is refused without it.
func TestServiceLine_ARefusedLineLeavesABriefWaitPodABound(t *testing.T) {
	for _, servedUnqueued := range []bool{true, false} {
		t.Run(fmt.Sprintf("served unqueued %v", servedUnqueued), func(t *testing.T) {
			cycles := make([]Cycle, 0, 40)
			for i := range 40 {
				rm := briefWait(onLine(2500, 0.25, 20000, 0.3, 4), true)
				c := cycle(t0.Add(time.Duration(i)*minute), rm)
				c.QueueByCapacity, c.VPServiceLine, c.VPServedUnqueued = true, true, servedUnqueued
				cycles = append(cycles, c)
			}
			est := run(NewObserver(), cycles...)
			assert.Equal(t, NoPromptSpread, est.VPLineRefused)
			assert.Zero(t, est.VPQueuedMinutes)
			if !servedUnqueued {
				assert.Equal(t, NoPrefillCapacity, est.VPRefused, "%+v", est)
				return
			}
			assert.Equal(t, SourceServedPeak, est.VPSource, "%+v", est)
			assert.True(t, est.VPLowerBound)
			assert.Equal(t, NeverQueued, est.VPLowerBoundReason)
		})
	}
}
