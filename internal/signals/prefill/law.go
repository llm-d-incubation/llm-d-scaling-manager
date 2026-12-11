package prefill

import "time"

// The TTFT fallback's law (whatif.TTFTFallback: the planner answers every
// TTFT, with a band, where the TTFT model would refuse it).
//
// The TTFT model prices a prefill pod from V_P, read under a queue for
// capacity, and from the fixed latency a, read on low-load minutes or from
// the engine's timing (fixed.go, timing.go). A fleet that never queues for
// capacity has only the served peak, a lower bound, and the TTFT model
// refuses every figure priced from it (whatif.Prefill.VPServedOnly); a fleet
// that never runs quiet has no a. Neither is a fleet the planner cannot
// answer for: the engine's own timing of every request still says what a
// request costs a rank at the prompt it computes.
//
// The law is the prefill service line (serviceline.go) read with fewer
// gates: S(x) = s0 + x/V per engine rank, the engine's prefill time over
// the timed minutes inverted for processor sharing, against the computed
// tokens a request. It needs no capacity queue and no low-load minute, and
// s0 stands in for a. It is read wherever the timed minutes are kept
// (Cycle.AFromTiming or Cycle.VPServiceLine), and changes nothing the
// estimate already says: it sits apart (Estimate.Law), and only the TTFT
// fallback reads it.
//
// It is refused with fewer than MinTimingMinutes minutes
// (TooFewTimedMinutes), prompts that do not spread over MinPromptSpread
// (NoPromptSpread), or a slope that is not above zero (NonPositiveSlope), as
// the service line is. A slope whose standard error is above
// MaxVPLineSlopeRelSE of it, which the service line refuses
// (SlopeUncertain), is kept and marked (Law.SlopeUncertain): the fallback's
// band is what carries the error, not a refusal. An intercept below zero,
// which the service line refuses (NonPositiveIntercept), is held at its
// bound: the law is the least-squares line through the origin, marked
// (Law.S0Clamped). A request pays no negative time, and on a family whose
// fixed time is near zero the free fit lands either side of it; refusing
// the one side left the fallback nothing to stand in with there.
//
// With Cycle.LawShortGate (saturation.SwitchPrefillLawShortGate) the law
// alone, never the service line, is read from MinLawMinutesShort minutes,
// marked short (Law.ShortOf, the gate it fell short of), and the fallback's
// band widens by the shortfall (whatif.FallbackEstimate). Minutes whose
// prompts do not spread are then read too, as the line through the origin
// and their mean (Law.SinglePrompt): at the one prompt they ran its
// capacity is what they measured, but s0 is not told apart from the
// tokens' time, so it is read as 0 and a is the overhead alone, a lower
// bound.
//
// The law is the engine's: it moves with the engine, its arguments and the
// prompt's shape, not with the load. So where the minutes kept stop
// identifying it (a stretch whose computed prompts do not spread, most
// often), the last law the key read stands, marked held (Law.Held, from
// Law.HeldAt, with the refusal that held it in Law.HeldBecause), kept past
// Retention as the best peak under a queue is. A key that never read one
// has none, but for want of a spread alone: its minutes of one prompt size
// are then read as the short gate reads them (Law.SinglePrompt), never
// kept as the key's last law, and the fallback prices them at that prompt
// as measured and elsewhere on the split that costs more
// (whatif.SinglePromptBound). The always-answer rule: a fleet that ran one
// prompt size all day measured what a request of it costs.

// SourceFallbackLaw is V_P from the TTFT fallback's law: never set on an
// Estimate the analyzers learn, only on the copy the fallback prices
// (whatif.FallbackEstimate).
const SourceFallbackLaw Source = "ttft-fallback-law"

// Law is the TTFT fallback's per-rank request-time law, S(x) = S0 + x*Slope
// on one engine rank (the rule above).
type Law struct {
	// S0 is the intercept, seconds a request pays a rank whatever its
	// computed tokens; Slope the seconds a computed token on one rank.
	S0, Slope float64
	// SlopeRelSE is the slope's standard error over the slope, and
	// SlopeUncertain says it is above MaxVPLineSlopeRelSE.
	SlopeRelSE     float64
	SlopeUncertain bool
	// Prompt is the minutes' mean computed prompt, PromptLow and
	// PromptHigh their 10th and 90th percentiles, and VP the row's
	// capacity at Prompt, Ranks * Prompt / (S0 + Slope*Prompt), computed
	// tokens a second.
	Prompt, PromptLow, PromptHigh, VP float64
	// Ranks is the fewest engine ranks of a row read; Minutes the timed
	// minutes the law rests on.
	Ranks, Minutes int
	// Overhead is the median, over the minutes that read it, of the
	// engine's TTFT less its prefill time and its queue time: what a
	// request pays on the pod outside both (timing.go). OverheadKnown says
	// one minute read it.
	Overhead      float64
	OverheadKnown bool
	// Refused says why there is no law; "" is a law.
	Refused Refusal
	// S0Clamped says the free fit's intercept was below zero, and S0 is 0
	// on the line through the origin (the rule above).
	S0Clamped bool
	// ShortOf is the gate the minutes fell short of, MinTimingMinutes,
	// where the short gate read the law from fewer (Cycle.LawShortGate);
	// 0 otherwise. SinglePrompt says the minutes' prompts did not spread,
	// so S0 is 0 and the law's a is a lower bound (the rule above).
	ShortOf      int
	SinglePrompt bool
	// Held says the minutes kept read no law (HeldBecause why), and this is
	// the last one the key read, at HeldAt (the rule above).
	Held        bool
	HeldAt      time.Time
	HeldBecause Refusal
}

// FixedLatency is the a the law stands in with: S0, plus the overhead
// where it was read.
func (l Law) FixedLatency() float64 {
	if l.OverheadKnown {
		return l.S0 + l.Overhead
	}
	return l.S0
}

// MinLawMinutesShort is the fewest timed minutes the law is read from with
// Cycle.LawShortGate: a third of MinTimingMinutes, ten one-minute rows, the
// length of one load step of the lab's ladders.
const MinLawMinutesShort = MinTimingMinutes / 3

// fitLaw reads the key's law at now by the rule above: the law of the
// minutes kept, or where they read none, the last the key read, held. short
// is Cycle.LawShortGate.
func fitLaw(ks *keyState, now time.Time, short bool) Law {
	g := lineGates{minMinutes: MinTimingMinutes, clampIntercept: true}
	if short {
		g.minMinutes, g.singlePrompt = MinLawMinutesShort, true
	}
	ln, n, refused, se := fitLine(ks, g)
	single := false
	if refused == NoPromptSpread && !ks.lastLawOK {
		// Answer, never refuse, for want of a spread: with no earlier law
		// to hold, the minutes of one prompt size are read as the line
		// through the origin and their mean, as the short gate reads them.
		// It is not kept as the key's last law: a later spread reads its
		// own, and a later stretch of one size is read afresh.
		g.singlePrompt, single = true, true
		ln, n, refused, se = fitLine(ks, g)
	}
	if refused != "" {
		if !ks.lastLawOK {
			return Law{Minutes: n, Refused: refused}
		}
		held := ks.lastLaw
		held.Held, held.HeldAt, held.HeldBecause = true, ks.lastLawAt, refused
		return held
	}
	l := Law{S0: ln.s0, Slope: ln.slope, SlopeRelSE: se / ln.slope, SlopeUncertain: !(se <= MaxVPLineSlopeRelSE*ln.slope),
		Prompt: ln.prompt, PromptLow: ln.lo, PromptHigh: ln.hi, VP: ln.vp, Ranks: ln.ranks, Minutes: ln.minutes,
		S0Clamped: ln.clamped, SinglePrompt: ln.single}
	if ln.minutes < MinTimingMinutes {
		l.ShortOf = MinTimingMinutes
	}
	var over []float64
	for _, name := range ks.podNames() {
		for _, s := range ks.pods[name].samples {
			if s.timedOK && s.timed.overheadOK {
				over = append(over, s.timed.overhead)
			}
		}
	}
	if len(over) > 0 {
		l.Overhead, l.OverheadKnown = median(over), true
	}
	if !single {
		ks.lastLaw, ks.lastLawAt, ks.lastLawOK = l, now, true
	}
	return l
}
