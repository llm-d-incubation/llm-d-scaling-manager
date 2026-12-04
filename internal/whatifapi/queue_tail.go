package whatifapi

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// QueueTailPricer is a Pricer that says whether it prices the prefill side
// from the measured prompt sizes (slo.SwitchTTFTPrefillQueueTail,
// whatif.Prefill.QueueTail): a backtest then reads each step's sizes from its
// own histograms and states them (Knobs.PromptSizes). A Pricer that does not
// implement it prices none.
type QueueTailPricer interface {
	PricesQueueTail() bool
}

// promptSizesDigits is the significant digits a step's prompt sizes are
// priced at, so that steps of nearly one distribution share a fleet.
const promptSizesDigits = 2

// pricesQueueTail says pr prices the measured prompt sizes.
func pricesQueueTail(pr Pricer) bool {
	qt, ok := pr.(QueueTailPricer)
	return ok && qt.PricesQueueTail()
}

// promptSizesOf is the prompt sizes of samples' prefill histograms
// (whatif.ReadPromptSizes), pooled as stepInputsOf pools the spread, on
// promptSizesDigits; nil where none is read. Budget and slots are the
// pricer's.
func promptSizesOf(samples []SeriesSample, contextTokens float64) *whatif.PromptSizes {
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
	s, ok := whatif.ReadPromptSizes(pooled, computed/requests, contextTokens)
	if !ok {
		return nil
	}
	s = s.OnGrid(promptSizesDigits)
	return &s
}
