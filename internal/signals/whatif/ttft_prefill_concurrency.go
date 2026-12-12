package whatif

import "math"

// prefillConcurrency reports whether fc holds a concurrency detector on the
// prefill stage (FlowControl.PrefillRequestCap, PrefillTokenCap).
func (fc FlowControl) prefillConcurrency() bool {
	return fc.PrefillRequestCap > 0 || fc.PrefillTokenCap > 0
}

// checkPrefillCaps says whether fc's prefill caps are each 0 (none) or a
// finite count above 0.
func (fc FlowControl) checkPrefillCaps() bool {
	ok := func(v float64) bool { return v == 0 || (Finite(v) && v > 0) }
	return ok(fc.PrefillRequestCap) && ok(fc.PrefillTokenCap)
}

// concurrencyScore is the prefill stage's mean endpoint score at rate under
// a concurrency detector: the requests in flight to a prefill pod over
// PrefillRequestCap, and their prompt tokens over PrefillTokenCap, the
// larger where both are set. waiting is the mean waiting count per pod at
// rate, the placement's (the score at a threshold of 1); in flight is that
// plus the pod's mean busy share, rate x work / N_p, by Little's law. The
// router counts a request from dispatch to its response, so the count holds
// the wait and the prefill. +Inf where the waiting count is.
func (pl prefillPlan) concurrencyScore(rate float64, fc FlowControl, waiting func(float64) float64) float64 {
	w := waiting(rate)
	if math.IsInf(w, 1) {
		return w
	}
	at := pl.atRate(rate)
	inFlight := w + rate*at.work/float64(pl.p.Replicas)
	var s float64
	if fc.PrefillRequestCap > 0 {
		s = inFlight / fc.PrefillRequestCap
	}
	if fc.PrefillTokenCap > 0 {
		s = max(s, inFlight*pl.p.PromptTokens/fc.PrefillTokenCap)
	}
	return s
}
