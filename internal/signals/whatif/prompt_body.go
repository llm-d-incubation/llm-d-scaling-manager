package whatif

import "math"

// PromptBody is the computed-prompt histogram split at a prefill step's
// token budget (Prefill.ChunkedTail): the body, the prompts in the buckets up
// to the first bound at or above the cut, and the tail past it. Under chunked
// prefill a prompt longer than the budget is computed in budget-size chunks
// over several steps; the candidate prices such prompts as sharing each
// step's budget with the others (processor sharing) rather than holding the
// queue first-come. The zero value is none.
type PromptBody struct {
	// Cut is the bound the body was read up to, tokens: the first histogram
	// bound at or above the cut asked.
	Cut float64
	// CV is the body's prompt spread, the widest its buckets allow at the
	// body's mean, at most PromptCVStop.
	CV float64
	// RequestShare is the body's share of the requests, and WorkShare its
	// share of the computed tokens, both in (0, 1].
	RequestShare, WorkShare float64
}

// Set says b holds a body.
func (b PromptBody) Set() bool { return b.WorkShare > 0 && b.RequestShare > 0 }

// ReadPromptBody splits pooled computed-prompt bucket rates at cut tokens (a
// prefill step's budget, max_num_batched_tokens): the body is every bucket
// whose upper bound is at most the first bound at or above cut, the tail
// the rest. mean is E[I_eff], computed tokens over requests, as
// ReadPromptSpreadWithin reads it; contextTokens holds mass past the last
// bound as it does there.
//
// The split of the tokens between the two is not counted, only their sum, so
// it is read on the side that prices more wait: the tail at its buckets'
// lower edges, the fewest tokens it can hold, and the body the rest, at most
// its upper edges, its second moment the largest its buckets allow at that
// mean (promptSecondMoment). That is the largest body mean and spread the
// histogram allows, and so the body's longest first-come wait. False is no
// body to read: no histogram or mean, no bound at or above cut with a tail
// past it read as none (the whole histogram is the body: ReadPromptSpread
// prices it), or a mean the buckets cannot hold.
func ReadPromptBody(pooled map[float64]float64, mean, cut, contextTokens float64) (PromptBody, bool) {
	if !(mean > 0) || !(cut > 0) || !Finite(cut) {
		return PromptBody{}, false
	}
	buckets, below, _, read := promptBuckets(pooled, contextTokens)
	if read == bucketsOpen {
		// The tail is read at its lower edges alone, so an open last bucket
		// needs no upper edge.
		buckets, below, _, read = promptBuckets(pooled, math.MaxFloat64)
	}
	if read != bucketsClosed {
		return PromptBody{}, false
	}
	split := -1
	for i, b := range buckets {
		if b.hi >= cut {
			split = i
			break
		}
	}
	if split < 0 || split == len(buckets)-1 {
		return PromptBody{}, false
	}
	body := buckets[:split+1]
	var nb, tailLow, bodyUp float64
	for _, b := range body {
		nb += b.n
		bodyUp += b.n * b.hi
	}
	for _, b := range buckets[split+1:] {
		tailLow += b.n * b.lo
	}
	if !(nb > 0) || nb >= below {
		return PromptBody{}, false
	}
	total := mean * below
	tokens := min(total-tailLow, bodyUp)
	if !(tokens > 0) {
		return PromptBody{}, false
	}
	second, ok := promptSecondMoment(body, tokens)
	if !ok {
		return PromptBody{}, false
	}
	mb := tokens / nb
	cv := math.Sqrt(max(second/nb/(mb*mb)-1, 0))
	if !Finite(cv) || cv > PromptCVStop {
		cv = PromptCVStop
	}
	return PromptBody{Cut: buckets[split].hi, CV: cv, RequestShare: nb / below, WorkShare: tokens / total}, true
}

// BodyWithin is the window's prompt body at cut (ReadPromptBody), pooled as
// SpreadWithin pools it, with the same evidence floor.
func (w *PromptWindow) BodyWithin(cut, contextTokens float64) (PromptBody, bool) {
	pooled, mean, ok := w.pooled()
	if !ok {
		return PromptBody{}, false
	}
	return ReadPromptBody(pooled, mean, cut, contextTokens)
}
