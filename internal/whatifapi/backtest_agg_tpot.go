package whatifapi

import (
	"fmt"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// This file prices a backtest's mean TPOT on an aggregated fleet with the
// experimental aggregated TPOT line (whatif.AggTPOTLine, issue #512), where
// the request asks for it (BacktestRequest.AggTPOTLine) and the planner's
// own mean TPOT is refused: the line is fitted on the steps the aggregated
// TTFT model fitted on, and each test step is priced at its pods' shares of
// the router's arrivals and at their own prompts, outputs and accepted
// drafts. A mean the planner priced stands. The TPOT percentiles stay the
// planner's, or TPOT v2's around this mean where the request asks for v2.

// AggTPOTCheck is the aggregated TPOT line at a step: Refused is why it did
// not price the step's mean, "" where it did or the planner's mean stood
// (Kept); Saturated says the step's rate is past the aggregated knee.
type AggTPOTCheck struct {
	Kept      bool    `json:"kept,omitempty"`
	Refused   string  `json:"refused,omitempty"`
	Saturated bool    `json:"saturated,omitempty"`
	Arrival   float64 `json:"arrival,omitempty"`
}

// aggTPOTQ is a backtest's fitted aggregated TPOT line.
type aggTPOTQ struct {
	line whatif.AggTPOTLine
}

// fitAggTPOT is the aggregated TPOT line on axis, fitted on the steps the
// aggregated model fitted on with its classes; one not fitted carries why.
func fitAggTPOT(axis whatif.AggTPOTAxis, rq *rankMixtureQ, steps []whatif.MixtureStep, ferr error) *aggTPOTQ {
	switch {
	case ferr != nil:
		return &aggTPOTQ{line: whatif.AggTPOTLine{Asked: axis, Unidentified: ferr.Error()}}
	case rq == nil || rq.m.Step == nil:
		return &aggTPOTQ{line: whatif.AggTPOTLine{Asked: axis, Unidentified: "the aggregated model fitted no step cost"}}
	}
	l, err := whatif.FitAggTPOTLine(steps, rq.m.Step.Class, axis)
	if err != nil {
		l = whatif.AggTPOTLine{Asked: axis, Unidentified: err.Error()}
	}
	return &aggTPOTQ{line: l}
}

// applyTPOTSelection sets on req the TPOT model the class table chose (s),
// where no flag or request asked for one: the model, and the aggregated
// TPOT line the entry names (whatif.ClassModels.TPOTAggLine) where req does
// not state one ("off" keeps it off).
func applyTPOTSelection(req *BacktestRequest, s whatif.ModelSelection) {
	if s.Asked || s.Model == "" {
		return
	}
	req.TPOTModel = s.Model
	if s.AggLine != whatif.AggTPOTOff && req.AggTPOTLine == "" {
		req.AggTPOTLine = string(s.AggLine)
	}
}

// fitAggTPOTAlone is the aggregated TPOT line on axis where the TTFT is not
// the aggregated model's: the aggregated model's fit steps and classes are
// fitted for it alone (fitRankMixtureSteps), its TTFT left unpriced.
func fitAggTPOTAlone(fit, test *inputsEntry, fitIdx []int, step time.Duration, slots int, axis whatif.AggTPOTAxis) *aggTPOTQ {
	if len(fit.mixture) != len(fit.series) || len(test.mixture) != len(test.series) {
		return &aggTPOTQ{line: whatif.AggTPOTLine{Asked: axis, Unidentified: "the source did not give the per-rank series"}}
	}
	// The line reads the step cost alone: v2agg's own forms, never the chunked
	// form, which is unsupported where no step budget is read.
	sw := rankMixtureSwitchesOf(BacktestRequest{TTFTModel: string(whatif.QueueRankMixtureAgg), AggregatedEngine: fit.engine.Aggregated,
		RankMixtureAggChunked: new(false)})
	rq, steps, err := fitRankMixtureSteps(fit, fitIdx, step, slots, sw)
	return fitAggTPOT(axis, rq, steps, err)
}

// assumedLine is the line's assumed line for the answer.
func (aq *aggTPOTQ) assumedLine() string {
	l := aq.line
	if l.Unidentified != "" {
		return fmt.Sprintf("experimental aggregated TPOT line (%s) not priced (%s): every mean TPOT is the planner's own", l.Asked, l.Unidentified)
	}
	return fmt.Sprintf("experimental aggregated TPOT line (%s, axis %s): step time %.4g s + %.4g s a %s + %.4g s a prefill token a "+
		"step (R2 fill %.3g, running %.3g), priced at each pod's share of the step's rate over 1 + its accepted drafts a step, "+
		"where the planner refused the mean TPOT; every mean it prices is flagged %s and is OUTSIDE VALIDATED REGION",
		l.Asked, l.Axis, l.B, l.A, axisUnit(l.Axis), l.C, l.R2Fill, l.R2Seq, whatif.AggregatedTPOTLine)
}

// axisUnit is a unit of the line's axis in words.
func axisUnit(a whatif.AggTPOTAxis) string {
	if a == whatif.AggTPOTSeq {
		return "running sequence"
	}
	return "KV fill of 1"
}

// priceAggTPOT sets a step's mean TPOT from the aggregated TPOT line where
// the planner refused it, flagged whatif.AggregatedTPOTLine; it leaves a
// mean the planner priced, and a step the line refuses, as they are.
func (q *backtestQuestion) priceAggTPOT(pred *prediction, out *BacktestStep, st stepOf) {
	i := slices.Index(backtestStats, 0)
	if i < 0 {
		return
	}
	if pred.tpot[i].Value != nil {
		out.AggTPOT = &AggTPOTCheck{Kept: true}
		return
	}
	at := q.test.series[st.anchor].At
	ms := whatif.MixtureStepOf(mixtureWindow(q.test, st.window, st.windowStart, at), at)
	ms.Arrival, ms.ArrivalKnown = arrivalOf(q.test, st.window, st.windowStart, at)
	rate, _ := ms.PriceRate()
	chk := &AggTPOTCheck{Arrival: ms.Arrival}
	out.AggTPOT = chk
	v, why, saturated := q.aggTPOT.line.MeanTPOT(ms, rate)
	if why != "" {
		chk.Refused, chk.Saturated = why, saturated
		return
	}
	pred.tpot[i] = validate(figureOf(whatif.Answer{Value: v, Flags: []whatif.Flag{whatif.AggregatedTPOTLine}}, unitSeconds, true),
		whatif.FigureMeanTPOT, 0, whatif.FigureClass{}, 0)
	pred.tpotBound[i] = nil
}
