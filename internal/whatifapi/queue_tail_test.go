package whatifapi

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// queueTailPricer is a Pricer that says whether it prices the sizes.
type queueTailPricer struct {
	noPricer
	on bool
}

func (p queueTailPricer) PricesQueueTail() bool { return p.on }

// A backtest reads each step's sizes only where the pricer prices them.
func TestPricesQueueTail_OnlyWhereThePricerSaysSo(t *testing.T) {
	assert.True(t, pricesQueueTail(queueTailPricer{on: true}))
	assert.False(t, pricesQueueTail(queueTailPricer{on: false}))
	assert.False(t, pricesQueueTail(noPricer{}))
}

// A step's sizes are read over its cycles' pooled histograms, on their
// significant-digit grid, with no budget of their own.
func TestPromptSizesOf_PoolsTheStepOnItsGrid(t *testing.T) {
	h := map[float64]float64{2000: 490, 10000: 497.5, 200000: 500, math.Inf(1): 500}
	s := []SeriesSample{
		{PromptRequestRate: 500, PromptComputedRate: 1.2e6, PromptBuckets: h},
		{PromptRequestRate: 500, PromptComputedRate: 1.2e6, PromptBuckets: h},
		{PromptRequestRate: 10, PromptComputedRate: 1e9}, // no histogram: not pooled
	}
	z := promptSizesOf(s, 0)
	require.NotNil(t, z)
	assert.Equal(t, 3, z.N)
	assert.InDelta(t, 0.98, z.Points[0].Share, 1e-12)
	assert.InDelta(t, 0.015, z.Points[1].Share, 1e-12)
	assert.InDelta(t, 0.005, z.Points[2].Share, 1e-12)
	assert.Equal(t, *z, z.OnGrid(promptSizesDigits), "on its grid")
	assert.Zero(t, z.Budget)
	assert.Nil(t, promptSizesOf(s[2:], 0))
}
