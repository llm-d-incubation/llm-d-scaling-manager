package whatif

import (
	"fmt"
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// MaterialPrefixHitShare is the share of the whole prompt a prefix cache must
// spare for DecodeTermPrefixHits: D is fitted on the whole prompt, which the KV
// pull moves, and priced at E[I_eff]. Stated, not measured: no committed run has
// prefix hits.
const MaterialPrefixHitShare = 0.1

// PromptLine is a term in the prompt, Base + PerToken*I, in seconds. With
// HeldPromptTokens the prompts it was read at could not separate the two, so
// Base stands for the whole term at that prompt and is priced as
// DecodeTTFT.at is: held for a shorter prompt and scaled up for a longer one.
// Both read high.
type PromptLine struct {
	Base, PerToken, HeldPromptTokens float64
}

// split is the line at a prompt of i tokens, as a fixed part and a part per
// token: the second goes in the request's own latency, as T_xfer does, so it
// follows the prompt's quantile.
func (l PromptLine) split(i float64) (fixed, perToken float64) {
	if l.HeldPromptTokens > 0 {
		if i > l.HeldPromptTokens {
			return 0, l.Base / l.HeldPromptTokens
		}
		return l.Base, 0
	}
	return l.Base, l.PerToken
}

// DecodeTerm is decode's part of a TTFT on a decode line
// (docs/proposals/slo-capacity-planner-ttft.md, "As built: the decode term"),
// in place of T_xfer + ITL(k):
//
//	D(I, ITL) + R = Engine(I) + PerStep*max(ITL(k) - FromITL, 0) + Hop(I)
//
// ITL(k) is the line at the fill the rate runs at, with no clamp to the band.
// No published figure falls under the old sum's own, on any path (the
// headline, the floor, Independent and Pooled): where one would, the old sum
// stands, and on the headline or the floor it is flagged DecodeTermFloored.
// TermFromEstimate builds the term from what the variant learned, flagged when
// assumed.
type DecodeTerm struct {
	// Engine is D at no step time, and PerStep its seconds of TTFT per second
	// of ITL. FromITL is 0 on a fit. On a measured D held at the ITL it was
	// measured at, FromITL is that ITL: only a step time above it adds.
	Engine           PromptLine
	PerStep, FromITL float64
	// Hop is R, the router's mean less the engines'.
	Hop PromptLine
	// StepAssumed is a D with no fit: Engine is the decode engine's TTFT on
	// quiet rows and PerStep AssumedDecodeStepSlope. EngineOmitted is no D at
	// all: the old sum stands for it.
	StepAssumed, EngineOmitted bool
	// StepTokens is the tokens a step emitted on the speculating row a
	// StepAssumed D is held from, its ITL read per token
	// (prefill.HeldDecode.StepTokens), or on a StepLaw D's rows where its line
	// is per token (prefill.StepLawFit.StepTokens); 0 for any other D.
	StepTokens float64
	// StepLaw is a D that is the decode step law (prefill.StepLawFit):
	// Engine is x0 + x1*P, learned on this deployment, and StepCount is k, the
	// steps a request waits before its first token, priced on the step time
	// at the load (termPlan.stepTime). PerStep is k per second of the line,
	// k*StepTokens where the line is per token. StepCountPrior says k is
	// prefill.StepCountPrior, which no deployment has moved.
	StepLaw, StepCountPrior bool
	StepCount               float64
	// HopAssumed is an R not learned: AssumedRouterHopSeconds, or the
	// operator's.
	HopAssumed bool
	// HopFromWindowMeans is an R learned on its router windows' means
	// (prefill.HopFit.FromWindowMeans), for the caller to name its source.
	HopFromWindowMeans bool
	// HopFromRest is an R that is the router's learned rest
	// (prefill.RestFit, read on every router window) where no hop fit
	// stands, ahead of AssumedRouterHopSeconds: the router's mean less both engines' at its forgetting
	// level, plus its request processing per prompt token. It is priced as
	// one constant at the question's prompt, outside every queue, and
	// flagged RouterRestLearned.
	HopFromRest bool
	// RestFit is the rest as learned, with HopFromRest; zero otherwise. Its
	// Share and OutputTokens price the non-streamed requests: a share s
	// whose first byte waits for their whole generation, O tokens at the
	// decode line's ITL at the fill (ttftPlan.priceOne).
	RestFit prefill.RestFit
	// StreamSplit prices the requests sent with no stream apart from the
	// TTFT (ttft_nonstreamed.go, slo.SwitchTTFTStreamSplit): RestFit's share
	// is never mixed into the TTFT, which is the streamed requests' alone,
	// and StreamMix prices their end-to-end time beside it
	// (TTFT.NonStreamed). Off, as before: a coordinator's share is mixed in.
	StreamSplit bool
	// StreamMix is the non-streamed share and output length as learned
	// (prefill.DecodeTermEstimate.StreamMix), read with StreamSplit only.
	StreamMix prefill.StreamMixFit
	// PromptSlope is the rest's prompt-linear steps per whole-prompt token
	// (prefill.RestFit.PromptSlope), read whether or not a rest level
	// stands: with Prefill.V3 each request's whole prompt prices it apart
	// from the mean's (ttft_v3.go). 0 with no rest window.
	PromptSlope float64
	// EngineRefused and HopRefused are why no fit stands; "" with one.
	EngineRefused, HopRefused prefill.Refusal
	// WholePromptTokens is the decode rows' mean whole prompt: well above the
	// E[I_eff] priced, D reads low (DecodeTermPrefixHits). 0 is unread.
	WholePromptTokens float64
}

// TermFromEstimate is the term a decode variant supports. D is the fit; with
// none, the decode engine's TTFT on the window's quiet rows, held, climbing from
// the ITL it was read at by AssumedDecodeStepSlope, flagged
// DecodeStepSlopeAssumed; with no quiet row, omitted, flagged DecodeTermOmitted.
// A row held from a speculating row with its ITL read per token
// (prefill.HeldDecode.StepTokens) climbs by AssumedDecodeStepSlope per second
// of its step, StepTokens times its time per token: the slope is in TTFT per
// step time, and the line it is read on is per token.
// Busy rows are never held: their TTFT holds the slot wait the model prices
// apart as W_decode, and a load the question may not ask about. R is the fit, or
// else AssumedRouterHopSeconds, flagged RouterHopAssumed. An unknown input takes
// the value that asks for more, and is flagged, as the callers' other inputs do
// (slo.ttftFleet); each refusal travels with the term, for the caller to name.
func TermFromEstimate(est prefill.DecodeTermEstimate) DecodeTerm {
	t := DecodeTerm{WholePromptTokens: est.WholePromptTokens, StreamMix: est.StreamMix}
	switch f, h, l := est.Decode, est.Held, est.StepLaw; {
	case l.Refused == "" && l.StepCount > 0:
		// The step law stands ahead of both: its k is pooled, so it needs no
		// load spread on this deployment, and its x1 is the transfer.
		t.Engine = PromptLine{Base: l.Base, PerToken: l.PerToken, HeldPromptTokens: l.HeldPromptTokens}
		t.StepLaw, t.StepCount, t.StepCountPrior = true, l.StepCount, l.StepCountFromPrior
		t.PerStep = l.StepCount
		if l.StepTokens > 1 {
			t.PerStep, t.StepTokens = l.StepCount*l.StepTokens, l.StepTokens
		}
	case f.Refused == "" && f.PerStep > 0:
		t.Engine = PromptLine{Base: f.Base, PerToken: f.PerToken, HeldPromptTokens: f.HeldPromptTokens}
		t.PerStep = f.PerStep
	case h.Seconds > 0 && h.PromptTokens >= MinDecodeTTFTPrompt:
		t.Engine = PromptLine{Base: h.Seconds, HeldPromptTokens: h.PromptTokens}
		t.PerStep, t.FromITL, t.StepAssumed = AssumedDecodeStepSlope, h.ITLSeconds, true
		if h.StepTokens > 1 {
			t.PerStep, t.StepTokens = AssumedDecodeStepSlope*h.StepTokens, h.StepTokens
		}
		t.EngineRefused = refusalOf(f.Refused, prefill.TooFewDecodeMinutes)
	default:
		t.EngineOmitted = true
		t.EngineRefused = refusalOf(f.Refused, prefill.TooFewDecodeMinutes)
	}
	if h := est.Hop; h.Refused == "" && h.Windows > 0 {
		t.Hop = PromptLine{Base: h.Base, PerToken: h.PerToken, HeldPromptTokens: h.HeldPromptTokens}
		t.HopFromWindowMeans = h.FromWindowMeans
	} else if r := est.Rest; r.Set() {
		t.Hop, t.HopFromRest, t.RestFit = PromptLine{Base: r.Level, PerToken: r.PerToken}, true, r
		t.HopRefused = refusalOf(h.Refused, prefill.NoRouterMean)
	} else {
		t.Hop, t.HopAssumed = PromptLine{Base: AssumedRouterHopSeconds}, true
		t.HopRefused = refusalOf(h.Refused, prefill.NoRouterMean)
	}
	t.PromptSlope = est.Rest.PromptSlope
	return t
}

// refusalOf is r, or fallback where no window gave one.
func refusalOf(r, fallback prefill.Refusal) prefill.Refusal {
	if r == "" {
		return fallback
	}
	return r
}

// HopAt is R at a prompt of i tokens, as the decode term prices it: its
// fixed part and its per-token part at i (PromptLine.split).
func (t DecodeTerm) HopAt(i float64) float64 {
	fixed, perToken := t.Hop.split(i)
	return fixed + perToken*i
}

// check refuses a term with a figure no reading gives.
func (t DecodeTerm) check() *Unanswerable {
	for _, x := range []float64{t.Engine.Base, t.Engine.PerToken, t.Engine.HeldPromptTokens, t.Hop.Base, t.Hop.PerToken,
		t.Hop.HeldPromptTokens, t.PerStep, t.FromITL, t.WholePromptTokens, t.StepTokens} {
		if !Finite(x) {
			u := refuse(InvalidInput, fmt.Sprintf("decode term %+v", t))
			return &u
		}
	}
	if t.PerStep < 0 || t.FromITL < 0 || t.StepCount < 0 || !Finite(t.StepCount) || t.Engine.PerToken < 0 || t.Hop.PerToken < 0 ||
		t.Engine.HeldPromptTokens < 0 || t.Hop.HeldPromptTokens < 0 || t.WholePromptTokens < 0 || t.StepTokens < 0 {
		u := refuse(InvalidInput, fmt.Sprintf("decode term %+v", t))
		return &u
	}
	return nil
}

// withoutAssumed is the term with every assumed part taken out: an assumed hop
// to none, an assumed D to the old sum. False when nothing in it is assumed.
func (t DecodeTerm) withoutAssumed() (DecodeTerm, bool) {
	if !t.HopAssumed && !t.StepAssumed {
		return t, false
	}
	if t.HopAssumed {
		t.Hop, t.HopAssumed = PromptLine{}, false
	}
	if t.StepAssumed {
		t.Engine, t.PerStep, t.FromITL, t.StepTokens = PromptLine{}, 0, 0, 0
		t.StepAssumed, t.EngineOmitted = false, true
	}
	return t, true
}

// WithoutAssumedTerms is the fleet with the decode term's assumed parts taken
// out, and whether it has any: what a caller compares an answer against to say
// that an assumed term alone decided it.
func WithoutAssumedTerms(fl TTFTFleet) (TTFTFleet, bool) {
	if fl.DecodeTerm == nil {
		return fl, false
	}
	t, ok := fl.DecodeTerm.withoutAssumed()
	fl.DecodeTerm = &t
	return fl, ok
}

// termPlan is a checked term at the question's prompt.
type termPlan struct {
	// engine and hop are the fixed parts, seconds.
	engine, hop float64
	// perStep is TTFT seconds per second of stepTime; fromITL is in the
	// line's units.
	perStep float64
	fromITL float64
	// stepTokens is the tokens a step emits where the line is per token and D
	// is the step law; 1 otherwise, where perStep already reads the line.
	stepTokens float64
	// omitted is no D at all: the step is the old sum's own first step.
	omitted bool
	// oldTransfer is the T_xfer per token of the old sum, which floors the
	// priced figure.
	oldTransfer float64
	// nsShare and nsOut are the non-streamed share and its output tokens
	// (DecodeTerm.RestFit), 0 with no rest.
	nsShare, nsOut float64
}

// termOn fits the term to the plan's prompt, moves the per-token parts to the
// own latency and raises the term's flags.
func termOn(t DecodeTerm, pf *prefillPlan) *termPlan {
	i := pf.p.PromptTokens
	engine, engineToken := t.EngineAt(i, pf.pull)
	hop, hopToken := t.Hop.split(i)
	if t.HopFromRest {
		// The rest is a constant shift at the question's prompt: no part of
		// it is a prompt's own work, which a queue would stretch.
		hop, hopToken = max(hop+hopToken*i, 0), 0
	}
	tp := &termPlan{engine: engine, hop: hop, perStep: t.PerStep, fromITL: t.FromITL, stepTokens: 1, omitted: t.EngineOmitted,
		oldTransfer: pf.xfer}
	if t.StepLaw {
		tp.perStep = t.StepCount
		tp.stepTokens = max(t.StepTokens, 1)
	}
	if t.HopFromRest && !t.StreamSplit && t.RestFit.Share > 0 && t.RestFit.OutputTokens > 0 {
		tp.nsShare, tp.nsOut = min(t.RestFit.Share, 1), t.RestFit.OutputTokens
	}
	if t.EngineOmitted {
		pf.xfer += hopToken
	} else {
		// With the pull its own stage, it is priced there and in the own
		// time beside D net of it.
		pf.xfer = engineToken + hopToken + pf.pull
		pf.flags = slices.DeleteFunc(pf.flags, func(f Flag) bool { return f == TransferOmitted })
	}
	pf.setVP(pf.vp)
	switch {
	case t.EngineOmitted:
		pf.flags = append(pf.flags, DecodeTermOmitted)
	case t.StepAssumed:
		pf.flags = append(pf.flags, DecodeStepSlopeAssumed)
	case t.StepLaw:
		pf.flags = append(pf.flags, DecodeTermStepLaw)
		if t.StepCountPrior {
			pf.flags = append(pf.flags, DecodeStepCountPrior)
		}
	}
	if t.HopAssumed {
		pf.flags = append(pf.flags, RouterHopAssumed)
	}
	if t.HopFromRest {
		pf.flags = append(pf.flags, RouterRestLearned)
	}
	if !t.EngineOmitted && i < (1-MaterialPrefixHitShare)*t.WholePromptTokens {
		pf.flags = append(pf.flags, DecodeTermPrefixHits)
	}
	return tp
}

// EngineAt is D's fixed and per-token parts as priced at a prompt of i
// tokens, with the KV pull priced as its own stage at pull seconds a token
// (TTFTFleet.ProcessorSharing with a decode line; 0 otherwise): the fit read
// at i, net of the pull (netOfPull) unless D is omitted.
func (t DecodeTerm) EngineAt(i, pull float64) (fixed, perToken float64) {
	fixed, perToken = t.Engine.split(i)
	if !t.EngineOmitted && pull > 0 {
		fixed, perToken = netOfPull(fixed, perToken, pull, i)
	}
	return fixed, perToken
}

// netOfPull is D's fixed and per-token parts at a prompt of i tokens with the
// KV pull, pull seconds a token, taken out: D is the decode engine's TTFT, the
// pull inside it, fitted on windows whose pull was measured as it ran, so with
// the pull priced as its own processor-sharing stage (TTFTFleet.ProcessorSharing)
// D keeps only the rest. The pull comes out of the per-token part, and what
// that part cannot hold out of the fixed one (a held D has no per-token part);
// the step term is not touched.
func netOfPull(fixed, perToken, pull, i float64) (float64, float64) {
	if perToken >= pull {
		return fixed, perToken - pull
	}
	return fixed - (pull-perToken)*i, 0
}

// stepTime is the decode step time where the line reads itl: the line's
// figure times the tokens a step emits where D is the step law and the line is
// per token, the line's figure otherwise. Every step time the term prices is
// read here.
func (t termPlan) stepTime(itl float64) float64 {
	return itl * max(t.stepTokens, 1)
}

// at is the term's D and R at step time itl, the line at the actual fill.
// oldStep is the line at the clamped fill, which an omitted D prices.
func (t termPlan) at(itl, oldStep float64) (engine, hop float64) {
	engine = t.engine + t.perStep*max(t.stepTime(itl)-t.fromITL, 0)
	if t.omitted {
		engine = oldStep
	}
	return max(engine, 0), max(t.hop, 0)
}

// floorFlags are the flags that say what a floor rests on, the decode term and
// the prompt's own prefill: a refusal keeps them. Nothing that sets only a wait
// is here: a floor has none.
var floorFlags = []Flag{DecodeTermOmitted, DecodeStepSlopeAssumed, DecodeTermStepLaw, DecodeStepCountPrior, RouterHopAssumed, RouterRestLearned, DecodeTermFloored, DecodeTermPrefixHits,
	AssumedVP, VPLowerBound, VPAboveSlopeBound, VPFromPlateau, ExperimentalTTFT, VPScaledToPrompt, VPShapeMoved, VPPromptNotCovered,
	AssumedPromptSpread}

// belowFloor is the refusal of a target at or under the floor, with the floor's
// flags. Where the term's assumed parts alone put the floor over the target, it
// says so (Unanswerable.AssumedTermDecides): that is no reading of the fleet.
func (pl ttftPlan) belowFloor(fl TTFTFleet, t TTFTTarget, detail string, raised []Flag) Unanswerable {
	u := refuse(TargetBelowFloor, detail)
	for _, f := range floorFlags {
		if slices.Contains(pl.flags, f) || slices.Contains(raised, f) {
			u.Flags = append(u.Flags, f)
		}
	}
	if d := fl.DecodeTerm; d != nil && d.HopFromRest {
		// The rest is not load-driven: no replica count buys it down.
		u.Detail += fmt.Sprintf("; %.4g s of the floor is the router's rest outside both engines, which no replica count changes",
			max(d.Hop.Base+d.Hop.PerToken*pl.pf.p.PromptTokens, 0))
	}
	plain, ok := WithoutAssumedTerms(fl)
	if !ok {
		return u
	}
	p, bad := plain.plan()
	if bad != nil {
		return u
	}
	zero := p.price(0, t.Percentile, true, false)
	if zero.u == nil && zero.out.Floor < t.Seconds {
		u.AssumedTermDecides = true
		u.Detail += fmt.Sprintf("; an assumed term decides this: without it the floor is %.4g s", zero.out.Floor)
	}
	return u
}
