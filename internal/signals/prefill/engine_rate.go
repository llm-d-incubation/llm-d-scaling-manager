package prefill

import "time"

// V_P from the engine rate (Cycle.VPEngineRate).
//
// A prefill fleet that never queues for capacity has only the served peak,
// a lower bound, so no TTFT is priced from it. The engines' own timing still
// says how fast they computed. vLLM times each request's prefill, the queue
// excluded (AvgPrefillTime, T), and counts the tokens it computed (x a
// request), over the same completed requests. By Little's law the engine
// held occ = r*T/ranks requests in prefill over the minute (r the row's
// requests a second). Under processor sharing a request's own work is
// S = T/(1 + occ), the sharing taken out, as the rank mixture's fit and the
// service line read it, and the row computes at
//
//	v = ranks * x / S
//
// tokens a second while it works. Unlike the service line it fits nothing:
// each minute gives v at the prompt it ran, and V_P is the median. It keeps
// every fixed cost a request pays inside the engine's prefill time (a KV load
// from a host tier, the step's floor) in S, so it reads at or under the
// rate the engine reaches with a full step: the safe side, an over-ask.
//
// The rule:
//
//   - A minute counts with its prefill time, computed tokens a request and
//     request rate read (timed), on a P/D prefill pod, over Retention, at
//     occ >= PlateauMinOccupancy: an engine that held under one request in
//     prefill on average idled part of the minute.
//   - With fewer than MinTimingMinutes of them: TooFewTimedMinutes.
//   - V_P is the median v of the minutes, at their mean computed prompt
//     (Estimate.VPPromptTokens), the prompt it is priced at.
//
// Precedence, as the service line's: it fills only where no queue gave V_P,
// a V_P refused for want of a queue (NoPrefillCapacity) or the served peak of
// a fleet that never queued (SourceServedPeak, NeverQueued) at or under it.
// It is not a bound. A V_P read under a queue stands, and a served peak above
// it stands: the true V_P is at or above that peak. A reading not taken is
// recorded (Estimate.VPEngineRate).

// SourceEngineRate is V_P from the engines' prefill timing (engine_rate.go).
const SourceEngineRate Source = "engine-rate"

// engineRate is the engine rate's reading of a key.
type engineRate struct {
	vp, prompt float64
	minutes    int
	whole, hit float64
	lo, hi     float64
}

// readEngineRate reads the key's engine rate by the rule above, from the
// minutes keep admits (nil: every minute); the refusal is "" when it is
// read. n is how many minutes it counted.
func readEngineRate(ks *keyState, keep func(sample) bool) (engineRate, int, Refusal) {
	var vs, prompts []float64
	var minutes []sample
	for _, name := range ks.podNames() {
		for _, s := range ks.pods[name].samples {
			if !s.timedOK || (keep != nil && !keep(s)) {
				continue
			}
			v, ok := s.timed.engineRate()
			if !ok {
				continue
			}
			vs, prompts = append(vs, v), append(prompts, s.timed.ieff)
			minutes = append(minutes, s)
		}
	}
	n := len(vs)
	if n < MinTimingMinutes {
		return engineRate{}, n, TooFewTimedMinutes
	}
	out := engineRate{vp: median(vs), prompt: meanPrompt(prompts), minutes: n}
	out.lo, out.hi = promptRange(prompts)
	out.whole, out.hit = meanWhole(minutes)
	return out, n, ""
}

// engineRate is the minute's row rate at the request's own work, ranks*x/S
// with S = T/(1 + occ), and whether the minute counts: occ at or above
// PlateauMinOccupancy and every term read above zero.
func (t timedSample) engineRate() (float64, bool) {
	if !(t.occ >= PlateauMinOccupancy) || !finitePositive(t.prefill) || !finitePositive(t.ieff) {
		return 0, false
	}
	v := float64(max(t.ranks, 1)) * t.ieff * (1 + t.occ) / t.prefill
	return v, finitePositive(v)
}

// engineRateFill reads the engine rate, records it on est, and sets V_P from
// it where V_P is refused for want of a queue, or is the served peak of a
// fleet that never queued at or under it (the rule above).
func (est *Estimate) engineRateFill(ks *keyState) {
	er, n, refused := readEngineRate(ks, nil)
	est.VPEngineRateMinutes, est.VPEngineRateRefused = n, refused
	if refused != "" {
		return
	}
	est.VPEngineRate = er.vp
	switch {
	case est.VPRefused == NoPrefillCapacity:
	case est.VPRefused == "" && est.VPLowerBound && est.VPLowerBoundReason == NeverQueued && est.VP <= er.vp:
	default:
		return
	}
	est.VP, est.VPSource, est.VPRefused, est.VPSamples = er.vp, SourceEngineRate, "", er.minutes
	est.VPLowerBound, est.VPLowerBoundReason, est.VPFlooredAtServed = false, "", false
	// Read now, not from an earlier peak in the window (capacity.go).
	est.VPLearnedAt = time.Time{}
	est.VPPromptTokens, est.VPWholePromptTokens, est.VPPromptHitRate = er.prompt, er.whole, er.hit
	est.VPPromptLow, est.VPPromptHigh = er.lo, er.hi
}
