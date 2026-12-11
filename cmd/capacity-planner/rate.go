package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// rateAnswer is question 1's answer for one decode variant: with no TPOT
// asked, result is nil, or decode's knee's refusal (kneeRefusal). fleet is
// its P/D fleet when a TTFT was asked, ttft the prefill role's rate and
// fleetRate the fleet's. always is slo.SwitchAlwaysAnswer: a rate the
// model refuses is answered at its band's safe edge (alwaysAnswer).
type rateAnswer struct {
	pv              pricedVariant
	result          whatif.Result
	fleet           *pricedFleet
	ttft, fleetRate whatif.Result
	always          bool
}

// runSLOToRate answers question 1 (docs/proposals/slo-capacity-planner.md,
// "Question 1: from an SLO to a rate") for decode: the largest rate the
// replicas carry at the TPOT target, capped at the operating point.
func runSLOToRate(ctx context.Context, args []string, out, warn io.Writer) error {
	return asJSONError(rateQuestion, args, out, sloToRate(ctx, args, out, warn))
}

func sloToRate(ctx context.Context, args []string, out, warn io.Writer) error {
	fs := newAnswerFlags(rateQuestion, args, out)
	f := answerFlags{question: rateQuestion, warn: warn}
	f.register(fs)
	tpot := fs.String("tpot", "", "the TPOT target: a mean (4ms) or a per-request percentile (4ms@p90) (required, unless --ttft is given)")
	if ok, err := parse(fs, args); !ok {
		return err
	}
	if err := f.check(fs); err != nil {
		return err
	}
	ttft, err := f.rateTTFT()
	if err != nil {
		return err
	}
	var target whatif.TPOTTarget
	asksTPOT := *tpot != "" || ttft == nil
	if asksTPOT {
		if target, err = parseTPOT(*tpot); err != nil {
			return err
		}
		warnTPOTPercentile(warn, *tpot)
	}
	if f.set["assume-tpot-ratio"] && target.Percentile == 0 {
		return usagef("--assume-tpot-ratio needs a percentile TPOT target (--tpot 4ms@p90)")
	}
	st, err := f.readState(ctx)
	if err != nil {
		return err
	}
	variants, err := f.decodeVariants(st)
	if err != nil {
		return err
	}
	var fleets []*pricedFleet
	if ttft != nil {
		if fleets, err = f.ttftFleets(st, *ttft, variants); err != nil {
			return err
		}
	}

	var r resolvedRatio
	if q := target.Percentile; q != 0 {
		r = f.ratioFor(st, q)
		target.Ratio = r.ratio
	}
	query := rateQuery(target, f.headroomFor(st.Policy), r)

	answers := make([]rateAnswer, 0, len(variants))
	results := make([]whatif.Result, 0, len(variants)+1)
	for i, pv := range variants {
		a := rateAnswer{pv: pv, always: st.AlwaysAnswer}
		if asksTPOT {
			a.result = decodeRate(pv, query, r)
			if a.always {
				a.result = whatif.AnswerRefused(a.result, decodeAtLeast(pv), false)
			}
			results = append(results, a.result)
		} else {
			// No TPOT asked: decode's knee alone bounds decode. Refused, it
			// is decode's row and the fleet's.
			a.result = kneeRefusal(pv)
		}
		if ttft != nil {
			a.fleet = fleets[i]
			a.priceTTFT(*ttft, query.Headroom)
			results = append(results, a.ttft, a.fleetRate)
		}
		answers = append(answers, a)
	}
	none := noDecode(st, variants)
	if none != nil && asksTPOT {
		results = append(results, noDecodeResult(st.AlwaysAnswer, *none))
	} else {
		none = nil
	}
	// With no decode variant the prefill role still answers.
	var alone *rateAnswer
	if ttft != nil && len(variants) == 0 {
		alone = &rateAnswer{fleet: fleets[0], always: st.AlwaysAnswer}
		alone.priceTTFT(*ttft, query.Headroom)
		results = append(results, alone.ttft, alone.fleetRate)
	}
	code := whatif.ExitCode(results...)

	if f.output == outputJSON {
		w := newWireOutput(rateQuestion, &f, st, variants, code)
		w.addTTFTNote(fleets)
		for _, a := range answers {
			in := inputsOf(&f, a.pv)
			h := query.Headroom
			in.Headroom = &h
			if asksTPOT {
				in.TPOT = f.tpotInputs(st, target.Seconds, target.Percentile, target.Ratio)
			}
			if a.result != nil {
				w.Roles = append(w.Roles, wireRole{Role: roleDecodeWord, Variant: a.pv.state.Variant, Inputs: in,
					Results: wireResults{Rate: withSaturationEvents(validated(toWire(a.result, unitRate), a.pv.rateValidation(a.result)),
						f.saturationEvents, a.pv.state.SaturationEvents)}})
			}
			w.Roles = append(w.Roles, a.wireTTFT()...)
		}
		if none != nil {
			w.Roles = append(w.Roles, wireRole{Role: roleDecodeWord, Results: wireResults{Rate: toWire(noDecodeResult(st.AlwaysAnswer, *none), unitRate)}})
		}
		if alone != nil {
			w.Roles = append(w.Roles, alone.wireTTFT()...)
		}
		if err := writeJSON(out, w); err != nil {
			return err
		}
	} else if _, err := io.WriteString(out, f.sourceLine(st)); err != nil {
		return err
	} else if err := writeRateText(out, st, variants, answers, none, alone, fleets, ttft); err != nil {
		return err
	}
	if code != whatif.ExitAnswered {
		return exitStatus(code)
	}
	return nil
}

// rateQuery is question 1's decode query: the target at R_q, priced with a
// placeholder R_q where R_q was refused, so that the library still judges the
// rest of the question; decodeRate replaces the answer by the refusal.
func rateQuery(target whatif.TPOTTarget, headroom float64, r resolvedRatio) whatif.RateQuery {
	query := whatif.RateQuery{Target: target, Headroom: headroom}
	if r.refused != nil {
		query.Target.Ratio = placeholderRatio
	}
	return query
}

// decodeRate is question 1's decode rate on one variant: the rate at the
// target, banded, qualified, and saying where R_q came from.
func decodeRate(pv pricedVariant, query whatif.RateQuery, r resolvedRatio) whatif.Result {
	if t, ar := pv.withAnalyticTail(&query.Target, r, false); ar.ratio.Analytic != nil {
		query.Target, r = *t, ar
	}
	res := withRatioRefusal(whatif.RateForTPOT(pv.decode, query), r.refused)
	res = pv.band(res, func(d whatif.Decode) whatif.Result { return whatif.RateForTPOT(d, query) })
	res = onHostBound(res, pv, r)
	pct := query.Target.Percentile > 0 && query.Target.Percentile < 1
	return pv.qualify(onRatio(res, r.ratio, pv.tpotFlags(r, pct)))
}

// kneeRefusal is decode's knee's refusal, nil where the knee prices: decode's
// limit, and the fleet's, with no TPOT asked. The knee is then all that bounds
// decode; refused (no usable decode line, such as NoLine or PinnedDefaultB),
// nothing does, and a fleet limit read off prefill alone would claim a bound
// no rule gives, as at-replicas refuses the fleet. It is DecodeKnee's
// refusal: band passes a refusal through, so it is not banded. Unbanded, it
// is the line's checks and one closed form, no resample sweep, so the sizer
// reads it with each fleet's limits rather than once a search.
func kneeRefusal(pv pricedVariant) whatif.Result {
	if u, ok := whatif.KneeRate(pv.decode).(whatif.Unanswerable); ok {
		return pv.qualify(u)
	}
	return nil
}

// priceTTFT prices the prefill role's rate at the target, and the fleet's.
func (a *rateAnswer) priceTTFT(t ttftQuestion, headroom float64) {
	corners := a.priceTTFTRate(t)
	if a.always {
		a.ttft = whatif.AnswerRefused(a.ttft, a.fleet.fleet.AtLeastKneeRate(), true)
	}
	a.fleetRate = a.fleetAt(t, headroom, a.result, corners)
	a.fleetRate = settled(a.fleetRate, a.fleet.rateValidation(t.q, a.fleetRate, a.ttft))
	a.ttft = settled(a.ttft, a.fleet.rateValidation(t.q, a.ttft, a.ttft))
	if a.always {
		a.fleetRate = withRefusedBand(whatif.AnswerRefused(a.fleetRate, a.fleetAtLeast(), true), a.ttft, a.result)
	}
}

// withRefusedBand is r, a fleet's rate, with a band where it is the smaller
// of role rates one of which stood in for a refusal (flagged
// whatif.AnsweredRefusal) and it carries none: from the lowest of r and the
// roles' lower sides to the lowest of the roles' upper sides, held at or
// above r.
func withRefusedBand(r whatif.Result, roles ...whatif.Result) whatif.Result {
	a, ok := r.(whatif.Answer)
	if !ok || a.Band != nil || !a.HasFlag(whatif.AnsweredRefusal) {
		return r
	}
	b := whatif.Interval{Lo: a.Value, Hi: math.Inf(1)}
	for _, x := range roles {
		if v, ok := x.(whatif.Answer); ok && v.Band != nil {
			b.Lo, b.Hi = min(b.Lo, v.Band.Lo), min(b.Hi, v.Band.Hi)
		}
	}
	if math.IsInf(b.Hi, 1) || b.Hi < a.Value {
		b.Hi = a.Value
	}
	a.Band = &b
	return a
}

// fleetAtLeast is the fleet's at-least rate where its own rate refused: the
// prefill role's answer, under decode's at-least rate where one is known. A
// decode with none (its knee refused, no TPOT asked) holds the fleet under
// the prefill answer by the band's factor (whatif.AnswerRefused).
func (a *rateAnswer) fleetAtLeast() float64 {
	p, ok := a.ttft.(whatif.Answer)
	if !ok {
		return 0
	}
	v := p.Value
	if a.fleet.pv != nil {
		// a.pv, not a.fleet.pv: the decode the fleet is priced on, scaled
		// to a TPOT anchor and held to a served rate (servedState.Fleet).
		if d := decodeAtLeast(a.pv); d > 0 {
			v = min(v, d)
		}
	}
	return v
}

// decodeAtLeast is decode's at-least rate on pv: the rate its knee holds a
// fleet under (holdFor), the safe edge of the banded knee, where the knee
// prices there; 0 where it does not, rather than the rate holdFor answers
// a refused knee at, which AnswerRefused would discount a second time.
func decodeAtLeast(pv pricedVariant) float64 {
	if h := holdFor(pv); h.set && !h.answered && h.refused == nil {
		return h.rate
	}
	return 0
}

// priceTTFTRate prices the prefill role's rate at the target, with its span,
// and returns the rate at each corner of the span.
func (a *rateAnswer) priceTTFTRate(t ttftQuestion) []whatif.Result {
	price := func(fl whatif.TTFTFleet) whatif.Result {
		return whatif.RateForTTFT(fl, whatif.TTFTTarget{Seconds: t.seconds, Percentile: t.q})
	}
	corners := a.fleet.corners(price)
	a.ttft = withSpan(a.fleet.priced(price), corners)
	a.fleet.noteAssumedTerm(a.ttft, price)
	return corners
}

// fleetAt is the fleet's rate at headroom, from decode's rate (nil with no
// TPOT asked) and the prefill role's, spanned over the prefill role's corners.
func (a *rateAnswer) fleetAt(t ttftQuestion, headroom float64, decode whatif.Result, corners []whatif.Result) whatif.Result {
	hold := a.fleetHold()
	spans := make([]whatif.Result, len(corners))
	for i, c := range corners {
		spans[i] = fleetRate(t, headroom, decode, hold, c)
	}
	return withSpan(fleetRate(t, headroom, decode, hold, a.ttft), spans)
}

// decodeHold is the rate decode's knee holds a fleet under where no TPOT is
// asked (fleetRate), before headroom, and the flags that rate carries. The
// zero value holds nothing: there is no decode variant.
type decodeHold struct {
	// rate is the safe (lower) edge of the knee's resampled band
	// (kneeSafeRate), in requests a second: the point where the knee has
	// no resampled band, as on the class prior.
	rate float64
	// flags are the knee's, or the refusal's it stands in for.
	flags []whatif.Flag
	// band is the calibrated band of a knee on the class prior or the
	// fallback line where the planner chose it by class
	// (whatif.Basis.DecodeBand); nil otherwise. It is not applied to rate,
	// which would about double the decode a plan asks, and a stable window
	// never scales down: a knee on the prior or the fallback line holds at
	// its point. It is carried to the fleet's answer so the wire shows the
	// knee's uncertainty (the figure's estimate band, with DecodeClassPrior
	// or DecodeFallbackLine).
	band *whatif.FallbackBand
	// set says a decode variant holds the fleet at rate.
	set bool
	// answered says rate stands in for a knee refused or read at no
	// finite positive rate (whatif.AnsweredRefusal): its flags are the
	// fleet's whether or not it binds.
	answered bool
	// refused is a refusal of the knee that stands (whatif.Stands): the
	// fleet's.
	refused *whatif.Unanswerable
}

// fleetHold is the fleet's decodeHold on a.pv, the decode the fleet is
// priced on (scaled to a TPOT anchor, held to a served rate:
// servedState.Fleet); none with no decode variant.
func (a *rateAnswer) fleetHold() decodeHold {
	if a.fleet == nil || a.fleet.pv == nil {
		return decodeHold{}
	}
	return holdFor(a.pv)
}

// holdFor is pv's decodeHold: the safe edge of its banded knee
// (bandedKnee). A knee refused, or read at no finite positive rate, is
// answered as always answer answers a refusal (whatif.AnswerRefused), at
// the rate a fleet of the variant was measured to serve (whatif.ServedRate)
// where one was, else at 0 (whatif.NothingKnown): the fleet is never left
// unbounded for want of a knee.
func holdFor(pv pricedVariant) decodeHold {
	served := 0.0
	if s := pv.decode.Served; s.Replicas > 0 && whatif.Finite(s.Rate) && s.Rate > 0 {
		served = s.Rate * float64(pv.decode.Replicas) / float64(s.Replicas)
	}
	return kneeHold(pv.bandedKnee(), served)
}

// kneeHold is holdFor on a knee k as priced, served the fleet's share of
// the rate a fleet of the variant was measured to serve, 0 with none. A
// knee whose band reaches 0 (or no finite rate) on its safe side is a knee
// not known there, held as a refused one: held at its point, the fleet
// would be asked too few pods.
func kneeHold(k whatif.Result, served float64) decodeHold {
	a, v, detail := kneeSafeRate(k)
	if detail == "" {
		return decodeHold{rate: v, flags: a.Flags, set: true, band: a.Basis.DecodeBand}
	}
	u, ok := k.(whatif.Unanswerable)
	if !ok {
		u = whatif.Unanswerable{Reason: whatif.NoCapacity, Detail: detail, Flags: a.Flags}
	}
	r, ok := whatif.AnswerRefused(u, served, false).(whatif.Answer)
	if !ok {
		return decodeHold{set: true, refused: &u}
	}
	// The answer's own safe edge; one not known (a band at 0, nothing
	// served) holds the fleet at 0.
	v, _ = safeEdge(r.Value, r.Band)
	return decodeHold{rate: v, flags: r.Flags, set: true, answered: true}
}

// kneeSafeRate is k's safe edge (safeEdge), and k as an Answer (the zero
// Answer where it is none). detail is "" where that edge is a finite
// positive rate, else why it is not: k refused, its point no finite
// positive rate, or its band's lower edge 0, NaN or not finite.
func kneeSafeRate(k whatif.Result) (a whatif.Answer, rate float64, detail string) {
	a, ok := k.(whatif.Answer)
	switch {
	case !ok:
		return a, 0, "the decode knee is refused"
	case !whatif.Finite(a.Value) || !(a.Value > 0):
		return a, 0, "the decode knee reads no finite positive rate"
	}
	rate, ok = safeEdge(a.Value, a.Band)
	if !ok {
		return a, 0, fmt.Sprintf("the decode knee's band has its lower edge at %g r/s, its point at %.4g r/s: its safe edge is not known", a.Band.Lo, a.Value)
	}
	return a, rate, ""
}

// safeEdge is the safe (lower) edge of a rate at point banded b: the lower
// of the point and b.Lo, the point with no band. ok is false, and the edge
// 0, where b's lower edge is 0, NaN or not finite (+Inf included): a band
// that says nothing of its safe side is a rate not known there, never one
// read at its point.
func safeEdge(point float64, b *whatif.Interval) (edge float64, ok bool) {
	if b == nil {
		return point, true
	}
	if !whatif.Finite(b.Lo) || !(b.Lo > 0) {
		return 0, false
	}
	return min(point, b.Lo), true
}

// wireTTFT is the answer's prefill and fleet roles, none with no TTFT asked.
func (a *rateAnswer) wireTTFT() []wireRole {
	if a.fleet == nil {
		return nil
	}
	decode := ""
	if a.fleet.pv != nil {
		decode = a.fleet.pv.state.Variant
	}
	return []wireRole{
		{Role: rolePrefill, Variant: a.fleet.variant, TTFT: &a.fleet.in, Results: wireResults{Rate: validated(toWire(a.ttft, unitRate), a.fleet.rateValidation(a.fleet.q, a.ttft, a.ttft))}},
		{Role: "fleet", Variant: decode, Results: wireResults{Rate: validated(toWire(a.fleetRate, unitRate), a.fleet.rateValidation(a.fleet.q, a.fleetRate, a.ttft))}},
	}
}

// parseTPOT reads --tpot: a duration, and optionally "@p" and a percentile
// in percent.
func parseTPOT(s string) (whatif.TPOTTarget, error) {
	if s == "" {
		return whatif.TPOTTarget{}, usagef("--tpot is required: a mean (4ms) or a per-request percentile (4ms@p90)")
	}
	value, pct, hasPct := strings.Cut(s, "@")
	d, err := time.ParseDuration(value)
	if err != nil {
		return whatif.TPOTTarget{}, usagef("--tpot %q: %v", s, err)
	}
	t := whatif.TPOTTarget{Seconds: d.Seconds()}
	if hasPct {
		if !strings.HasPrefix(pct, "p") {
			return whatif.TPOTTarget{}, usagef("--tpot %q: a percentile is written @p90", s)
		}
		if t.Percentile, err = parsePercent(pct); err != nil {
			return whatif.TPOTTarget{}, usagef("--tpot %q: %v", s, err)
		}
	}
	return t, nil
}

// writeRateText is question 1's human output, in the page's layout.
func writeRateText(out io.Writer, st *learnreplay.State, variants []pricedVariant, answers []rateAnswer, none *whatif.Unanswerable,
	alone *rateAnswer, fleets []*pricedFleet, ttft *ttftQuestion) error {
	var b strings.Builder
	const layout = "%-9s%-19s%-41s%s\n"
	fmt.Fprintf(&b, layout, "role", "est. rate at SLO", "bound by", "basis")
	for _, a := range answers {
		role := roleDecodeWord
		if len(answers) > 1 {
			role += "/" + a.pv.state.Variant
		}
		if a.result == nil {
			writeRateRows(&b, layout, a.fleet, len(fleets), *ttft, a.ttft, a.fleetRate)
			flagsLine(&b, a.pv, a.ttft, a.fleetRate)
			continue
		}
		switch r := a.result.(type) {
		case whatif.Answer:
			by := boundText(r.Basis.BoundBy)
			if len(r.Basis.BoundBy) > 0 && r.Basis.BoundBy[0] == whatif.BoundOperatingPoint && r.Basis.Uncapped > r.Value {
				by += fmt.Sprintf(" (TPOT alone: %.2f)", r.Basis.Uncapped)
			}
			basis := r.Basis.Tier
			if r.Band != nil {
				basis += fmt.Sprintf(" [%.1f .. %.1f]", r.Band.Lo, r.Band.Hi)
			}
			fmt.Fprintf(&b, layout, role, rateText(r.Value), by, strings.TrimSpace(basis)+"; "+a.pv.rateValidation(r).String())
		case whatif.Unanswerable:
			fmt.Fprintf(&b, "%-9s%s\n", role, refusedText(r))
		}
		fmt.Fprintf(&b, "%-9sshape %s\n", "", a.pv.shapeText())
		fmt.Fprintf(&b, "%-9sengine %s\n", "", engineRowText(&a.pv.state))
		checkRow(&b, "%-9sline check %s\n", "", a.pv)
		itlBRow(&b, "%-9sITL B %s\n", "", a.pv)
		if a.fleet != nil {
			writeRateRows(&b, layout, a.fleet, len(fleets), *ttft, a.ttft, a.fleetRate)
			flagsLine(&b, a.pv, a.result, a.ttft, a.fleetRate)
			continue
		}
		flagsLine(&b, a.pv, a.result)
	}
	if none != nil {
		fmt.Fprintf(&b, "%-9s%s\n", "decode", noDecodeText(st.AlwaysAnswer, *none))
	}
	if alone != nil {
		writeRateRows(&b, layout, alone.fleet, len(fleets), *ttft, alone.ttft, alone.fleetRate)
		flagsLine(&b, pricedVariant{}, alone.ttft, alone.fleetRate)
	}
	b.WriteString(footer(st, variants) + "\n")
	if len(fleets) > 0 {
		b.WriteString(footerNote(fleets) + "\n")
		if n := busyFleetNote(fleets); n != "" {
			b.WriteString(n + "\n")
		}
	}
	_, err := io.WriteString(out, b.String())
	return err
}
