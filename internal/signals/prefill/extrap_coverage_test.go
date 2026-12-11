package prefill

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// A queue decode caused is not prefill's: minutes with decode
// back-pressuring prefill are no minutes of a peak under a queue, so the
// rate they served, what decode let through, never sets V_P. The minutes
// after them, queued on prefill's own, do.
func TestCapacity_APeakUnderADecodeQueueIsNotUsed(t *testing.T) {
	cs := queuedMinutes(30000, 31000, 30500, 12000, 12500, 12000)
	for i := range cs[:3] {
		cs[i].DownstreamSaturated = true
	}
	est := run(NewObserver(), cs...)
	assert.Equal(t, SourcePeakUnderQueue, est.VPSource)
	assert.Equal(t, 12000.0, est.VP, "the decode-held minutes' 30k is not prefill's capacity")

	held := queuedMinutes(30000, 31000, 30500)
	for i := range held {
		held[i].DownstreamSaturated = true
	}
	est = run(NewObserver(), held...)
	assert.Equal(t, NoPrefillCapacity, est.VPRefused, "decode-held minutes alone give no peak")
}

// lawCycles is the rows in order, one cycle each, with the timed minutes
// kept (Cycle.AFromTiming), the service line on, and the law's short gate
// set to short.
func lawCycles(short bool, rows ...domain.ReplicaMetrics) []Cycle {
	out := timedCycles(rows...)
	for i := range out {
		out[i].VPServiceLine, out[i].LawShortGate = true, short
	}
	return out
}

// An intercept below zero is held at its bound by the law: the line through
// the origin, marked. The service line still refuses it.
func TestLaw_HoldsANegativeInterceptAtZero(t *testing.T) {
	rows := spread(40, -0.02, 20000, 4)
	est := run(NewObserver(), lawCycles(false, rows...)...)
	assert.Equal(t, NonPositiveIntercept, est.VPLineRefused, "the service line refuses it, as before")
	require.NotNil(t, est.Law)
	l := *est.Law
	assert.Empty(t, l.Refused)
	assert.True(t, l.S0Clamped)
	assert.Zero(t, l.S0)
	var sxy, sxx float64
	for _, p := range []float64{1000, 2000, 3000, 4000} {
		y := -0.02 + p/20000
		sxy, sxx = sxy+p*y, sxx+p*p
	}
	assert.InDelta(t, sxy/sxx, l.Slope, 1e-12, "the least-squares slope through the origin")
	assert.InDelta(t, 4/l.Slope, l.VP, 1e-6, "ranks over the slope: s0 is 0")
	assert.Zero(t, l.ShortOf)
	assert.False(t, l.SinglePrompt)

	pos := run(NewObserver(), lawCycles(false, spread(40, 0.25, 20000, 4)...)...)
	require.NotNil(t, pos.Law)
	assert.False(t, pos.Law.S0Clamped, "a positive intercept is the free fit's")
	assert.InDelta(t, 0.25, pos.Law.S0, 1e-9)
}

// With the short gate, the law alone is read from MinLawMinutesShort timed
// minutes, marked short of MinTimingMinutes; off, those minutes are too
// few. The service line keeps its gate either way.
func TestLaw_ShortGateReadsFewerMinutes(t *testing.T) {
	rows := spread(MinLawMinutesShort+2, 0.25, 20000, 4)
	off := run(NewObserver(), lawCycles(false, rows...)...)
	require.NotNil(t, off.Law)
	assert.Equal(t, TooFewTimedMinutes, off.Law.Refused)

	on := run(NewObserver(), lawCycles(true, rows...)...)
	require.NotNil(t, on.Law)
	l := *on.Law
	assert.Empty(t, l.Refused)
	assert.Equal(t, MinTimingMinutes, l.ShortOf)
	assert.Equal(t, MinLawMinutesShort+2, l.Minutes)
	assert.InDelta(t, 0.25, l.S0, 1e-9)
	assert.Equal(t, TooFewTimedMinutes, on.VPLineRefused, "the service line keeps its gate")
	assert.Equal(t, off.VPLineRefused, on.VPLineRefused)

	few := run(NewObserver(), lawCycles(true, spread(MinLawMinutesShort-1, 0.25, 20000, 4)...)...)
	require.NotNil(t, few.Law)
	assert.Equal(t, TooFewTimedMinutes, few.Law.Refused, "under the short gate too")

	full := run(NewObserver(), lawCycles(true, spread(MinTimingMinutes, 0.25, 20000, 4)...)...)
	require.NotNil(t, full.Law)
	assert.Zero(t, full.Law.ShortOf, "at the gate the law is not short")
}

// With the short gate, minutes of one prompt size read the line through the
// origin and their mean: the capacity they measured at that prompt, s0 read
// as 0, marked. Off, the short gate's fewer minutes are refused; at the
// full gate one prompt size is read the same way (the always-answer rule).
func TestLaw_ShortGateReadsOnePromptSize(t *testing.T) {
	rows := make([]domain.ReplicaMetrics, 15)
	for i := range rows {
		rows[i] = onLine(3000, 0.25, 20000, 0.3, 4)
	}
	off := run(NewObserver(), lawCycles(false, rows...)...)
	require.NotNil(t, off.Law)
	assert.Equal(t, TooFewTimedMinutes, off.Law.Refused)

	full := make([]domain.ReplicaMetrics, MinTimingMinutes)
	for i := range full {
		full[i] = onLine(3000, 0.25, 20000, 0.3, 4)
	}
	wide := run(NewObserver(), lawCycles(false, full...)...)
	require.NotNil(t, wide.Law)
	assert.Empty(t, wide.Law.Refused, "off, one prompt size at the full gate is read")
	assert.True(t, wide.Law.SinglePrompt)
	assert.Zero(t, wide.Law.ShortOf)

	on := run(NewObserver(), lawCycles(true, rows...)...)
	require.NotNil(t, on.Law)
	l := *on.Law
	assert.Empty(t, l.Refused)
	assert.True(t, l.SinglePrompt)
	assert.Zero(t, l.S0)
	svc := 0.25 + 3000.0/20000
	assert.InDelta(t, svc/3000, l.Slope, 1e-12)
	assert.InDelta(t, 4*3000/svc, l.VP, 1e-6, "the capacity the minutes measured at their prompt")
	assert.True(t, l.SlopeUncertain, "no spread: no slope error read")
}
