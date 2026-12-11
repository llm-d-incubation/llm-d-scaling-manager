package whatif

import (
	"fmt"
	"math"
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// The TTFT fallback: a TTFT figure with a band where the TTFT model refuses
// for want of an input it reads only under conditions the fleet never ran
// in. The rule is to answer every TTFT, with a band, never to refuse it
// silently: a refusal becomes the reason for a wider band.
//
// The TTFT model refuses three ways for want of an input, and a fourth
// where an input it has is a bound that may read high:
//
//   - NoPrefillCapacity: V_P is refused, or it is the served peak of a fleet
//     that never queued for capacity (Prefill.VPServedOnly), a lower bound
//     no TTFT is priced from (issue
//     llm-d-incubation/llm-d-scaling-manager#369). A fleet whose waiting is
//     nearly all a tier's deferral, not capacity, is one.
//   - NoFixedLatency: a is refused: too few low-load minutes, and the
//     engine-timing fit refused too.
//   - PastLowerBoundKnee: the rate is at or past a knee priced from a lower
//     bound of V_P.
//   - TargetBelowFloor on a fleet whose V_P is a lower bound, where the
//     caller asks (FallbackPrefill.BelowFloor,
//     slo.SwitchTTFTFallbackBelowFloor): a lower bound of V_P prices the
//     prompt's own work, and so the floor, high, and the floor it refused on
//     is then no measurement of the fleet's.
//
// The fallback prices the same TTFT model, its queue, its own prefill, its
// decode term and its router hop, with the missing input taken from the
// per-rank request-time law (prefill.Law): the engine's own prefill time a
// request against its computed tokens, S(x) = s0 + x/V on one rank, read on
// every timed minute, with no queue and no low-load minute needed. V_P is
// the law's capacity at its prompt, or the served peak where that is
// higher (a pod computes no faster than its capacity, so the true V_P is at
// least what it served); a is s0 plus the overhead outside the engine's
// prefill and queue. Every other input is the model's own.
//
// Either V_P is a lower bound: the law counts a rank as serving one request
// at a time, and an engine that batches prefills serves more. So past the
// fallback's knee no TTFT is priced, as past any lower bound's
// (PastLowerBoundKnee, named in the refusal's detail), and the knee is
// floored at the work the pods served where the caller keeps it.
//
// A figure the fallback prices carries TTFTFallback, the flag of the
// refusal it stands in for (FallbackFor*), and its band (TTFT.Fallback):
// TTFTFallbackBand's factor either side, calibrated on held-out
// development days against the measured streamed TTFT. A rate a pod's
// prefill work at which is above what any pod was seen to serve
// (Estimate.VPServedPeak) is an extrapolation of the law: the figure is
// flagged FallbackAboveServed and the band's upper side widened by the
// ratio of that work to the served peak. A rate answer (RateForTTFT) is
// sized on the band's safe side: the rate whose figure times the band's
// upper factor meets the target. Where no rate meets the target on that
// side (the floor times the factor is above it) but one meets the target
// itself, that rate is the answer, flagged FallbackSafeSideUnmet with a
// band from 0 to it: the floor is tested against the target, not against
// the target over the band's factor, which refused fleets whose floor sat
// under the target.
//
// The law's own pod overhead goes with its a (prefill.Law.Overhead): a is
// s0 plus that overhead, so the fleet's FixedOverhead is the law's, and the
// front law, which prices the pod's time outside its prefill and queue
// itself, takes it out of a once (TTFT.Parts).
//
// Where the TTFT model answers, the fallback is not read: its figures are
// the model's own, unchanged.

// EstimateTTFTFallback is the source of a TTFT figure priced by the TTFT
// fallback.
const EstimateTTFTFallback EstimateSource = "ttft-fallback"

// The flags of a TTFT the fallback priced.
const (
	// TTFTFallback is a TTFT priced by the fallback, with its band
	// (TTFT.Fallback).
	TTFTFallback Flag = "TTFTFallback"
	// FallbackForNoPrefillCapacity, FallbackForNoFixedLatency and
	// FallbackForPastLowerBoundKnee name the refusal the fallback stands in
	// for.
	FallbackForNoPrefillCapacity  Flag = "FallbackForNoPrefillCapacity"
	FallbackForNoFixedLatency     Flag = "FallbackForNoFixedLatency"
	FallbackForPastLowerBoundKnee Flag = "FallbackForPastLowerBoundKnee"
	// FallbackAboveServed is a fallback figure at a rate whose prefill work
	// a pod is above the most any pod was seen to serve: the law is
	// extrapolated, and the band's upper side is widened by the ratio.
	FallbackAboveServed Flag = "FallbackAboveServed"
	// FallbackVPAtServedPeak is a fallback whose V_P is the served peak,
	// above the law's capacity: a lower bound, so the prompt's work and the
	// queue read high.
	FallbackVPAtServedPeak Flag = "FallbackVPAtServedPeak"
	// FallbackSlopeUncertain is a fallback whose law's slope has a standard
	// error above prefill.MaxVPLineSlopeRelSE of it.
	FallbackSlopeUncertain Flag = "FallbackSlopeUncertain"
	// FallbackLawHeld is a fallback on the last law its key read: the
	// minutes kept read none (prefill.Law.Held).
	FallbackLawHeld Flag = "FallbackLawHeld"
	// FallbackForTargetBelowFloor names the refusal the fallback stands in
	// for where the floor was priced from a lower bound of V_P
	// (FallbackPrefill.BelowFloor).
	FallbackForTargetBelowFloor Flag = "FallbackForTargetBelowFloor"
	// FallbackSafeSideUnmet is a fallback rate answer at the target itself:
	// no rate met it on the band's upper side, so the answer's band runs
	// from 0 to it.
	FallbackSafeSideUnmet Flag = "FallbackSafeSideUnmet"
	// FallbackInterceptClamped is a fallback whose law's free intercept was
	// below zero and is held at 0 (prefill.Law.S0Clamped).
	FallbackInterceptClamped Flag = "FallbackInterceptClamped"
	// FallbackLawShort is a fallback whose law rests on fewer timed minutes
	// than the gate (prefill.Law.ShortOf): its band is widened by the
	// shortfall (shortBand).
	FallbackLawShort Flag = "FallbackLawShort"
	// FallbackSinglePrompt is a fallback whose law's minutes ran one
	// prompt size (prefill.Law.SinglePrompt): its a is the pod's overhead
	// alone, and a V_P from the law is priced on the split that costs more
	// off that prompt (SinglePromptBound).
	FallbackSinglePrompt Flag = "FallbackSinglePrompt"
	// FallbackAnchored is a fallback figure or rate whose band's upper side
	// is held against a TTFT measured at the fleet's operating point
	// (FallbackAnchor), not the band's factor alone.
	FallbackAnchored Flag = "FallbackAnchored"
)

// fallbackFor is the flag of each refusal the fallback stands in for.
var fallbackFor = map[Reason]Flag{
	NoPrefillCapacity:  FallbackForNoPrefillCapacity,
	NoFixedLatency:     FallbackForNoFixedLatency,
	PastLowerBoundKnee: FallbackForPastLowerBoundKnee,
	// Only where the caller asks, on a lower bound of V_P (fallbackReason).
	TargetBelowFloor: FallbackForTargetBelowFloor,
}

// TTFTFallbackBand is the band of a TTFT figure the fallback priced,
// calibrated under a pre-registration before it was scored: on the
// development recordings of one P/D fleet where the classic model refused
// every test step (a 50% time split; two never queued for capacity, one had
// no a), the fallback's mean and p90 TTFT against the router's measured
// STREAMED TTFT over each step's window (non-streamed requests are not
// TTFT). The factor is e to the 90th percentile of the absolute log ratio,
// pooled over the three recordings: 714 figures. It reads low on all three,
// a median of 0.71 to 0.80 of what was measured, and the band is not
// re-centred on that. Held out by recording it fell short: the factor from
// the other two held 100%, 46% and 93% of each, and the upper side read
// under the measured p90 on 31% of the held-out p90 figures. So it is
// provisional (ttftFallbackCaveat).
var TTFTFallbackBand = FallbackBand{Factor: 1.57, Coverage: 0.9, Figures: 714, Recordings: 3, Calibration: EstimateCalibratedPooled,
	Of: "streamed TTFT"}

// ttftFallbackCaveat is what a fallback figure's words say of its band.
const ttftFallbackCaveat = "provisional: the fallback read low on the development days, and held out by day its band fell short"

// FallbackPrefill is the TTFT fallback's prefill of a fleet (TTFTFleet.Fallback).
type FallbackPrefill struct {
	// From is the prefill the fallback's estimate gives
	// (FallbackEstimate, PrefillFromEstimate): its V_P and a, and what goes
	// with them, replace the fleet's when the fallback prices
	// (withFallback). The fleet's own replicas, prompt, imbalance and the
	// rest stand, so a caller that prices the fleet at another count prices
	// the fallback at it too.
	From Prefill
	// Refused is the TTFT model's refusal where it refused before any
	// fleet was priced (the estimate refused V_P or a): every figure is
	// then the fallback's. Nil, the model prices first and the fallback
	// stands in where it refuses.
	Refused *Unanswerable
	// ServedVP is the most computed tokens a second a pod was seen to
	// serve (prefill.Estimate.VPServedPeak), 0 not known: past it the law
	// is extrapolated (FallbackAboveServed).
	ServedVP float64
	// Flags are the fallback's own (FallbackVPAtServedPeak,
	// FallbackSlopeUncertain), carried on every figure it prices.
	Flags []Flag
	// Band is the band; the zero band is TTFTFallbackBand.
	Band FallbackBand
	// BelowFloor stands the fallback in for TargetBelowFloor where the
	// fleet's V_P is a lower bound (slo.SwitchTTFTFallbackBelowFloor).
	BelowFloor bool
	// Anchor is the fallback's figure held against a TTFT measured at the
	// fleet's operating point (FallbackAnchor); nil, the band's factor
	// stands at every rate.
	Anchor *FallbackAnchor
}

// FallbackAnchor is a TTFT measured at the fleet's operating point against
// the fallback's own figure there, at the same statistic: the
// anchor-at-the-live-measurement rule. The band's factor is the error of a
// figure no measurement has checked; where one has, the error there is the
// measurement's. So at a pod's prefill work at or under the anchor's, the
// upper side is Ratio; above it the side returns to the band's factor in a
// straight line, reached at twice the anchor's work, where the measurement
// says nothing any more. Above the served peak it widens as before
// (FallbackAboveServed). Where the figure reads high (Ratio under 1), the
// figure itself is held to the measurement (figureScale): scaled by Ratio
// at or under the anchor's work, back to itself at twice it, so at the
// fleet that ran the figure is what was measured and its upper side is the
// figure. Holding the upper side at the figure instead (as before) sized
// every count past the measured point on a figure the measurement had
// refused: replayed on a recorded P/D hour with the SLO at the p95 TTFT
// measured at the 5 prefill pods that ran (figure 1.5 x measured there),
// the plan asked for 15. The anchor is the caller's to measure (the
// planner's bucket, the controller's live cycle); a figure, its verdict and
// the rate sized on it read one model.
type FallbackAnchor struct {
	// Work is the busiest prefill pod's work at the measured point, tokens
	// a second, as aboveServed reads it: rate x prompt x max(f, 1) over the
	// replicas.
	Work float64
	// Ratio is the measured TTFT over the fallback's figure at that point.
	Ratio float64
	// Measured and Rate are the measured TTFT, seconds, and the rate it was
	// measured at, requests a second over the fleet, for the figure's words.
	Measured, Rate float64
}

// AnchorAt is the anchor of a fallback figure t priced at rate on p, the
// fleet measured at that point, against measured, the TTFT measured there
// at the figure's statistic; false where t is no fallback figure or any
// input is not positive and finite.
func AnchorAt(p Prefill, rate float64, t TTFT, measured float64) (FallbackAnchor, bool) {
	if t.Fallback == nil || !(t.Seconds > 0) || !Finite(t.Seconds) || !(measured > 0) || !Finite(measured) {
		return FallbackAnchor{}, false
	}
	w, ok := podWork(p, rate)
	if !ok {
		return FallbackAnchor{}, false
	}
	return FallbackAnchor{Work: w, Ratio: measured / t.Seconds, Measured: measured, Rate: rate}, true
}

// podWork is the busiest prefill pod's work at rate on p, tokens a second;
// false where p carries no replica or prompt.
func podWork(p Prefill, rate float64) (float64, bool) {
	if p.Replicas < 1 || !(p.PromptTokens > 0) || !(rate >= 0) {
		return 0, false
	}
	w := rate * p.PromptTokens * max(p.Imbalance, 1) / float64(p.Replicas)
	return w, Finite(w)
}

// upperFactor is the band's upper factor at rate on p: the band's factor,
// or where an anchor is set its side as FallbackAnchor says, times the
// widening past the served peak (aboveServed).
func (fb FallbackPrefill) upperFactor(p Prefill, rate float64) float64 {
	f, above := fb.band().Factor, fb.aboveServed(p, rate)
	a := fb.Anchor
	if a == nil || !(a.Work > 0) || !(a.Ratio > 0) || !Finite(a.Ratio) {
		return f * above
	}
	base := a.Ratio
	full := max(f, base)
	d, ok := fb.anchorReach(p, rate)
	if !ok {
		return full * above
	}
	return (base + (full-base)*d) * above
}

// anchorReach is how far rate on p is past the anchor's work, from 0 at or
// under it to 1 at twice it; false with no anchor or no pod work.
func (fb FallbackPrefill) anchorReach(p Prefill, rate float64) (float64, bool) {
	a := fb.Anchor
	if a == nil || !(a.Work > 0) {
		return 0, false
	}
	w, ok := podWork(p, rate)
	if !ok {
		return 0, false
	}
	return min(max((w-a.Work)/a.Work, 0), 1), true
}

// figureScale is the factor the fallback's figure at rate on p is held to
// the anchor by (FallbackAnchor): Ratio where it is under 1, at or under the
// anchor's work, back to 1 in a straight line at twice it; 1 with no anchor,
// or one the figure reads at or under.
func (fb FallbackPrefill) figureScale(p Prefill, rate float64) float64 {
	a := fb.Anchor
	if a == nil || !(a.Ratio > 0) || !(a.Ratio < 1) {
		return 1
	}
	d, ok := fb.anchorReach(p, rate)
	if !ok {
		return 1
	}
	return a.Ratio + (1-a.Ratio)*d
}

// TTFTFallbackBasis is what a TTFT the fallback priced rests on.
type TTFTFallbackBasis struct {
	// Refused is the TTFT model's refusal the figure stands in for, and
	// Detail its words.
	Refused Reason
	Detail  string
	// Lo and Hi are the band, in seconds: the figure over Band.Factor, and
	// the figure times HiFactor, Band.Factor widened past the served peak
	// (FallbackAboveServed).
	Lo, Hi   float64
	HiFactor float64
	Band     FallbackBand
	// Anchor is the measurement the upper side is held against, nil where
	// none is (FallbackAnchor).
	Anchor *FallbackAnchor
}

// FallbackEstimate is est with V_P and a taken from its law where est
// refuses them or holds V_P to the served peak of a fleet that never queued
// (the rule above), the flags that go with it, and whether it is a
// fallback: false where est needs none, or has no law to give one. est is
// not changed.
func FallbackEstimate(est prefill.Estimate) (prefill.Estimate, []Flag, bool) {
	law := est.Law
	if law == nil || law.Refused != "" || !(law.VP > 0) || !(law.FixedLatency() > 0) {
		return est, nil, false
	}
	vpMissing := !(est.VP > 0) || est.VPRefused != ""
	// A lower bound (the served peak of a fleet that never queued, or a peak
	// under a queue) is where the model refuses past its knee, or at every
	// rate for the served peak alone.
	lowerBound := !vpMissing && est.VPLowerBound
	aMissing := !(est.A > 0) || est.ARefused != ""
	if !lowerBound && !vpMissing && !aMissing {
		return est, nil, false
	}
	out := est
	var flags []Flag
	if law.SlopeUncertain {
		flags = append(flags, FallbackSlopeUncertain)
	}
	if law.Held {
		flags = append(flags, FallbackLawHeld)
	}
	if law.S0Clamped {
		flags = append(flags, FallbackInterceptClamped)
	}
	if law.ShortOf > 0 {
		flags = append(flags, FallbackLawShort)
	}
	if law.SinglePrompt {
		flags = append(flags, FallbackSinglePrompt)
	}
	if lowerBound || vpMissing {
		out.VPRefused, out.VPSource = "", prefill.SourceFallbackLaw
		if lowerBound && est.VP > law.VP {
			// The pods served more than the law's capacity: the true V_P is
			// at least that, so it stands, a lower bound.
			flags = append(flags, FallbackVPAtServedPeak)
		} else {
			// The law's capacity counts a rank as serving one request at a
			// time; an engine that batches prefills serves more, so it is a
			// lower bound too: past its knee nothing is priced, and the knee
			// is floored at the work the pods served (ServedKneeFloor).
			out.VP, out.VPLowerBound, out.VPLowerBoundReason, out.VPFlooredAtServed = law.VP, true, "", false
			out.VPAboveSlopeBound = false
			out.VPPromptTokens = law.Prompt
			// The prompts V_P was read over are checked only where the
			// estimate reads them (saturation.SwitchPrefillVPPromptCoverage);
			// where it does, they are the law's.
			if est.VPPromptLow > 0 || est.VPPromptHigh > 0 {
				out.VPPromptLow, out.VPPromptHigh = law.PromptLow, law.PromptHigh
			}
			out.VPWholePromptTokens, out.VPPromptHitRate = 0, 0
			out.VPRequestSeconds = law.S0 / float64(max(law.Ranks, 1))
			out.VPSinglePrompt = law.SinglePrompt
		}
	}
	if aMissing {
		out.A, out.ARefused, out.AModel, out.ASlope, out.ACurve = law.FixedLatency(), "", prefill.AModelLinear, law.Slope, 0
		// The law's a holds the pod's overhead: it is the fleet's to take
		// out of a where the front law prices it (the rule above).
		out.AOverhead, out.AOverheadKnown = law.Overhead, law.OverheadKnown
	}
	return out, flags, true
}

// shortBand is b widened for a law that rests on minutes timed minutes,
// short of the gate, the parameter of (prefill.Law.ShortOf): its factor raised to the
// power sqrt(of/minutes), a log-band that widens as a mean's standard error
// does with fewer readings. b where the law is not short.
func shortBand(b FallbackBand, minutes, of int) FallbackBand {
	if of <= 0 || minutes <= 0 || minutes >= of {
		return b
	}
	b.Factor = math.Pow(b.Factor, math.Sqrt(float64(of)/float64(minutes)))
	return b
}

// FallbackFromEstimate is the fleet's fallback from est where it needs one
// (FallbackEstimate). refused is the model's refusal where it refused est
// before a fleet was priced, nil otherwise. False where est needs no
// fallback or has no law.
func FallbackFromEstimate(est prefill.Estimate, refused *Unanswerable) (FallbackPrefill, bool) {
	fb, flags, ok := FallbackEstimate(est)
	if !ok {
		return FallbackPrefill{}, false
	}
	p, u := PrefillFromEstimate(fb)
	if u != nil {
		return FallbackPrefill{}, false
	}
	fp := FallbackPrefill{From: p, Refused: refused, ServedVP: est.VPServedPeak, Flags: flags}
	if l := est.Law; l != nil && l.ShortOf > 0 {
		fp.Band = shortBand(TTFTFallbackBand, l.Minutes, l.ShortOf)
	}
	return fp, true
}

// withFallback is p with V_P and a, and what goes with them, from the
// fallback's prefill from.
func (p Prefill) withFallback(from Prefill) Prefill {
	out := p
	out.VP, out.VPLowerBound, out.VPAboveSlopeBound = from.VP, from.VPLowerBound, from.VPAboveSlopeBound
	out.VPServedOnly, out.VPFromPlateau = false, false
	out.FixedLatency, out.FixedOverhead = from.FixedLatency, from.FixedOverhead
	out.VPPromptTokens, out.VPWholePromptTokens, out.VPPromptHitRate = from.VPPromptTokens, from.VPWholePromptTokens, from.VPPromptHitRate
	out.VPPromptLow, out.VPPromptHigh, out.VPRequestSeconds = from.VPPromptLow, from.VPPromptHigh, from.VPRequestSeconds
	out.VPSinglePrompt = from.VPSinglePrompt
	out.CurveSlope, out.CurveCurvature = from.CurveSlope, from.CurveCurvature
	return out
}

// fallbackFleet is fl with its prefill the fallback's, and no fallback.
// The fallback's V_P is a lower bound either way (FallbackEstimate), so a
// rate past its knee is priced as the fleet prices a lower bound's
// (LowerBoundKneeUnpriced): the fallback never calls a fleet saturated on a
// bound.
func (fl TTFTFleet) fallbackFleet() TTFTFleet {
	out := fl
	out.Prefill = fl.Prefill.withFallback(fl.Fallback.From)
	out.Fallback = nil
	return out
}

// fallbackReason is the refusal r the fallback stands in for, and whether it
// stands in: one of the reasons it answers (fallbackFor), on a fleet with
// a fallback.
func (fl TTFTFleet) fallbackReason(r Result) (Unanswerable, bool) {
	if fl.Fallback == nil {
		return Unanswerable{}, false
	}
	if u := fl.Fallback.Refused; u != nil {
		return *u, true
	}
	u, ok := r.(Unanswerable)
	if !ok {
		return Unanswerable{}, false
	}
	if u.Reason == TargetBelowFloor && (!fl.Fallback.BelowFloor || !fl.Prefill.VPLowerBound) {
		return Unanswerable{}, false
	}
	_, stands := fallbackFor[u.Reason]
	return u, stands
}

// band is the fallback's band, TTFTFallbackBand where it states none.
func (fb FallbackPrefill) band() FallbackBand {
	if fb.Band.Factor > 0 {
		return fb.Band
	}
	return TTFTFallbackBand
}

// aboveServed is the ratio of the busiest pod's prefill work at rate on p to
// the served peak, where it is above 1; 1 otherwise, or not known.
func (fb FallbackPrefill) aboveServed(p Prefill, rate float64) float64 {
	if !(fb.ServedVP > 0) || p.Replicas < 1 || !(p.PromptTokens > 0) {
		return 1
	}
	work := rate * p.PromptTokens * max(p.Imbalance, 1) / float64(p.Replicas)
	if r := work / fb.ServedVP; Finite(r) && r > 1 {
		return r
	}
	return 1
}

// fallbackFlags are the flags of a figure the fallback priced in place of u.
func (fb FallbackPrefill) fallbackFlags(flags []Flag, u Unanswerable) []Flag {
	out := addFlags(slices.Clone(flags), TTFTFallback, fallbackFor[u.Reason])
	return addFlags(out, fb.Flags...)
}

// ttftFallbackAt is TTFTAt on the fallback, in place of the refusal u.
func (fl TTFTFleet) ttftFallbackAt(rate, q float64, u Unanswerable) Result {
	fb := *fl.Fallback
	r := TTFTAt(fl.fallbackFleet(), rate, q)
	t, ok := r.(TTFT)
	if !ok {
		return fallbackRefused(r, u)
	}
	b := fb.band()
	raw := t.Seconds
	hi := fb.upperFactor(fl.Prefill, rate)
	if s := fb.figureScale(fl.Prefill, rate); s < 1 {
		// Held to the measurement: the figure, and its upper side as a
		// factor of it.
		t.Seconds, hi = raw*s, hi/s
		t.Flags = addFlags(t.Flags, FallbackAnchored)
	}
	t.Flags = fb.fallbackFlags(t.Flags, u)
	if fb.aboveServed(fl.Prefill, rate) > 1 {
		t.Flags = addFlags(t.Flags, FallbackAboveServed)
	}
	t.Fallback = &TTFTFallbackBasis{Refused: u.Reason, Detail: u.Detail, Lo: t.Seconds / b.Factor, Hi: t.Seconds * hi, HiFactor: hi, Band: b,
		Anchor: fb.Anchor}
	return t
}

// rateFallback is RateForTTFT on the fallback, in place of the refusal u:
// the rate whose figure at the band's upper factor meets the target, so
// what is sized is the band's safe side.
func (fl TTFTFleet) rateFallback(t TTFTTarget, u Unanswerable) Result {
	fb := *fl.Fallback
	b := fb.band()
	if fb.Anchor != nil {
		return fl.rateFallbackAnchored(t, u)
	}
	safe := t
	safe.Seconds = t.Seconds / b.Factor
	r := RateForTTFT(fl.fallbackFleet(), safe)
	a, ok := r.(Answer)
	if !ok {
		return fl.rateFallbackCentral(t, u, r)
	}
	// Past the served peak the upper side widens (FallbackAboveServed): the
	// rate is held where the widened side still meets the target.
	if w := fb.aboveServed(fl.Prefill, a.Value); w > 1 {
		lo, _ := bisectRate(a.Value, func(rate float64) bool {
			p := TTFTAt(fl.fallbackFleet(), rate, t.Percentile)
			tt, ok := p.(TTFT)
			return ok && tt.Seconds*b.Factor*fb.aboveServed(fl.Prefill, rate) <= t.Seconds
		})
		if !(lo > 0) {
			return fl.rateFallbackCentral(t, u, refuse(TargetBelowFloor,
				fmt.Sprintf("target %.4g s: no rate meets it on the fallback's band's upper side", t.Seconds)))
		}
		a.Value = lo
		a.Flags = addFlags(slices.Clone(a.Flags), FallbackAboveServed)
	}
	a.Flags = fb.fallbackFlags(a.Flags, u)
	return a
}

// rateFallbackAnchored is rateFallback with an anchor (FallbackAnchor): the
// largest rate whose figure times the upper factor there (upperFactor)
// meets the target. The factor moves with the rate, so the rate is bisected
// on it, under the one the figure meets the target at times the anchor's
// least factor: the figure itself, or where it reads high (Ratio under 1)
// the figure held down to the measurement, whose own floor may sit over the
// target where the held one meets it.
func (fl TTFTFleet) rateFallbackAnchored(t TTFTTarget, u Unanswerable) Result {
	fb := *fl.Fallback
	holds := func(rate float64) bool {
		tt, ok := TTFTAt(fl.fallbackFleet(), rate, t.Percentile).(TTFT)
		return ok && tt.Seconds*fb.upperFactor(fl.Prefill, rate) <= t.Seconds
	}
	held := t
	if r := fb.Anchor.Ratio; r < 1 {
		held.Seconds = t.Seconds / r
	}
	c, ok := RateForTTFT(fl.fallbackFleet(), held).(Answer)
	if !ok || !(c.Value > 0) {
		return fl.rateFallbackCentral(t, u, refuse(TargetBelowFloor,
			fmt.Sprintf("target %.4g s: no rate meets it on the fallback", t.Seconds)))
	}
	lo, _ := bisectRate(c.Value, holds)
	if !(lo > 0) {
		return fl.rateFallbackCentral(t, u, refuse(TargetBelowFloor,
			fmt.Sprintf("target %.4g s: no rate meets it on the anchored fallback's upper side", t.Seconds)))
	}
	a := c
	a.Flags = slices.Clone(c.Flags)
	if lo < c.Value {
		a.Value = lo
	}
	if fb.aboveServed(fl.Prefill, a.Value) > 1 {
		a.Flags = addFlags(a.Flags, FallbackAboveServed)
	}
	a.Flags = addFlags(fb.fallbackFlags(a.Flags, u), FallbackAnchored)
	return a
}

// rateFallbackCentral is the fallback's answer where its band's upper side
// meets no rate (r, the fallback's TargetBelowFloor): the rate that meets
// the target itself, flagged FallbackSafeSideUnmet, its band from 0 to it.
// Any other r, or no rate meeting the target either, is the fallback's
// refusal (fallbackRefused).
func (fl TTFTFleet) rateFallbackCentral(t TTFTTarget, u Unanswerable, r Result) Result {
	if f, ok := r.(Unanswerable); !ok || f.Reason != TargetBelowFloor {
		return fallbackRefused(r, u)
	}
	c, ok := RateForTTFT(fl.fallbackFleet(), t).(Answer)
	if !ok || !(c.Value > 0) {
		return fallbackRefused(r, u)
	}
	c.Flags = addFlags(fl.Fallback.fallbackFlags(c.Flags, u), FallbackSafeSideUnmet)
	if fl.Fallback.aboveServed(fl.Prefill, c.Value) > 1 {
		c.Flags = addFlags(c.Flags, FallbackAboveServed)
	}
	c.Band = &Interval{Lo: 0, Hi: c.Value}
	return c
}

// Mark is r, a figure priced on a fleet the fallback priced whole (Refused
// set: the fleet's prefill is the fallback's), with the fallback's flags: a
// knee or an onset read off that prefill is the fallback's too. Any other r
// is returned as it is.
func (fb FallbackPrefill) Mark(r Result) Result {
	a, ok := r.(Answer)
	if !ok || fb.Refused == nil {
		return r
	}
	a.Flags = fb.fallbackFlags(a.Flags, *fb.Refused)
	return a
}

// fallbackRefused is the fallback's own refusal r, standing for the model's
// u: r's reason, with u's named in its detail and flags, so it is never
// silent which refusal it could not stand in for.
func fallbackRefused(r Result, u Unanswerable) Result {
	f, ok := r.(Unanswerable)
	if !ok {
		return r
	}
	f.Detail = fmt.Sprintf("%s (the TTFT fallback, in place of %s: %s)", f.Detail, u.Reason, u.Detail)
	f.Flags = addFlags(slices.Clone(f.Flags), TTFTFallback, fallbackFor[u.Reason])
	return f
}

// FallbackWords is the basis of a fallback figure in words: why the model
// refused, and the band.
func (b TTFTFallbackBasis) FallbackWords() string {
	w := fmt.Sprintf("fallback: the TTFT model refused (%s: %s), so V_P and a are taken from the per-rank request-time law; %s",
		b.Refused, b.Detail, b.Band.Words())
	if b.Band.Calibration != EstimateCalibratedUntested {
		w += "; " + ttftFallbackCaveat
	}
	switch {
	case b.Anchor != nil && Finite(b.HiFactor):
		w += fmt.Sprintf("; the upper side held at x%.2f against the TTFT measured at the operating point, %.3g s at %.3g r/s",
			b.HiFactor, b.Anchor.Measured, b.Anchor.Rate)
	case b.HiFactor > b.Band.Factor && !math.IsInf(b.HiFactor, 0):
		w += fmt.Sprintf("; the upper side widened to x%.2f past the served peak", b.HiFactor)
	}
	return w
}
