package prefill

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// How V_P reads a minute whose capacity least went unread
// (keyState.queued): no evidence about the queue while the key reads the
// least, the peak only where it has not read it within LeastHorizon, and
// no evidence whatever the horizon where the least's query failed.

// least is a row of pod computing rate tokens/s with Cycle.QueueByCapacity's
// series read: the capacity peak peak, and the capacity least as how says.
func least(pod string, rate float64, peak int, how leastReading, value float64) domain.ReplicaMetrics {
	rm := queued(pod, rate, peak)
	rm.CapacityQueueKnown, rm.CapacityQueueLength = true, peak
	switch how {
	case leastRead:
		rm.CapacityQueueMinKnown, rm.CapacityQueueMin = true, value
	case leastFailed:
		rm.CapacityQueueMinFailed = true
	}
	return rm
}

// byCapacity is a cycle at t of rows, with Cycle.QueueByCapacity.
func byCapacity(t time.Time, rows ...domain.ReplicaMetrics) Cycle {
	c := cycle(t, rows...)
	c.QueueByCapacity = true
	return c
}

// A pod in a sustained queue whose least went unread for one minute in the
// middle keeps its run: the minute is skipped, neither queued nor a break,
// so the three read minutes around it (within MaxRunGap) are a peak under a
// queue. The missed minute's peak read zero, so the peak would have broken
// the run.
func TestCapacity_AMissedLeastInsideAQueueKeepsTheRun(t *testing.T) {
	cycles := []Cycle{
		byCapacity(t0, least("p-0", 24000, 3, leastRead, 1)),
		byCapacity(t0.Add(minute), least("p-0", 24000, 3, leastRead, 1)),
		byCapacity(t0.Add(2*minute), least("p-0", 24000, 0, leastMissing, 0)),
		byCapacity(t0.Add(3*minute), least("p-0", 24000, 3, leastRead, 1)),
	}
	est := run(NewObserver(), cycles...)
	assert.Equal(t, PeakRun, est.VPQueuedMinutes)
	assert.Equal(t, PeakRun, est.VPLongestQueuedRun)
	assert.Equal(t, 1, est.VPQueueUnknownMinutes)
	assert.Equal(t, SourcePeakUnderQueue, est.VPSource, "%+v", est)
	assert.Equal(t, 24000.0, est.VP)
}

// A pod run far under capacity, its least read at zero, then minutes whose
// least went unread with a brief wait at the peak: those minutes are no
// evidence, not queued as the peak would read them, so V_P is refused for
// want of a queue, as it is on the read minutes alone.
func TestCapacity_AMissedLeastOnAnIdlePodAddsNoQueue(t *testing.T) {
	var cycles []Cycle
	for i := range 3 {
		cycles = append(cycles, byCapacity(t0.Add(time.Duration(i)*minute), least("p-0", 20000, 1, leastRead, 0)))
	}
	for i := 3; i < 8; i++ {
		cycles = append(cycles, byCapacity(t0.Add(time.Duration(i)*minute), least("p-0", 20000, 1, leastMissing, 0)))
	}
	est := run(NewObserver(), cycles...)
	assert.Zero(t, est.VPQueuedMinutes)
	assert.Equal(t, 5, est.VPQueueUnknownMinutes)
	assert.Equal(t, NoPrefillCapacity, est.VPRefused, "%+v", est)
}

// One pod whose least went unread while its sibling read it is no evidence,
// never the peak: across the board is the key's, not the pod's.
func TestCapacity_OnePodMissingTheLeastIsNoEvidence(t *testing.T) {
	cycles := make([]Cycle, 0, 5)
	for i := range 5 {
		cycles = append(cycles, byCapacity(t0.Add(time.Duration(i)*minute),
			least("p-0", 20000, 0, leastRead, 0), least("p-1", 20000, 1, leastMissing, 0)))
	}
	est := run(NewObserver(), cycles...)
	assert.Zero(t, est.VPQueuedMinutes)
	assert.Equal(t, 5, est.VPQueueUnknownMinutes)
}

// The router's hold is a queue whatever the engines read, a missed least
// included.
func TestCapacity_TheRouterHoldQueuesAMissedLeast(t *testing.T) {
	cycles := make([]Cycle, 0, PeakRun+1)
	for i := range PeakRun + 1 {
		c := byCapacity(t0.Add(time.Duration(i)*minute), least("p-0", 20000, 0, leastRead, 0))
		if i > 0 {
			c = byCapacity(t0.Add(time.Duration(i)*minute), least("p-0", 21000, 0, leastMissing, 0))
			c.RouterHeld = true
		}
		cycles = append(cycles, c)
	}
	est := run(NewObserver(), cycles...)
	assert.Equal(t, PeakRun, est.VPQueuedMinutes)
	assert.Zero(t, est.VPQueueUnknownMinutes)
	assert.Equal(t, SourcePeakUnderQueue, est.VPSource, "%+v", est)
	assert.Equal(t, 21000.0, est.VP)
}

// leastGone is a key that read the least once at t0, then a cycle every 30
// minutes up to past LeastHorizon whose least went unread, then PeakRun
// minutes in a row, unread too, with a brief wait at the peak; at returns
// the time of the last.
func leastGone() (cycles []Cycle, at time.Time) {
	cycles = append(cycles, byCapacity(t0, least("p-0", 20000, 0, leastRead, 0)))
	at = t0
	for at.Before(t0.Add(LeastHorizon)) {
		at = at.Add(30 * minute)
		cycles = append(cycles, byCapacity(at, least("p-0", 5000, 0, leastMissing, 0)))
	}
	for range PeakRun {
		at = at.Add(minute)
		cycles = append(cycles, byCapacity(at, least("p-0", 20000, 1, leastMissing, 0)))
	}
	return cycles, at
}

// Once no row of the key read the least for longer than LeastHorizon, the
// key falls back to the peak: missing across the board for that long is a
// change, not a gap. A read again makes every minute still kept no
// evidence again, the fallback's queued minutes included: the reading is
// made when the estimate is, not when the minute was observed.
func TestCapacity_TheLeastGoneAcrossTheBoardFallsBackToThePeak(t *testing.T) {
	cycles, at := leastGone()
	o := NewObserver()
	est := run(o, cycles...)
	assert.Equal(t, PeakRun, est.VPQueuedMinutes, "the peak decides")
	assert.Zero(t, est.VPQueueUnknownMinutes)
	assert.Equal(t, SourcePeakUnderQueue, est.VPSource, "%+v", est)

	est = o.Observe(byCapacity(at.Add(minute), least("p-0", 20000, 0, leastRead, 0)))
	assert.Zero(t, est.VPQueuedMinutes, "read again: the fallback's minutes are no evidence")
	assert.Equal(t, NoPrefillCapacity, est.VPRefused, "%+v", est)
	assert.Positive(t, est.VPQueueUnknownMinutes)
}

// A failed least query is no evidence whatever the horizon, on a key that
// never read the least too: a broken process says nothing of the pod. Once
// the failures have lasted past LeastHorizon with no row reading the least,
// the estimate says so, once; a read ends the run.
func TestCapacity_AFailedLeastQueryIsNoEvidenceAndIsReportedOnce(t *testing.T) {
	o := NewObserver()
	var reported []time.Time
	at := t0
	for !at.After(t0.Add(LeastHorizon + 2*time.Hour)) {
		est := o.Observe(byCapacity(at, least("p-0", 20000, 1, leastFailed, 0)))
		assert.Zero(t, est.VPQueuedMinutes, "at %v", at)
		if est.VPLeastFailedLong {
			reported = append(reported, at)
		}
		at = at.Add(10 * minute)
	}
	require.Len(t, reported, 1)
	assert.True(t, reported[0].Sub(t0) > LeastHorizon)

	est := o.Observe(byCapacity(at, least("p-0", 20000, 0, leastRead, 0)))
	assert.False(t, est.VPLeastFailedLong)
	reported = nil
	for range 3 {
		at = at.Add(10 * minute)
		if o.Observe(byCapacity(at, least("p-0", 20000, 1, leastFailed, 0))).VPLeastFailedLong {
			reported = append(reported, at)
		}
	}
	assert.Empty(t, reported, "a new run starts its horizon over")
}

// A busy minute is a queued one by the same reading: a minute whose least
// went unread or failed is no busy minute however the peak read, a least
// read at zero is none either, and once the key has not read the least for
// longer than LeastHorizon the peak decides again; the router's hold is busy
// whatever the least.
func TestCapacity_BusyMinutesReadTheQueueAsRunsDo(t *testing.T) {
	for _, tc := range []struct {
		name     string
		how      leastReading
		value    float64
		held     bool
		gone     bool
		wantBusy int
	}{
		{name: "least read, a wait all minute", how: leastRead, value: 1, wantBusy: 5},
		{name: "least read at zero", how: leastRead, wantBusy: 0},
		{name: "least missing, read within the horizon", how: leastMissing, wantBusy: 0},
		{name: "least failed", how: leastFailed, wantBusy: 0},
		{name: "least failed, router held", how: leastFailed, held: true, wantBusy: 5},
		{name: "least read at zero, router held", how: leastRead, held: true, wantBusy: 5},
		{name: "least missing past the horizon", how: leastMissing, gone: true, wantBusy: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := t0
			var cycles []Cycle
			if !tc.gone {
				cycles = append(cycles, byCapacity(start, least("p-0", 20000, 0, leastRead, 0)))
			} else {
				cycles = append(cycles, byCapacity(start.Add(-LeastHorizon-time.Hour), least("p-0", 20000, 0, leastRead, 0)))
			}
			for i := 1; i <= 5; i++ {
				c := byCapacity(start.Add(time.Duration(i)*minute), least("p-0", 30000, 2, tc.how, tc.value))
				c.QueueMin = map[string]float64{"p-0": 1}
				c.RouterHeld = tc.held
				cycles = append(cycles, c)
			}
			est := run(NewObserver(), cycles...)
			assert.Equal(t, tc.wantBusy, est.VPBusyMinutes, "%+v", est)
		})
	}
}

// A minute skipped as no evidence does not stretch MaxRunGap: read queued
// minutes either side of it more than MaxRunGap apart are two runs, and
// within it they are one.
func TestCapacity_ASkippedMinuteKeepsTheRunGap(t *testing.T) {
	for _, tc := range []struct {
		missed  int
		longest int
	}{
		{missed: 1, longest: 4},
		{missed: 2, longest: 2},
	} {
		var cycles []Cycle
		at := t0
		add := func(how leastReading) {
			cycles = append(cycles, byCapacity(at, least("p-0", 24000, 3, how, 1)))
			at = at.Add(minute)
		}
		add(leastRead)
		add(leastRead)
		for range tc.missed {
			add(leastMissing)
		}
		add(leastRead)
		add(leastRead)
		est := run(NewObserver(), cycles...)
		assert.Equal(t, tc.longest, est.VPLongestQueuedRun, "%d missed", tc.missed)
		assert.Equal(t, tc.missed, est.VPQueueUnknownMinutes, "%d missed", tc.missed)
	}
}

// The horizon is LeastHorizon to the second: a key whose last read is
// exactly LeastHorizon before its last cycle still reads a missed least as
// no evidence, and a second older it falls back to the peak.
func TestCapacity_TheLeastHorizonBoundary(t *testing.T) {
	for _, tc := range []struct {
		age     time.Duration
		unknown bool
	}{
		{LeastHorizon, true},
		{LeastHorizon + time.Second, false},
	} {
		end := t0.Add(tc.age)
		est := run(NewObserver(),
			byCapacity(t0, least("p-0", 20000, 0, leastRead, 0)),
			byCapacity(end, least("p-0", 20000, 1, leastMissing, 0)))
		if tc.unknown {
			assert.Equal(t, 1, est.VPQueueUnknownMinutes, "age %v", tc.age)
			assert.Zero(t, est.VPQueuedMinutes, "age %v", tc.age)
		} else {
			assert.Zero(t, est.VPQueueUnknownMinutes, "age %v", tc.age)
			assert.Equal(t, 1, est.VPQueuedMinutes, "age %v", tc.age)
		}
	}
}

// The horizon is the key's: another key reading the least keeps no other
// from falling back to the peak.
func TestCapacity_TheLeastHorizonIsPerKey(t *testing.T) {
	o := NewObserver()
	cycles, at := leastGone()
	for _, c := range cycles {
		other := byCapacity(c.Now, least("q-0", 20000, 0, leastRead, 0))
		other.Key = "other"
		o.Observe(other)
		o.Observe(c)
	}
	est := o.Observe(byCapacity(at.Add(minute), least("p-0", 20000, 1, leastMissing, 0)))
	assert.Zero(t, est.VPQueueUnknownMinutes)
	assert.Equal(t, PeakRun+1, est.VPQueuedMinutes, "%+v", est)
}

// A failed minute is counted as no evidence, not read as no queue.
func TestCapacity_AFailedLeastIsCountedUnknown(t *testing.T) {
	cycles := make([]Cycle, 0, 4)
	for i := range 4 {
		cycles = append(cycles, byCapacity(t0.Add(time.Duration(i)*minute), least("p-0", 20000, 1, leastFailed, 0)))
	}
	est := run(NewObserver(), cycles...)
	assert.Equal(t, 4, est.VPQueueUnknownMinutes)
	assert.Zero(t, est.VPQueuedMinutes)
}

// A cycle whose least query answered ends a run of failures, its series
// read or not: the query works again, so one failure long after an old one
// is a new run, not one that lasted. A cycle where one row read the least
// and another's failed ends it too.
func TestCapacity_AFailedRunEndsWhenTheQueryAnswers(t *testing.T) {
	o := NewObserver()
	at := t0
	reported := 0
	step := func(rows ...domain.ReplicaMetrics) {
		if o.Observe(byCapacity(at, rows...)).VPLeastFailedLong {
			reported++
		}
		at = at.Add(30 * minute)
	}
	step(least("p-0", 20000, 0, leastFailed, 0))
	for !at.After(t0.Add(LeastHorizon + time.Hour)) {
		step(least("p-0", 20000, 0, leastMissing, 0))
	}
	step(least("p-0", 20000, 0, leastFailed, 0))
	assert.Zero(t, reported, "an answered cycle ends the run")
	for !at.After(t0.Add(2*LeastHorizon + 2*time.Hour)) {
		step(least("p-0", 20000, 0, leastFailed, 0))
	}
	assert.Equal(t, 1, reported, "a new run is reported once it lasts")

	reported = 0
	step(least("p-0", 20000, 0, leastFailed, 0), least("p-1", 20000, 0, leastRead, 0))
	start := at
	for !at.After(start.Add(LeastHorizon / 2)) {
		step(least("p-0", 20000, 0, leastFailed, 0))
	}
	assert.Zero(t, reported, "a read in a mixed cycle starts the horizon over")
}

// A single-rank pod that waited for capacity at every sample is queued, as a
// pod of many ranks is: five such minutes in a row are a peak under a queue.
func TestCapacity_ASingleRankPodThatWaitedAllMinuteIsAQueue(t *testing.T) {
	cycles := make([]Cycle, 0, 5)
	for i := range 5 {
		cycles = append(cycles, byCapacity(t0.Add(time.Duration(i)*minute), least("p-0", 24000, 2, leastRead, 1)))
	}
	est := run(NewObserver(), cycles...)
	assert.Equal(t, 5, est.VPQueuedMinutes)
	assert.Equal(t, SourcePeakUnderQueue, est.VPSource, "%+v", est)
}
