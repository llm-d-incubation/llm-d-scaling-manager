package prefill

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// timedCycles is the rows in order, one cycle each, with the engine-timing
// fit of a on (Cycle.AFromTiming), which keeps the timed minutes.
func timedCycles(rows ...domain.ReplicaMetrics) []Cycle {
	out := lineCycles(false, rows...)
	for i := range out {
		out[i].AFromTiming = true
	}
	return out
}

// The law is the service line read without its slope gate, wherever the
// timed minutes are kept; it changes nothing else the estimate says.
func TestLaw_IsTheServiceLineWhereTimedMinutesAreKept(t *testing.T) {
	rows := spread(40, 0.25, 20000, 4)
	est := run(NewObserver(), timedCycles(rows...)...)
	require.NotNil(t, est.Law)
	l := *est.Law
	assert.Empty(t, l.Refused)
	assert.False(t, l.Held)
	assert.InDelta(t, 0.25, l.S0, 1e-9)
	assert.InDelta(t, 1.0/20000, l.Slope, 1e-12)
	assert.InDelta(t, 4*2500/(0.25+2500.0/20000), l.VP, 1e-6, "the service line's capacity at the minutes' mean prompt")
	assert.Equal(t, 4, l.Ranks)
	assert.Equal(t, 40, l.Minutes)
	assert.False(t, l.SlopeUncertain)
	if l.OverheadKnown {
		assert.InDelta(t, l.S0+l.Overhead, l.FixedLatency(), 1e-12)
	} else {
		assert.InDelta(t, l.S0, l.FixedLatency(), 1e-12)
	}

	off := run(NewObserver(), lineCycles(false, rows...)...)
	assert.Nil(t, off.Law, "no timed minutes kept: no law")
	assert.Equal(t, off.VPRefused, est.VPRefused, "the law moves nothing else")
	assert.Equal(t, off.VP, est.VP)
	assert.Empty(t, off.VPSource, "nor V_P")
}

// A slope the service line refuses as uncertain is kept by the law, marked.
func TestLaw_KeepsAnUncertainSlopeMarked(t *testing.T) {
	rows := spread(40, 0.25, 20000, 1)
	for i := range rows {
		if i%8 >= 4 {
			rows[i].AvgPrefillTime *= 2
		}
	}
	cs := lineCycles(true, rows...)
	est := run(NewObserver(), cs...)
	assert.Equal(t, SlopeUncertain, est.VPLineRefused, "the service line refuses it")
	require.NotNil(t, est.Law)
	assert.Empty(t, est.Law.Refused)
	assert.True(t, est.Law.SlopeUncertain)
	assert.Greater(t, est.Law.SlopeRelSE, MaxVPLineSlopeRelSE)
}

// Where the minutes kept stop identifying the law, the last one read stands,
// held. A key that never read one reads its minutes of one prompt size as the
// line through the origin and their mean (the always-answer rule), not held.
func TestLaw_HoldsTheLastLawRead(t *testing.T) {
	narrow := func(n int) []domain.ReplicaMetrics {
		out := make([]domain.ReplicaMetrics, n)
		for i := range out {
			out[i] = onLine(2000+float64(i%4)*100, 0.25, 20000, 0.3, 4)
		}
		return out
	}
	never := run(NewObserver(), timedCycles(narrow(40)...)...)
	require.NotNil(t, never.Law)
	assert.Empty(t, never.Law.Refused, "one prompt size, no earlier law: read, not refused")
	assert.True(t, never.Law.SinglePrompt)
	assert.Zero(t, never.Law.S0)
	assert.Zero(t, never.Law.ShortOf)
	assert.False(t, never.Law.Held)

	// The spread minutes, then more than Retention of narrow ones on the
	// same line: the spread ones age out.
	rows := append(spread(40, 0.25, 20000, 4), narrow(int(Retention/minute)+20)...)
	est := run(NewObserver(), timedCycles(rows...)...)
	end := t0.Add(time.Duration(len(rows)-1) * minute)
	require.NotNil(t, est.Law)
	l := *est.Law
	assert.Empty(t, l.Refused)
	assert.True(t, l.Held)
	assert.Equal(t, NoPromptSpread, l.HeldBecause)
	assert.False(t, l.HeldAt.Before(t0.Add(39*minute)), "read at or after the last spread minute")
	assert.True(t, l.HeldAt.Before(end), "and before the end, which read none")
	assert.InDelta(t, 0.25, l.S0, 1e-9, "the law the spread minutes read")
	assert.InDelta(t, 1.0/20000, l.Slope, 1e-12)
}
