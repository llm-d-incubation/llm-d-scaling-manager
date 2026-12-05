package whatif

import (
	"fmt"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// The requests sent with no stream (DecodeTerm.StreamSplit). Their first byte
// is their whole response, so the time to it is their end-to-end time: the
// steps up to the first token, which a streamed request pays as its TTFT,
// then the rest of their generation, O output tokens at the decode line's
// TPOT at the fill. With the split they never enter the TTFT: it is the
// streamed requests' figure, sized against the TTFT target, and the
// non-streamed ones are priced beside it (TTFT.NonStreamed), at the share s
// and the output length O learned per fleet (prefill.StreamMixFit), and
// judged only against an end-to-end target the caller sets (TTFTFleet.E2E).
// No replica is added to buy their latency down unless that target asks
// for it (RateForTTFT, BoundE2E).
//
// The figure is e2e(q) = TTFT(q) + O * ITL(fill): the streamed TTFT at the
// percentile, shifted by the generation. O is a mean, its spread is not
// priced, so a percentile reads the streamed spread alone.

// E2ETarget is an end-to-end latency target for the requests sent with no
// stream: Seconds at Percentile in (0, 1), or the mean at 0. The zero value
// is no target.
type E2ETarget struct {
	Seconds, Percentile float64
}

// Set says t is a target.
func (t E2ETarget) Set() bool { return t.Seconds > 0 }

// BoundE2E is the end-to-end target of the requests sent with no stream
// (TTFTFleet.E2E), where it holds a TTFT rate below the TTFT target's own.
const BoundE2E Bound = "non-streamed end-to-end"

// DefaultE2ESizing is TTFTFleet.E2ESizing's default: off until the
// end-to-end prediction is scored against the measured streaming="false"
// histograms. The CLI's --e2e-sizing turns it on for one answer.
const DefaultE2ESizing = false

// NonStreamed is the requests sent with no stream, priced at one rate beside
// the TTFT (the file's comment).
type NonStreamed struct {
	// Share is s and OutputTokens O, as learned (prefill.StreamMixFit);
	// Source where they were read, and MeasuredSeconds their mean end-to-end
	// time as the streaming="false" series read it (0 off that series).
	Share, OutputTokens, MeasuredSeconds float64
	Source                               string
	// Generation is O * ITL at the fill, seconds: what a non-streamed
	// request waits past a streamed one's first token.
	Generation float64
	// Mean, P50, P90 and P95 are its end-to-end time, seconds.
	Mean, P50, P90, P95 float64
	// Target is the end-to-end target judged (TTFTFleet.E2E), zero with
	// none; AtTarget the figure at its statistic and Met whether it meets
	// it.
	Target   E2ETarget
	AtTarget float64
	Met      bool
	// Refused says why no figure was priced where a target asked for one
	// ("" with figures).
	Refused string
}

// e2eMix is the term's mix where the split prices it, and why not otherwise.
func (pl ttftPlan) e2eMix() (prefill.StreamMixFit, string) {
	t := pl.decodeTerm
	switch {
	case t == nil || !t.StreamSplit:
		return prefill.StreamMixFit{}, "the non-streamed requests are not priced apart (slo-ttft-stream-split off)"
	case pl.d == nil:
		return prefill.StreamMixFit{}, "no decode line to price their generation on"
	case !t.StreamMix.Set():
		return prefill.StreamMixFit{}, "no non-streamed share learned (no streaming=\"false\" series and no coordinator)"
	}
	return t.StreamMix, ""
}

// generation is O * ITL at the fill a request sees at rate, false past the
// decode knee.
func (pl ttftPlan) generation(m prefill.StreamMixFit, rate float64) (float64, bool) {
	k, ok := pl.d.fillAtReplicaRate(rate / float64(pl.d.Replicas))
	if !ok {
		return 0, false
	}
	return m.OutputTokens * pl.d.itlAt(pl.d.seenFill(k)), true
}

// e2eAt is the non-streamed end-to-end time at rate and percentile q (0 the
// mean), false where it is not priced.
func (pl ttftPlan) e2eAt(m prefill.StreamMixFit, rate, q float64) (float64, bool) {
	g, ok := pl.generation(m, rate)
	if !ok {
		return 0, false
	}
	p := pl.price(rate, q, true, false)
	if p.u != nil || !Finite(p.out.Seconds+g) {
		return 0, false
	}
	return p.out.Seconds + g, true
}

// nonStreamedAt is TTFT.NonStreamed at rate: nil where the split prices no
// mix and no target asks for one.
func (pl ttftPlan) nonStreamedAt(rate float64, target E2ETarget) *NonStreamed {
	m, why := pl.e2eMix()
	if why != "" {
		if !target.Set() {
			return nil
		}
		return &NonStreamed{Target: target, Refused: why}
	}
	ns := &NonStreamed{Share: min(m.Share, 1), OutputTokens: m.OutputTokens, MeasuredSeconds: m.MeasuredSeconds,
		Source: m.Source, Target: target}
	g, ok := pl.generation(m, rate)
	if !ok {
		ns.Refused = fmt.Sprintf("no decode fill carries %.4g r/s", rate)
		return ns
	}
	ns.Generation = g
	for _, f := range []struct {
		q   float64
		out *float64
	}{{0, &ns.Mean}, {0.5, &ns.P50}, {0.9, &ns.P90}, {0.95, &ns.P95}} {
		v, ok := pl.e2eAt(m, rate, f.q)
		if !ok {
			ns.Refused = fmt.Sprintf("no TTFT priced at %.4g r/s and q %g", rate, f.q)
			return ns
		}
		*f.out = v
	}
	if target.Set() {
		v, ok := pl.e2eAt(m, rate, target.Percentile)
		if !ok {
			ns.Refused = fmt.Sprintf("no TTFT priced at %.4g r/s and q %g", rate, target.Percentile)
			return ns
		}
		ns.AtTarget, ns.Met = v, v <= target.Seconds
	}
	return ns
}

// checkE2E refuses a target no question can ask.
func checkE2E(t E2ETarget) *Unanswerable {
	if t == (E2ETarget{}) {
		return nil
	}
	if !Finite(t.Seconds) || !(t.Seconds > 0) {
		u := refuse(InvalidInput, fmt.Sprintf("end-to-end target %g s", t.Seconds))
		return &u
	}
	if u := checkPercentile(t.Percentile); u != nil {
		return u
	}
	return nil
}

// e2eRate is the largest rate under limit whose non-streamed end-to-end time
// meets t, and whether one was priced: false where the split prices no mix.
// A target the end-to-end time at no load already reaches is refused
// (TargetBelowFloor): no replica count meets it.
func (pl ttftPlan) e2eRate(t E2ETarget, limit float64) (float64, bool, *Unanswerable) {
	m, why := pl.e2eMix()
	if why != "" {
		return 0, false, nil
	}
	if floor, ok := pl.e2eAt(m, 0, t.Percentile); ok && floor >= t.Seconds {
		u := refuse(TargetBelowFloor, fmt.Sprintf("end-to-end target %.4g s of the non-streamed requests at or below their floor %.4g s "+
			"(share %.3g, %.4g output tokens)", t.Seconds, floor, m.Share, m.OutputTokens))
		return 0, true, &u
	}
	lo, _ := bisectRate(limit, func(rate float64) bool {
		v, ok := pl.e2eAt(m, rate, t.Percentile)
		return ok && v <= t.Seconds
	})
	return lo, true, nil
}
