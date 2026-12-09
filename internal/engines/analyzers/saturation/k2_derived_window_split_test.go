package saturation

import (
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The variant's price is the median over its replicas of each one's windowed
// derived k2 (aggregate.go). Under cache-aware routing a part of a decode
// fleet reads persistently low, and the lower-of rule taken per replica, the
// lower of its own reading and the window's median, then flipped the
// variant's price whenever one more replica than half crossed into the low
// group. The tests use only what the commit before the fix has, so they fail
// there.

// priceCycle prices one cycle of a variant of len(prompts) decode replicas,
// one a prompt, and returns the median of their derived k2: the variant's
// per-replica capacity, as aggregate.go takes it. The clock steps 15 s.
func (r *windowRig) priceCycle(t *testing.T, prompts []float64) int64 {
	t.Helper()
	k2 := make([]int64, 0, len(prompts))
	for i, in := range prompts {
		rm := budgetRow()
		rm.PodName = "decode-" + string(rune('a'+i))
		rm.AvgInputTokens = in
		rc := r.a.computeReplicaCapacity(rm, r.cfg, tuningOf(r.cfg), "test-model", "test-ns", 32, domain.RoleDecode, "H100",
			outputKeys{k2: budgetOut, mu: budgetOut}, budgetOut, budgetIn, 0, whatif.DerivedMu{}, servedRates{}, false, false,
			replicaRouting{}, false, itlBatchBound{}, plannerFillPrice{}, logr.Discard())
		require.NotNil(t, rc)
		require.Equal(t, capacity.K2SrcDerived, rc.K2Priority, "premise: the derived k2 prices the pod")
		k2 = append(k2, rc.ComputeBoundCapacity)
	}
	r.clock = r.clock.Add(15 * time.Second)
	return median(k2)
}

// splitPrompts is eleven decode replicas: five read a short prompt (a low k2:
// fewer tokens in the batch cap's slots) on every cycle, five a long one, and
// the eleventh joins the short ones on every fourth cycle.
func splitPrompts(cycle int) []float64 {
	const short, long = 60_000.0, 100_000.0
	p := make([]float64, 0, 11)
	for range 5 {
		p = append(p, short)
	}
	for range 5 {
		p = append(p, long)
	}
	if cycle%4 == 3 {
		return append(p, short)
	}
	return append(p, long)
}

// Over a steady window the variant's price holds still: the eleventh replica
// crossing over does not move it. Before the fix it fell to the short group's
// reading on every fourth cycle, a quarter of the cycles, by the ratio of the
// two groups' k2.
func TestK2DerivedWindowMedian_AReplicaCrossingIntoALowGroupDoesNotFlipTheVariant(t *testing.T) {
	r := newWindowRig(t, true)
	off := newWindowRig(t, false)
	low := off.priceCycle(t, []float64{60_000})
	high := off.priceCycle(t, []float64{100_000})
	require.Greater(t, float64(high), 1.2*float64(low), "premise: the groups' k2 differ (%d, %d)", low, high)
	for c := range 40 { // the whole window
		r.priceCycle(t, splitPrompts(c))
	}
	var prices []int64
	for c := 40; c < 80; c++ {
		prices = append(prices, r.priceCycle(t, splitPrompts(c)))
	}
	lo, hi := minMax(prices)
	assert.Equal(t, lo, hi, "the variant's price over a steady window: %v", prices)
	moves := 0
	for i := 1; i < len(prices); i++ {
		if prices[i] != prices[i-1] {
			moves++
		}
	}
	assert.Zero(t, moves, "price moves over 40 steady cycles")
}

// The whole fleet falling is still followed: every replica's prompt shrinks
// to the short group's at once, and the variant's price reaches its k2 within
// two minutes, where the window's median alone takes five.
func TestK2DerivedWindowMedian_TheWholeFleetFallingIsFollowed(t *testing.T) {
	r := newWindowRig(t, true)
	for c := range 40 {
		r.priceCycle(t, splitPrompts(c))
	}
	low := newWindowRig(t, false).priceCycle(t, []float64{60_000})
	all := make([]float64, 11)
	for i := range all {
		all[i] = 60_000
	}
	lag := 0
	for r.priceCycle(t, all) > low {
		lag++
		require.Less(t, lag, 20, "the price never followed the fall")
	}
	assert.LessOrEqual(t, lag, 8, "followed within two minutes of 15 s cycles")
}
