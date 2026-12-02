package prefill

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// V_P from the engine rate (Cycle.VPEngineRate).

// rateS0 and rateV are the line the engine-rate tests' minutes are on,
// S = rateS0 + x/rateV.
const (
	rateS0 = 0.25
	rateV  = 20000
)

// busySpread is n minutes on the line rateS0 + x/rateV at occ requests in
// prefill an engine, over ranks, cycling through prompts of 1000, 2000, 3000
// and 4000 computed tokens.
func busySpread(n int, occ float64, ranks int) []domain.ReplicaMetrics {
	out := make([]domain.ReplicaMetrics, n)
	for i := range out {
		out[i] = onLine(float64(1000*(1+i%4)), rateS0, rateV, occ, ranks)
	}
	return out
}

// rateCycles is the rows in order, one cycle each, the engine-rate switch
// set to on.
func rateCycles(on bool, rows ...domain.ReplicaMetrics) []Cycle {
	out := make([]Cycle, len(rows))
	for i, rm := range rows {
		out[i] = cycle(t0.Add(minute*time.Duration(i)), rm)
		out[i].VPEngineRate = on
	}
	return out
}

// medianRate is the median over prompts 1000..4000 of
// ranks*x/(rateS0 + x/rateV): the even count's middle two, 2000 and 3000,
// averaged.
func medianRate(ranks int) float64 {
	at := func(x float64) float64 { return float64(ranks) * x / (rateS0 + x/rateV) }
	return (at(2000) + at(3000)) / 2
}

// A fleet that never queued gets V_P from its engines' timing, the median
// row rate at a request's own work, not a bound. Off, V_P is refused for want
// of a queue and nothing is read.
func TestEngineRate_FillsAFleetThatNeverQueued(t *testing.T) {
	rows := busySpread(40, 1.5, 4)
	est := run(NewObserver(), rateCycles(true, rows...)...)
	require.Empty(t, est.VPRefused, "%+v", est)
	assert.Equal(t, SourceEngineRate, est.VPSource)
	assert.InDelta(t, medianRate(4), est.VP, 1e-6)
	assert.False(t, est.VPLowerBound)
	assert.InDelta(t, est.VP, est.VPEngineRate, 1e-9)
	assert.Equal(t, 40, est.VPEngineRateMinutes)
	assert.Equal(t, 40, est.VPSamples)
	assert.InDelta(t, 2500.0, est.VPPromptTokens, 1e-6)
	assert.Zero(t, est.VPRequestSeconds, "the rate splits nothing")

	off := run(NewObserver(), rateCycles(false, rows...)...)
	assert.Equal(t, NoPrefillCapacity, off.VPRefused)
	assert.Zero(t, off.VPEngineRate, "off, the rate is not read")
	assert.Empty(t, off.VPEngineRateRefused)
}

// The prefill time stretches with the requests in prefill an engine holds;
// the sharing is taken out, so the rate read at any load is the request's
// own work's.
func TestEngineRate_TheSharingIsTakenOut(t *testing.T) {
	for _, occ := range []float64{1, 3, 12} {
		est := run(NewObserver(), rateCycles(true, busySpread(40, occ, 1)...)...)
		require.Equal(t, SourceEngineRate, est.VPSource, "occ %v: %+v", occ, est)
		assert.InDelta(t, medianRate(1), est.VP, 1e-6, "occ %v", occ)
	}
}

// Fewer than MinTimingMinutes counted minutes is no reading.
func TestEngineRate_AbstainsWithTooFewMinutes(t *testing.T) {
	est := run(NewObserver(), rateCycles(true, busySpread(MinTimingMinutes-1, 1.5, 1)...)...)
	assert.Equal(t, TooFewTimedMinutes, est.VPEngineRateRefused)
	assert.Equal(t, MinTimingMinutes-1, est.VPEngineRateMinutes)
	assert.Zero(t, est.VPEngineRate)
	assert.Equal(t, NoPrefillCapacity, est.VPRefused)

	enough := run(NewObserver(), rateCycles(true, busySpread(MinTimingMinutes, 1.5, 1)...)...)
	assert.Equal(t, SourceEngineRate, enough.VPSource)
}

// Minutes under one request in prefill an engine do not count: the engine
// idled part of them, so their rate is not its limit.
func TestEngineRate_LightMinutesDoNotCount(t *testing.T) {
	rows := append(busySpread(40, 0.5, 1), busySpread(MinTimingMinutes-1, 1.5, 1)...)
	est := run(NewObserver(), rateCycles(true, rows...)...)
	assert.Equal(t, TooFewTimedMinutes, est.VPEngineRateRefused, "%+v", est)
	assert.Equal(t, MinTimingMinutes-1, est.VPEngineRateMinutes)
	assert.Equal(t, NoPrefillCapacity, est.VPRefused)
}

// rateWithTail is the never-queued minutes of busySpread on one engine, the
// switch on, then the tail cycles after them, each a minute apart.
func rateWithTail(tail ...Cycle) []Cycle {
	cycles := rateCycles(true, busySpread(40, 1.5, 1)...)
	for i, c := range tail {
		c.Now, c.VPEngineRate = t0.Add(minute*time.Duration(40+i)), true
		cycles = append(cycles, c)
	}
	return cycles
}

// A peak under a queue stands, under the rate or above it: the queue read the
// pod at capacity. The rate is recorded, not taken.
func TestEngineRate_APeakUnderAQueueStands(t *testing.T) {
	rate := medianRate(1)
	for _, peak := range []float64{rate / 2, rate * 2} {
		tail := make([]Cycle, PeakRun)
		for i := range tail {
			tail[i] = cycle(time.Time{}, queued("p-0", peak, 2))
		}
		est := run(NewObserver(), rateWithTail(tail...)...)
		assert.Equal(t, SourcePeakUnderQueue, est.VPSource, "peak %v: %+v", peak, est)
		assert.True(t, est.VPLowerBound, "peak %v", peak)
		assert.InDelta(t, peak, est.VP, 1e-6, "peak %v", peak)
		assert.Positive(t, est.VPEngineRate, "peak %v: recorded beside it", peak)
	}
}

// The served peak of a fleet that never queued (NeverQueued) is replaced by
// the rate over it; one above it stands, as the true V_P is at or above the
// peak.
func TestEngineRate_AServedPeakStandsOnlyAboveIt(t *testing.T) {
	rate := medianRate(1)
	at := func(peak float64) Estimate {
		tail := make([]Cycle, PeakRun)
		for i := range tail {
			tail[i] = cycle(time.Time{}, queued("p-0", peak, 0))
		}
		cycles := rateWithTail(tail...)
		for i := range cycles {
			cycles[i].VPServedUnqueued = true
		}
		return run(NewObserver(), cycles...)
	}
	under := at(rate / 2)
	assert.Equal(t, SourceEngineRate, under.VPSource, "%+v", under)
	assert.False(t, under.VPLowerBound)
	assert.Empty(t, under.VPLowerBoundReason)

	above := at(rate * 4)
	assert.Equal(t, SourceServedPeak, above.VPSource, "%+v", above)
	assert.Equal(t, NeverQueued, above.VPLowerBoundReason)
	assert.InDelta(t, rate*4, above.VP, 1e-6)
	assert.Positive(t, above.VPEngineRate)
}
