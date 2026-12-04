package whatifapi

import (
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// ChunkedTailPricer is a Pricer that says whether it prices the prompt
// body at the step budget (slo.SwitchTTFTChunkedTailPS, whatif.Prefill.ChunkedTail):
// a backtest then reads each step's body from its own histograms and states
// it (Knobs.PromptBody). A Pricer that does not implement it prices none.
type ChunkedTailPricer interface {
	PricesChunkedTail() bool
}

// promptShareGrid is the grid a prompt body's shares are priced on, so that
// steps of nearly one split share a fleet.
const promptShareGrid = 0.005

// chunkedTailCut is the token budget a backtest splits each step's prompt
// at: the test's prefill engines' step budget (EngineInfo.StepBudget, the
// release's default where the flag is unset), where pr prices the body; 0
// otherwise, or where no budget is known.
func chunkedTailCut(pr Pricer, doc *InputsResponse) float64 {
	ct, ok := pr.(ChunkedTailPricer)
	if !ok || !ct.PricesChunkedTail() || doc == nil || doc.Fleet.Prefill == nil || doc.Fleet.Prefill.Engine == nil {
		return 0
	}
	if b := doc.Fleet.Prefill.Engine.StepBudget; b > 0 {
		return float64(b)
	}
	return 0
}

// promptBodyOf is the prompt body of samples' prefill histograms at cut
// (whatif.ReadPromptBody), pooled as stepInputsOf pools the spread, its cv
// raised to promptCVGrid and its shares on promptShareGrid; nil where none
// is read.
func promptBodyOf(samples []SeriesSample, contextTokens, cut float64) *whatif.PromptBody {
	pooled := map[float64]float64{}
	var computed, requests float64
	for _, x := range samples {
		if !(x.PromptRequestRate > 0) || x.PromptBuckets == nil {
			continue
		}
		computed += x.PromptComputedRate
		requests += x.PromptRequestRate
		for b, r := range x.PromptBuckets {
			pooled[b] += r
		}
	}
	if !(requests > 0) {
		return nil
	}
	b, ok := whatif.ReadPromptBody(pooled, computed/requests, cut, contextTokens)
	if !ok {
		return nil
	}
	b.CV = math.Ceil(b.CV/promptCVGrid-1e-9) / (1 / promptCVGrid)
	b.RequestShare = shareOnGrid(b.RequestShare)
	b.WorkShare = shareOnGrid(b.WorkShare)
	return &b
}

// shareOnGrid is a share in (0, 1] on promptShareGrid, never 0.
func shareOnGrid(s float64) float64 {
	return min(max(math.Round(s/promptShareGrid)/(1/promptShareGrid), promptShareGrid), 1)
}
