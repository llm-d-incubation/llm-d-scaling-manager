package whatif

import (
	"fmt"
	"slices"
	"strings"
)

// Always answer (slo.SwitchAlwaysAnswer, off by default): a rate question the
// model refuses is answered anyway, at its band's safe edge, so a sizer
// reading it asks for more replicas, never fewer. The refusal is not lost:
// its reason is a flag (RefusedReason), with AnsweredRefusal beside it, and
// the band is wider than a priced figure's.
//
//   - TargetBelowFloor, TargetNearFloor: no rate at this count is known to
//     meet the target, so the rate is 0, flagged SLOBelowFloor, its band
//     from 0 to the role's at-least rate. A sizer then reads a larger
//     count; where none answers above 0 it reads none in its search.
//   - Any other refusal where the role has an at-least rate (a knee priced
//     from a lower bound of V_P, the served peak, or a figure already at its
//     own safe edge): that rate over AlwaysAnswerFactor, flagged
//     AtLeastFromKnee, its band from that rate over the factor again to the
//     at-least rate itself.
//   - Nothing known: 0, flagged NothingKnown, its band [0, 0].
//
// An InvalidInput refusal is a usage error, and a TokenGapPercentile one a
// question shape the model does not ask (a percentile of the token gap),
// not a model's gap: each stands (Stands).
//
// A latency the model refuses at a rate is answered by the same rule turned
// over, its safe edge the higher latency (AnswerRefusedLatency).

// AlwaysAnswerFactor is the factor a stood-in rate is held under its role's
// at-least rate by, and its band's lower side under that again: the TTFT
// fallback's calibrated band (TTFTFallbackBand), the widest a rate figure of
// this package carries.
var AlwaysAnswerFactor = TTFTFallbackBand.Factor

const (
	// AnsweredRefusal is a rate the model refused, answered at the band's
	// safe edge (AnswerRefused); the refusal's reason is a flag beside it.
	AnsweredRefusal Flag = "AnsweredRefusal"
	// SLOBelowFloor is a rate of 0 in place of TargetBelowFloor or
	// TargetNearFloor: no rate at this count is known to meet the target.
	SLOBelowFloor Flag = "SLOBelowFloor"
	// AtLeastFromKnee is a rate held under the role's at-least rate by
	// AlwaysAnswerFactor, in place of a refusal.
	AtLeastFromKnee Flag = "AtLeastFromKnee"
	// NothingKnown is a rate of 0 in place of a refusal with no at-least
	// rate to stand on.
	NothingKnown Flag = "NothingKnown"
	// SLOUnmetAtMax is a replica count a sizer answers where no count it
	// searched meets the targets at their safe edges: the largest it tried.
	// The true need is above it.
	SLOUnmetAtMax Flag = "SLOUnmetAtMax"
)

// RefusedReason is the flag naming the refusal an answer stands in for.
func RefusedReason(r Reason) Flag { return Flag(refusedPrefix + string(r)) }

// refusedPrefix is what RefusedReason writes before a reason.
const refusedPrefix = "Refused"

// ReasonOf is the reason f names where f is a RefusedReason flag; ok is
// false for any other flag.
func ReasonOf(f Flag) (r Reason, ok bool) {
	s, ok := strings.CutPrefix(string(f), refusedPrefix)
	if !ok || s == "" {
		return "", false
	}
	return Reason(s), true
}

// Stands reports whether a refusal for r stands with always answer on: an
// input error (InvalidInput) or a question shape the model does not answer
// (TokenGapPercentile). Every other reason is a model's gap, answered.
func Stands(r Reason) bool { return r == InvalidInput || r == TokenGapPercentile }

// AnswerRefused is r where r is not a refusal, or one that Stands; any
// other refusal is answered at its safe edge (see above). atLeast is the
// highest rate the role is known to carry, in the result's unit, 0 where
// none is known. The answer's basis carries atLeast as the TTFT knee where
// ttft is set, so a fleet's operating point reads it.
func AnswerRefused(r Result, atLeast float64, ttft bool) Result {
	u, ok := r.(Unanswerable)
	if !ok || Stands(u.Reason) {
		return r
	}
	if !Finite(atLeast) || atLeast < 0 {
		atLeast = 0
	}
	a := Answer{Flags: addFlags(slices.Clone(u.Flags), AnsweredRefusal, RefusedReason(u.Reason))}
	if ttft {
		a.Basis.TTFT = &TTFTBasis{KneeRate: atLeast}
	}
	switch {
	case u.Reason == TargetNearFloor && u.AtAchievable != nil:
		// A TTFT target at the prefill floor (RateForTargetTTFT): the rate
		// at the least target clear of the floor's band, with its band.
		at := *u.AtAchievable
		a.Value, a.Band, a.Basis = at.Value, at.Band, at.Basis
		if at.Band != nil {
			a.Sensitivity = &Sensitivity{Lo: at.Band.Lo, Hi: at.Band.Hi}
		}
		if ttft && a.Basis.TTFT == nil {
			a.Basis.TTFT = &TTFTBasis{KneeRate: atLeast}
		}
		a.Flags = addFlags(a.Flags, at.Flags...)
	case u.Reason == TargetBelowFloor || u.Reason == TargetNearFloor:
		a.Flags = addFlags(a.Flags, SLOBelowFloor)
		a.Band = &Interval{Lo: 0, Hi: atLeast}
	case atLeast > 0:
		a.Value = atLeast / AlwaysAnswerFactor
		a.Flags = addFlags(a.Flags, AtLeastFromKnee)
		a.Band = &Interval{Lo: a.Value / AlwaysAnswerFactor, Hi: atLeast}
	default:
		a.Flags = addFlags(a.Flags, NothingKnown)
		a.Band = &Interval{}
	}
	return a
}

// KneeHow says how KneeEdge read a knee's safe edge. The zero value is
// KneeRefused: a reading nobody made holds no fleet under any rate.
type KneeHow int

const (
	// KneeRefused is a knee refused for a reason that stands (Stands), or,
	// with always answer off, one with no known safe edge and no rate
	// served to hold it at: no edge, and the refusal is the fleet's.
	KneeRefused KneeHow = iota
	// KneeKnown is a knee answered at a finite positive rate whose band
	// leaves its safe edge known: the edge is SafeEdge's.
	KneeKnown
	// KneeHeldAsRefused is a knee with no known safe edge (KneeRefusal),
	// held as always answer answers its refusal (AnswerRefused) at the rate
	// served: the edge is that answer's safe edge, the rate served over
	// AlwaysAnswerFactor squared; 0 with nothing served, with always answer
	// on only.
	KneeHeldAsRefused
)

// String names h as the package documents it.
func (h KneeHow) String() string {
	switch h {
	case KneeRefused:
		return "KneeRefused"
	case KneeKnown:
		return "KneeKnown"
	case KneeHeldAsRefused:
		return "KneeHeldAsRefused"
	}
	return fmt.Sprintf("KneeHow(%d)", int(h))
}

// KneeRefusal is the refusal a knee k stands for where its safe edge is not
// known: k's own refusal; for an answer in place of one (AnsweredRefusal),
// the refusal it was answered for, at any rate; else NoCapacity, with k's
// flags, for a point that is no finite positive rate or a band whose lower
// edge leaves the edge unknown (SafeEdge). ok is false where k is an answer
// at a known safe edge.
func KneeRefusal(k Result) (u Unanswerable, ok bool) {
	_, _, u, known := readKnee(k)
	return u, !known
}

// FinitePositive reports whether x is a rate a knee can be read at: finite
// and above 0. NaN fails it.
func FinitePositive(x float64) bool { return Finite(x) && x > 0 }

// readKnee reads a knee k once for KneeRefusal and KneeEdge: known says k is
// an answer a at a known safe edge, edge; else u is the refusal k stands
// for.
func readKnee(k Result) (a Answer, edge float64, u Unanswerable, known bool) {
	switch v := k.(type) {
	case Unanswerable:
		return a, 0, v, false
	case Answer:
		switch {
		case v.HasFlag(AnsweredRefusal):
			return a, 0, refusalAnswered(v), false
		case !FinitePositive(v.Value):
			return a, 0, Unanswerable{Reason: NoCapacity, Flags: slices.Clone(v.Flags),
				Detail: fmt.Sprintf("the knee reads %g r/s, no finite positive rate: its safe edge is not known", v.Value)}, false
		}
		if e, ok := SafeEdge(v.Value, v.Band); ok {
			return v, e, u, true
		}
		return a, 0, Unanswerable{Reason: NoCapacity, Flags: slices.Clone(v.Flags),
			Detail: fmt.Sprintf("the knee's band has its lower edge at %g r/s, its point at %.4g r/s: its safe edge is not known", v.Band.Lo, v.Value)}, false
	}
	return a, 0, Unanswerable{Reason: NoCapacity, Detail: "no knee is priced: its safe edge is not known"}, false
}

// refusalAnswered is the refusal a, flagged AnsweredRefusal, was answered
// for (AnswerRefused): its reason from the last RefusedReason flag
// (ReasonOf; NoCapacity with none), and the flags the answer added taken
// off.
func refusalAnswered(a Answer) Unanswerable {
	u := Unanswerable{Reason: NoCapacity, Detail: "the knee is answered in place of a refusal: its safe edge is not known"}
	reason := Flag("")
	for _, f := range a.Flags {
		if r, ok := ReasonOf(f); ok {
			u.Reason, reason = r, f
		}
	}
	for _, f := range a.Flags {
		switch f {
		case AnsweredRefusal, reason, SLOBelowFloor, AtLeastFromKnee, NothingKnown:
			continue
		}
		u.Flags = append(u.Flags, f)
	}
	return u
}

// RefusalAnswered is the refusal a, an answer always answer gave in its
// place (flagged AnsweredRefusal), was answered for: its reason (ReasonOf;
// NoCapacity with none) and a's flags less the ones AnswerRefused added.
// ok is false where a stands in for no refusal.
func RefusalAnswered(a Answer) (u Unanswerable, ok bool) {
	if !a.HasFlag(AnsweredRefusal) {
		return u, false
	}
	u = refusalAnswered(a)
	u.Detail = "answered in place of this refusal (always answer)"
	return u, true
}

// KneeReading is a knee as KneeEdge reads it: the rate it holds a fleet
// under and how that rate was read.
type KneeReading struct {
	// Edge is the rate the knee holds a fleet under, before headroom: its
	// safe edge, or the safe edge of the answer standing in for its
	// refusal; 0 with KneeRefused.
	Edge float64
	// How says which of those Edge is.
	How KneeHow
	// Answer is what Edge is read off: the knee itself with KneeKnown, the
	// answer standing in for its refusal with KneeHeldAsRefused; nil with
	// KneeRefused.
	Answer *Answer
	// Refusal is the refusal the knee stands for (KneeRefusal), with
	// KneeHeldAsRefused and KneeRefused; with KneeRefused it is the
	// fleet's. nil with KneeKnown.
	Refusal *Unanswerable
}

// HoldsRate says r holds a fleet under a rate above 0: a knee read at its
// safe edge, or held as refused at the rate served, with the answer Edge is
// read off, at a finite positive Edge. KneeEdge gives no NaN or infinite
// Edge (SafeEdge reads a band's lower edge only where it is finite and
// positive, and AnswerRefused reads a rate served that is not finite as
// 0); a reading made by hand may, and holds no rate.
func (r KneeReading) HoldsRate() bool {
	return r.How != KneeRefused && r.Answer != nil && FinitePositive(r.Edge)
}

// KneeEdge reads a knee k for the rate it holds a fleet under: k's safe
// edge (SafeEdge) where it is known; else k's refusal (KneeRefusal)
// answered at served, the rate the role was measured to serve (0 with
// none), at that answer's safe edge: served over AlwaysAnswerFactor
// squared. A refusal that stands (Stands) has no edge.
//
// With nothing served that edge is 0, and always (slo.SwitchAlwaysAnswer)
// decides it: on, the knee is held at 0, flagged NothingKnown, as always
// answer answers a refusal with nothing known; off, it is refused
// (KneeRefused) for the refusal it stands for, since a rate of 0 in place
// of a refusal is always answer's to give.
//
// It is the one rule both the capacity planner's fleet limit and the
// plan's operating-point cap read decode's knee by, so that they cannot
// disagree on it.
func KneeEdge(k Result, served float64, always bool) KneeReading {
	a, e, u, known := readKnee(k)
	if known {
		return KneeReading{Edge: e, How: KneeKnown, Answer: &a}
	}
	held, ok := AnswerRefused(u, served, false).(Answer)
	if !ok {
		return KneeReading{How: KneeRefused, Refusal: &u}
	}
	// SafeEdge is 0 where the held answer's band reaches 0: nothing served.
	e, _ = SafeEdge(held.Value, held.Band)
	if e == 0 && !always {
		u.Detail += "; no rate was served to hold it at"
		return KneeReading{How: KneeRefused, Refusal: &u}
	}
	return KneeReading{Edge: e, How: KneeHeldAsRefused, Answer: &held, Refusal: &u}
}

// UnboundedLatency is the latency, in seconds, an answer stands at where
// nothing bounds it from above (AnswerRefusedLatency): about eleven days,
// past every target, and finite, so that it can be written on the wire.
const UnboundedLatency = 1e6

const (
	// LatencyAtLeast is a latency answered from the latency the model
	// prices at a lower rate (AtLeastLatency), a lower bound of the one
	// refused, since a latency rises with the rate.
	LatencyAtLeast Flag = "LatencyAtLeast"
	// LatencyUnbounded is a latency answered at UnboundedLatency: past the
	// role's capacity, or with nothing known.
	LatencyUnbounded Flag = "LatencyUnbounded"
)

// PastCapacity reports whether r is a refusal of a rate past what the role
// serves: a latency there has no upper bound.
func PastCapacity(r Reason) bool {
	switch r {
	case Saturated, AboveDecodeOnset, PastLowerBoundKnee, NoCapacity, NoBatchCap, TooManySlots, KVBelowContext:
		return true
	}
	return false
}

// AnswerRefusedLatency is r where r is not a refusal, or an InvalidInput
// one; any other refusal of a latency is answered at its safe edge, the
// higher latency, flagged AnsweredRefusal and Refused<Reason>. atLeast is a
// latency the role is known to reach at the rate (AtLeastLatency), 0 where
// none is known.
//
//   - Past capacity (PastCapacity): UnboundedLatency, flagged
//     LatencyUnbounded, its band from atLeast to UnboundedLatency.
//   - Any other refusal with atLeast: atLeast times AlwaysAnswerFactor,
//     flagged LatencyAtLeast, its band from atLeast to that times the factor
//     again; the rate rule (AnswerRefused) mirrored.
//   - Nothing known: UnboundedLatency, flagged NothingKnown and
//     LatencyUnbounded, its band from 0.
//
// With ttft the answer is a TTFT whose Fallback holds the band and the
// refusal, as the TTFT fallback's figure does; else an Answer with a Band.
func AnswerRefusedLatency(r Result, atLeast float64, ttft bool) Result {
	u, ok := r.(Unanswerable)
	if !ok || Stands(u.Reason) {
		return r
	}
	if !Finite(atLeast) || atLeast < 0 {
		atLeast = 0
	}
	flags := addFlags(slices.Clone(u.Flags), AnsweredRefusal, RefusedReason(u.Reason))
	var v float64
	var band Interval
	switch {
	case PastCapacity(u.Reason):
		v, band = UnboundedLatency, Interval{Lo: min(atLeast, UnboundedLatency), Hi: UnboundedLatency}
		flags = addFlags(flags, LatencyUnbounded)
		if atLeast > 0 {
			flags = addFlags(flags, LatencyAtLeast)
		}
	case atLeast > 0:
		v = min(atLeast*AlwaysAnswerFactor, UnboundedLatency)
		band = Interval{Lo: atLeast, Hi: min(v*AlwaysAnswerFactor, UnboundedLatency)}
		flags = addFlags(flags, LatencyAtLeast)
	default:
		v, band = UnboundedLatency, Interval{Hi: UnboundedLatency}
		flags = addFlags(flags, NothingKnown, LatencyUnbounded)
	}
	if !ttft {
		return Answer{Value: v, Flags: flags, Band: &band}
	}
	hi := 0.0
	if v > 0 {
		hi = band.Hi / v
	}
	return TTFT{Seconds: v, Independent: v, Flags: flags, Fallback: &TTFTFallbackBasis{Refused: u.Reason, Detail: u.Detail,
		Lo: band.Lo, Hi: band.Hi, HiFactor: hi, Band: TTFTFallbackBand}}
}

// atLeastSteps and atLeastStep are AtLeastLatency's descent: at most this
// many rates, each this share of the one before.
const (
	atLeastSteps = 30
	atLeastStep  = 0.8
)

// AtLeastLatency is the latency price gives at the highest rate under rate,
// down by atLeastStep a step, that it answers: a lower bound of the latency
// at rate, since a latency rises with the rate. 0 where none answers, or
// rate is not above 0.
func AtLeastLatency(price func(rate float64) Result, rate float64) float64 {
	if !(rate > 0) || !Finite(rate) {
		return 0
	}
	x := rate
	for range atLeastSteps {
		x *= atLeastStep
		switch v := price(x).(type) {
		case Answer:
			if Finite(v.Value) && v.Value > 0 {
				return v.Value
			}
		case TTFT:
			if Finite(v.Seconds) && v.Seconds > 0 {
				return v.Seconds
			}
		}
	}
	return 0
}

// refusalHalvings is how many times KneeLatency halves the gap between the
// highest rate priced and the lowest refused above it to find where the
// model's refusal starts: 20 halvings leave under a millionth of the gap.
const refusalHalvings = 20

// KneeLatency is a lower bound of the latency at rate, a rate the model
// refused past capacity, and the rate it is read at. It is the latency
// price gives at edge, the lower of knee (the fleet's knee) and
// atLeastStep times the rate at which the refusal starts (found by
// AtLeastLatency's descent from rate, then halving the gap); where price
// refuses edge, the first rate a descent from edge prices. A latency rises
// with the rate, so it is a lower bound of the latency at rate.
//
// It is not read near where the refusal starts: just under a refusal
// priced from a lower bound of capacity (PastLowerBoundKnee) the queue term
// grows without bound (1e10 s on a client recording), and a bound read there
// with it. A knee that is the refusal's own rate, or one recovered a hair
// under it, would read there, so the edge is never above atLeastStep of
// the refusal. A refusal answered at its safe edge (AnsweredRefusal) and a
// latency at or past UnboundedLatency are no answer here (PricedLatency).
// 0, 0 where none answers.
func KneeLatency(price func(rate float64) Result, rate, knee float64) (latency, at float64) {
	if !(rate > 0) || !Finite(rate) {
		return 0, 0
	}
	lo, hi := 0.0, rate
	for x, i := rate, 0; i < atLeastSteps; i++ {
		x *= atLeastStep
		if PricedLatency(price(x)) > 0 {
			lo = x
			break
		}
		hi = x
	}
	if !(lo > 0) {
		return 0, 0
	}
	for range refusalHalvings {
		m := lo + (hi-lo)/2
		if PricedLatency(price(m)) > 0 {
			lo = m
		} else {
			hi = m
		}
	}
	edge := atLeastStep * hi
	if knee > 0 && Finite(knee) && knee < edge {
		edge = knee
	}
	if v := PricedLatency(price(edge)); v > 0 {
		return v, edge
	}
	for x, i := edge, 0; i < atLeastSteps; i++ {
		x *= atLeastStep
		if v := PricedLatency(price(x)); v > 0 {
			return v, x
		}
	}
	return 0, 0
}

// PricedLatency is r's latency where the model priced it, 0 where it
// refused it, answered the refusal at its safe edge, or read no latency
// above 0 and under UnboundedLatency.
func PricedLatency(r Result) float64 {
	switch v := r.(type) {
	case Answer:
		if Finite(v.Value) && v.Value > 0 && v.Value < UnboundedLatency && !slices.Contains(v.Flags, AnsweredRefusal) {
			return v.Value
		}
	case TTFT:
		if Finite(v.Seconds) && v.Seconds > 0 && v.Seconds < UnboundedLatency && !slices.Contains(v.Flags, AnsweredRefusal) {
			return v.Seconds
		}
	}
	return 0
}

// AtLeastKneeRate is the prefill role's at-least rate on fl, in requests
// per second: its pods' V_P (else the fallback's, else the fallback's
// served peak) over the busiest pod's prompt work, 0 where neither is known.
func (fl TTFTFleet) AtLeastKneeRate() float64 {
	p := fl.Prefill
	vp := p.VP
	if !(vp > 0) && fl.Fallback != nil {
		vp = fl.Fallback.From.VP
		if !(vp > 0) {
			vp = fl.Fallback.ServedVP
		}
	}
	if !(vp > 0) || p.Replicas < 1 || !(p.PromptTokens > 0) {
		return 0
	}
	r := float64(p.Replicas) * vp / (p.PromptTokens * max(p.Imbalance, 1))
	if !Finite(r) {
		return 0
	}
	return r
}
