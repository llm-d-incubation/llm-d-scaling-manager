package main

import (
	"fmt"
	"strings"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// Always answer (slo.SwitchAlwaysAnswer) past slo-to-rate: every figure a
// question reads, a rate or a latency, is answered at its band's safe edge
// where the model refuses it (whatif.AnswerRefused for a rate,
// whatif.AnswerRefusedLatency for a latency), on the variant and the fleet
// the replay turned the switch on for (pricedVariant.always,
// pricedFleet.always). replicas-to-slo and at-replicas read them here, and
// the API (plan, size, day plan, backtest) through servedFleet, so that one
// rule answers every entry point. With the switch off each is the identity.

// atLeastRate is the prefill role's at-least rate on pf
// (whatif.TTFTFleet.AtLeastKneeRate), 0 for a fleet refused before pricing.
func (pf *pricedFleet) atLeastRate() float64 {
	if pf == nil || pf.refused != nil {
		return 0
	}
	return pf.fleet.AtLeastKneeRate()
}

// answerRate is r, a prefill rate on pf, answered at its safe edge where the
// model refused it and the switch is on.
func (pf *pricedFleet) answerRate(r whatif.Result) whatif.Result {
	if pf == nil || !pf.always {
		return r
	}
	return whatif.AnswerRefused(r, pf.atLeastRate(), true)
}

// answerFleet is r, the fleet's rate from decode's rate and a.ttft, answered
// at its safe edge where refused and the switch is on, as slo-to-rate's
// fleet row is (rateAnswer.priceTTFT, answeredFleet): under the prefill
// answer and decode's knee, held at headroom times a knee held as refused,
// banded where a role stood in.
func (a *rateAnswer) answerFleet(r, decode whatif.Result, headroom float64) whatif.Result {
	if a.fleet == nil || !a.fleet.always {
		return r
	}
	return answeredFleet(r, a.ttft, decode, a.fleetHold(), headroom)
}

// answerTTFT is t, a TTFT at rate on pf at percentile q, answered at its safe
// edge where the model refused it and the switch is on: its at-least latency
// is the TTFT at the highest lower rate the model prices (whatif.AtLeastLatency).
func (pf *pricedFleet) answerTTFT(t whatif.Result, rate, q float64) whatif.Result {
	if pf == nil || !pf.always || !refusedOf(t) {
		return t
	}
	atLeast := 0.0
	if pf.refused == nil {
		atLeast = whatif.AtLeastLatency(func(x float64) whatif.Result {
			return pf.priced(func(fl whatif.TTFTFleet) whatif.Result { return whatif.TTFTAt(fl, x, q) })
		}, rate)
	}
	return whatif.AnswerRefusedLatency(t, atLeast, true)
}

// answerRate is r, a decode rate on pv, answered at its safe edge where the
// model refused it and the switch is on: decode's knee is its at-least rate.
func (pv pricedVariant) answerRate(r whatif.Result) whatif.Result {
	if !pv.always {
		return r
	}
	return whatif.AnswerRefused(r, decodeAtLeast(pv), false)
}

// answerTPOT is t, a TPOT pick reads off SLOAtReplicas at query's rate (rate,
// over the fleet), answered at its safe edge where the model refused it and
// the switch is on. A mean's at-least latency is the mean at the highest
// lower rate the model prices; a percentile at or above the median's is the
// mean TPOT at the rate, or that descent's, since the percentile is never
// under the mean there. Under the median nothing is known.
func (pv pricedVariant) answerTPOT(t whatif.Result, rate float64, query whatif.ReplicasQuery, percentile float64) whatif.Result {
	if !pv.always || !refusedOf(t) {
		return t
	}
	mean := func(x float64) whatif.Result {
		q := query
		q.Rate, q.Headroom, q.PercentileTarget = x, 0, nil
		return whatif.SLOAtReplicas(pv.decode, q).MeanTPOT
	}
	atLeast := 0.0
	switch {
	case percentile == 0:
		atLeast = whatif.AtLeastLatency(mean, rate)
	case percentile >= 0.5:
		if m, ok := mean(rate).(whatif.Answer); ok && whatif.Finite(m.Value) && m.Value > 0 {
			atLeast = m.Value
		} else {
			atLeast = whatif.AtLeastLatency(mean, rate)
		}
	}
	return whatif.AnswerRefusedLatency(t, atLeast, false)
}

// noDecodeResult is noDecode's refusal u as the exit code and the wire read
// it: with the switch on, a rate answered with nothing known (0, its band
// [0, 0]), since no decode variant gives an at-least rate.
func noDecodeResult(always bool, u whatif.Unanswerable) whatif.Result {
	if !always {
		return u
	}
	return whatif.AnswerRefused(u, 0, false)
}

// noDecodeText is noDecode's row in words: its refusal, or with the switch
// on the answer that stands in for it.
func noDecodeText(always bool, u whatif.Unanswerable) string {
	a, ok := noDecodeResult(always, u).(whatif.Answer)
	if !ok {
		return refusedText(u)
	}
	return fmt.Sprintf("%s [%s .. %s] for %s (%s)", rateText(a.Value), rateText(a.Band.Lo), rateText(a.Band.Hi),
		refusedText(u), flagList(a.Flags))
}

// flagList is flags joined by commas.
func flagList(flags []whatif.Flag) string {
	s := make([]string, len(flags))
	for i, f := range flags {
		s[i] = string(f)
	}
	return strings.Join(s, ", ")
}

// refusedOf reports whether r is a refusal.
func refusedOf(r whatif.Result) bool {
	_, ok := r.(whatif.Unanswerable)
	return ok
}
