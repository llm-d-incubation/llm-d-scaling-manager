package whatifapi

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// chunkedPricer is a Pricer that says whether it prices the prompt body.
type chunkedPricer struct {
	noPricer
	on bool
}

func (p chunkedPricer) PricesChunkedTail() bool { return p.on }

// A backtest splits each step at the test's prefill step budget only where
// the pricer prices a body: a pricer that says nothing, says no, or a
// source with no budget read, splits nothing.
func TestChunkedTailCut_OnlyWhereThePricerPricesABody(t *testing.T) {
	doc := &InputsResponse{Fleet: FleetInfo{Prefill: &RoleInfo{Engine: &EngineInfo{StepBudget: 8192}}}}
	assert.Equal(t, 8192.0, chunkedTailCut(chunkedPricer{on: true}, doc))
	assert.Zero(t, chunkedTailCut(chunkedPricer{on: false}, doc))
	assert.Zero(t, chunkedTailCut(noPricer{}, doc))
	assert.Zero(t, chunkedTailCut(chunkedPricer{on: true}, &InputsResponse{}))
	assert.Zero(t, chunkedTailCut(chunkedPricer{on: true},
		&InputsResponse{Fleet: FleetInfo{Prefill: &RoleInfo{Engine: &EngineInfo{}}}}))
}

// A step's body is read over its cycles' pooled histograms, its cv raised to
// the spread's grid and its shares on their own, never 0.
func TestPromptBodyOf_PoolsTheStepOnItsGrids(t *testing.T) {
	h := map[float64]float64{2000: 490, 10000: 497.5, 200000: 500, math.Inf(1): 500}
	s := []SeriesSample{
		{PromptRequestRate: 500, PromptComputedRate: 1.2e6, PromptBuckets: h},
		{PromptRequestRate: 500, PromptComputedRate: 1.2e6, PromptBuckets: h},
		{PromptRequestRate: 10, PromptComputedRate: 1e9}, // no histogram: not pooled
	}
	b := promptBodyOf(s, 0, 8192)
	require.NotNil(t, b)
	assert.Equal(t, 10000.0, b.Cut)
	assert.InDelta(t, 0.995, b.RequestShare, 1e-12)
	// The body holds at most its upper edges, 2.11M of the 2.4M tokens
	// (0.879), on the grid at 0.88.
	assert.InDelta(t, 0.88, b.WorkShare, 1e-12)
	assert.InDelta(t, 0, math.Mod(b.CV/promptCVGrid+1e-9, 1), 1e-6, "cv %g on its grid", b.CV)
	assert.Nil(t, promptBodyOf(s[2:], 0, 8192))
	assert.Nil(t, promptBodyOf(s, 0, 1e6))
}
