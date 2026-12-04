package whatif

import "fmt"

// This file is the near-knee guard on the planner's own TTFT model (#489),
// TTFTFleet.NearKneeGuard, off by default.
//
// Near saturation the model's prefill queue reads TTFT far from measured, in
// both directions, and nothing in the figure says how far: at the Qwen3-32B
// lab arm's two saturated 1-pod steps the queue was priced at a busiest-rank
// utilisation of 0.86 against a measured occupancy of 0.96-0.98, and the
// TTFT read 0.2-0.3 of measured with no heavy-traffic flag. Its near-knee
// mean error on the lab P/D fit windows is 1.0-1.5 in log terms. Where the
// experimental models abstain (every lab fit window under 12 h), this is the
// figure users get.
//
// The guard declines the figure (NearKneeGuarded) at a rate at or past a
// stated share of the prefill knee the figure was priced against, so the
// caller falls through to what comes after the model (an estimate band, or
// no figure), rather than to a point the model cannot stand behind. It acts
// on question 2 (TTFTAt) only: question 1's rate is bisected under the knee
// and capped by the operating point, and is not moved. The share is stated
// before it is scored (v2improve/preregistration-489.md), never fitted to
// the test steps.

// MaxNearKneeGuard is the largest share the guard may be set to: at 1 it
// would decline only at the knee, where the model already refuses
// (Saturated).
const MaxNearKneeGuard = 1.0

// CheckNearKneeGuard refuses a guard share outside (0, MaxNearKneeGuard); 0
// is off.
func CheckNearKneeGuard(share float64) error {
	if share == 0 {
		return nil
	}
	if !(share > 0 && share < MaxNearKneeGuard) {
		return fmt.Errorf("near-knee guard %g, want a share of the prefill knee above 0 and under %g, or 0 for off",
			share, MaxNearKneeGuard)
	}
	return nil
}

// nearKnee is the guard's refusal of a figure priced at rate against the
// prefill knee knee, or nil where the guard is off, the knee did not price,
// or the rate is under share of it.
func nearKnee(share, rate, knee float64) *Unanswerable {
	if !(share > 0) || !(knee > 0) || rate < share*knee {
		return nil
	}
	u := refuse(NearKneeGuarded, fmt.Sprintf("%.4g r/s is %.3g of the prefill knee %.4g r/s, at or past the near-knee guard's %.3g: "+
		"the planner's own TTFT is not priced this near its knee", rate, rate/knee, knee, share))
	return &u
}
