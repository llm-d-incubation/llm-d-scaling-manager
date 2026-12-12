package main

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// coarseMedianWindow is a TPOT window of a mean of 11.1 ms with nearly
// every request in the 10-15 ms bucket, its sum not the histogram's own
// (no mean bound to read under the edge), so its p50, p90 and p95 all read
// that bucket's 15 ms edge, as a live P/D fleet's did.
var coarseMedianWindow = whatif.TPOTWindow{Sum: 11.1, Count: 1000, Buckets: []whatif.HistogramBucket{
	{UpperEdge: 0.010, Count: 50}, {UpperEdge: 0.015, Count: 980}, {UpperEdge: 0.025, Count: 1000}, {UpperEdge: math.Inf(1), Count: 1000}}}

// A percentile below the p90 whose R_q reads the p90's own, off the same
// coarse bucket's edge, is answered at that R_q, its safe edge, and
// flagged P90BoundedTPOTPercentile: the histogram cannot tell it from the
// p90, so the figure is a bound, not the percentile. On a live window
// every backtest step priced the TPOT p50 = p90 = p95 = 15.94 ms against a
// mean of 11.84, unflagged: a median 35% over the mean read as one. Always
// answer: the negative control is the parent, which refused it
// (TPOTBucketTooWide) and the page showed no figure. The p90 and the p95
// price unflagged (each edge bounds its own percentile from above); a p50
// its bucket tells apart prices unflagged too.
func TestTPOTRatio_ALowerPercentileIsNotThePercentileOfP90(t *testing.T) {
	st := &learnreplay.State{TPOTWindows: []whatif.TPOTWindow{coarseMedianWindow, coarseMedianWindow, coarseMedianWindow}}
	f := answerFlags{set: map[string]bool{}}
	p90, flags, u := f.tpotRatioFor(st, 0.9)
	require.Nil(t, u)
	require.Contains(t, flags, whatif.CoarseTPOTBucket)
	assert.NotContains(t, flags, whatif.P90BoundedTPOTPercentile, "the p90 is its own percentile")
	p95, flags95, u := f.tpotRatioFor(st, 0.95)
	require.Nil(t, u, "the p95 prices")
	assert.Equal(t, p90.Value, p95.Value, "the p95 reads the same edge, a bound on it")
	assert.NotContains(t, flags95, whatif.P90BoundedTPOTPercentile, "a percentile over the p90 is bounded by its own edge")

	r, flags, u := f.tpotRatioFor(st, 0.5)
	require.Nil(t, u, "always answer: the p50 is priced at its safe edge, not refused")
	assert.Equal(t, p90.Value, r.Value, "the p50 priced at the p90's R_q")
	assert.Contains(t, flags, whatif.CoarseTPOTBucket)
	assert.Contains(t, flags, whatif.P90BoundedTPOTPercentile)

	// The resolved ratio carries the answer and its flag to the figure.
	rr := f.ratioFor(st, 0.5)
	require.Nil(t, rr.refused)
	assert.Contains(t, rr.flags, whatif.P90BoundedTPOTPercentile)

	// A p50 its histogram tells apart from the p90 prices: half the
	// requests under 10 ms.
	split := coarseMedianWindow
	split.Buckets = []whatif.HistogramBucket{{UpperEdge: 0.010, Count: 600}, {UpperEdge: 0.015, Count: 980}, {UpperEdge: 0.025, Count: 1000}, {UpperEdge: math.Inf(1), Count: 1000}}
	ok := &learnreplay.State{TPOTWindows: []whatif.TPOTWindow{split, split, split}}
	r50, flags50, u := f.tpotRatioFor(ok, 0.5)
	require.Nil(t, u, "a p50 in its own bucket prices")
	assert.NotContains(t, flags50, whatif.P90BoundedTPOTPercentile)
	r90, _, u := f.tpotRatioFor(ok, 0.9)
	require.Nil(t, u)
	assert.Less(t, r50.Value, r90.Value)

	// An assumed ratio is the operator's, at every percentile.
	f = answerFlags{set: map[string]bool{"assume-tpot-ratio": true}, tpotRatio: 1.2}
	a, _, u := f.tpotRatioFor(st, 0.5)
	require.Nil(t, u)
	assert.InDelta(t, 1.2, a.Value, 1e-12)
}
