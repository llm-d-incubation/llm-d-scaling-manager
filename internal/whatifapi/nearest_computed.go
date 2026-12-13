package whatifapi

import (
	"fmt"
	"math"
	"strconv"
)

// withNearestComputed is k with the prompt the prefill pods compute a
// request estimated for a prompt stated with no hit: the stated whole prompt
// times the computed share, 1 - hit, of the source's bucket whose whole
// prompt is nearest it (by ratio, buckets of AnchorStep, each read as a day
// plan reads its own: bucketShape, bucketComputed). The request-time law and
// V_P are in computed tokens, so a whole prompt has to be netted by some
// hit; the window's own hit is the hit of its average mix, and applied to
// another mix it is wrong by as much as the mixes differ. The hit rises
// with the prompt (a long prompt is mostly a shared context), so the bucket
// that ran the nearest prompt is the best measured estimate the source
// holds.
//
// k is returned as it is where it states a hit, reads its prompt from the
// source (a bucket's, a step's), already carries a computed prompt, states
// no prompt, or the source has no bucket that read both a whole and a
// computed prompt.
func (e *inputsEntry) withNearestComputed(k Knobs) Knobs {
	if !(k.PromptTokens > 0) || k.PrefixHit != nil || k.PromptTokensRead || k.PrefillComputedTokens > 0 || len(e.series) == 0 {
		return k
	}
	best, share, whole := math.Inf(1), 0.0, 0.0
	at := ""
	for _, b := range bucketize(e.series, AnchorStep) {
		p, _, _, ok := bucketShape(b.samples)
		c, cok := bucketComputed(b.samples)
		if !ok || !cok || !(p > 0) || !(c > 0) || c > p {
			continue
		}
		// The later of two buckets as near: the latest mix stands.
		if d := math.Abs(math.Log(p / k.PromptTokens)); d <= best {
			best, share, whole, at = d, c/p, p, b.start.UTC().Format("15:04")
		}
	}
	if math.IsInf(best, 1) {
		return k
	}
	k.PrefillComputedTokens = min(shapeKnob(k.PromptTokens*share), k.PromptTokens)
	k.PrefillComputedFrom = fmt.Sprintf("the hit of the %s UTC bucket, the source's nearest in prompt (%s whole tokens, hit %.3f)",
		at, strconv.FormatFloat(math.Round(whole), 'f', -1, 64), 1-share)
	return k
}
