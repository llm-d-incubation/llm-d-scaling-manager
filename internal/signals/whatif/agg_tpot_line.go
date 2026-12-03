package whatif

import (
	"errors"
	"fmt"
	"math"
	"time"
)

// The aggregated TPOT line (issue #512): an aggregated pod's decode line read
// from the step cost the aggregated TTFT model fits (FitStepCost), where the
// planner's decode line, A fill + B read inside the fill band, finds none.
// On an aggregated pod with a large KV cache the fill can stay under the
// band's bottom for a whole day, while the pods' own ITL, their prefill
// tokens a step and their running sequences are read on every cycle. Two
// axes:
//
//	fill (AggTPOTFill)    t = B + A k + c x, FitStepCost's own fit (k the
//	                      KV fill, x the prefill tokens a step);
//	running (AggTPOTSeq)  t = B + A_n n + c x, n the running sequences
//	                      (the running-requests gauge), by the same
//	                      non-negative least squares on the same rows.
//
// AggTPOTSelect takes the one with the higher weighted R2 on its fit rows
// (ties: fill), so the class is read from the data (#517). At a test step
// each serving pod is priced at its share of the step's rate, at its own
// computed and whole prompt, output and accepted drafts (the mix is an
// input), by StepCost.solve: on the fill axis k = lambda t m_d KVreq InvKV, on
// the running axis n = lambda t m_d (Little's law). A pod with no root is the
// aggregated knee, and the step is refused as saturated. The pod's TPOT is its
// step time over 1 + the drafts it accepts a step; the step's mean TPOT is the
// pods' weighted by their rates. Experimental and planner-only: no learner
// state, nothing the controller reads.

// AggTPOTAxis is the aggregated TPOT line's axis, or off.
type AggTPOTAxis string

// The axes.
const (
	// AggTPOTOff prices no aggregated TPOT line (the default).
	AggTPOTOff AggTPOTAxis = ""
	// AggTPOTFill is the line on the KV fill: FitStepCost's.
	AggTPOTFill AggTPOTAxis = "fill"
	// AggTPOTSeq is the line on the running sequences.
	AggTPOTSeq AggTPOTAxis = "seq"
	// AggTPOTSelect is the axis with the higher R2 on the fit rows.
	AggTPOTSelect AggTPOTAxis = "select"
)

// ParseAggTPOTAxis is the axis s names; "off" and "" are off.
func ParseAggTPOTAxis(s string) (AggTPOTAxis, error) {
	switch s {
	case "", "off":
		return AggTPOTOff, nil
	case string(AggTPOTFill), string(AggTPOTSeq), string(AggTPOTSelect):
		return AggTPOTAxis(s), nil
	}
	return AggTPOTOff, fmt.Errorf("unknown aggregated TPOT line %q: want off, fill, seq or select", s)
}

// AggregatedTPOTLine is on every mean TPOT the aggregated TPOT line priced.
const AggregatedTPOTLine Flag = "AggregatedTPOTLine"

// AggTPOTLine is the aggregated TPOT line fitted on a window.
type AggTPOTLine struct {
	// Asked is the axis asked; Axis the one priced (fill or seq).
	Asked AggTPOTAxis `json:"asked"`
	Axis  AggTPOTAxis `json:"axis,omitempty"`
	// B, A and C are the line priced: seconds a step, a unit of the axis
	// (a fill of 1, or a running sequence) and a prefill token a step.
	B float64 `json:"b"`
	A float64 `json:"a"`
	C float64 `json:"c"`
	// R2Fill and R2Seq are each axis's weighted R2 on its fit rows, RowsFill
	// and RowsSeq those rows; 0 where the axis was not fitted.
	R2Fill   float64 `json:"r2Fill,omitempty"`
	R2Seq    float64 `json:"r2Seq,omitempty"`
	RowsFill int     `json:"rowsFill,omitempty"`
	RowsSeq  int     `json:"rowsSeq,omitempty"`
	// Unidentified is why the line is not priced; empty where it is.
	Unidentified string `json:"unidentified,omitempty"`
	step         StepCost
}

// FitAggTPOTLine fits the aggregated TPOT line on axis on the fit window's
// steps, class the aggregated model's classes (its KV term, its speculative
// decoding and its step budget). A line not identified carries Unidentified;
// err is only for an axis that is off.
func FitAggTPOTLine(steps []MixtureStep, class AggClass, axis AggTPOTAxis) (AggTPOTLine, error) {
	if axis == AggTPOTOff {
		return AggTPOTLine{}, errors.New("the aggregated TPOT line is off")
	}
	l := AggTPOTLine{Asked: axis}
	var fill, seq *StepCost
	var whyFill, whySeq string
	if axis != AggTPOTSeq {
		switch sc, err := FitStepCost(steps, class, 0, 0); {
		case err != nil:
			whyFill = err.Error()
		case !class.KVRead:
			whyFill = "the pods' KV fill is not read"
		case !sc.AIdentified:
			whyFill = fmt.Sprintf("the fill term is not identified (A %.3g on a fill that did not spread, or at 0)", sc.A)
		default:
			fill, l.R2Fill, l.RowsFill = &sc, sc.R2, sc.Rows
		}
	}
	if axis != AggTPOTFill {
		sc, r2, rows, why := fitSeqLine(steps, class)
		if why == "" {
			seq, l.R2Seq, l.RowsSeq = &sc, r2, rows
		}
		whySeq = why
	}
	switch {
	case axis == AggTPOTFill && fill == nil:
		l.Unidentified = "the fill line: " + whyFill
	case axis == AggTPOTSeq && seq == nil:
		l.Unidentified = "the running-sequence line: " + whySeq
	case axis == AggTPOTSelect && fill == nil && seq == nil:
		l.Unidentified = "neither axis: the fill line: " + whyFill + "; the running-sequence line: " + whySeq
	case fill != nil && (seq == nil || l.R2Fill >= l.R2Seq):
		l.Axis, l.step = AggTPOTFill, *fill
	default:
		l.Axis, l.step = AggTPOTSeq, *seq
	}
	if l.Unidentified == "" {
		l.B, l.A, l.C = l.step.B, l.step.A, l.step.C
	}
	return l, nil
}

// fitSeqLine is the running-sequence line t = B + A_n n + c x by FitStepCost's
// non-negative weighted least squares on its rows that read the running
// sequences; why is not "" where it is not identified.
func fitSeqLine(steps []MixtureStep, class AggClass) (StepCost, float64, int, string) {
	var ns, xs, ys, ws, ones []float64
	var ols, specs []float64
	for _, r := range aggRows(steps) {
		if !(r.n >= 0) || !Finite(r.n) {
			continue
		}
		ns, xs, ys, ws, ones = append(ns, r.n), append(xs, r.x), append(ys, r.itl), append(ws, r.w), append(ones, 1)
		ols = append(ols, r.ol)
		if r.spec >= 0 {
			specs = append(specs, r.spec)
		}
	}
	if len(ys) < 8 {
		return StepCost{}, 0, 0, fmt.Sprintf("the running sequences are read on %d usable rank-steps, under 8", len(ys))
	}
	coef, ok := nnls([][]float64{ones, ns, xs}, ys, ws)
	if !ok {
		return StepCost{}, 0, 0, "the running-sequence line did not fit"
	}
	if !(coef[1] > 0) || cvOf(ns) < MinComputedCV {
		return StepCost{}, 0, 0, fmt.Sprintf("the running-sequence term is not identified (A_n %.3g, the running sequences' CV %.3g)", coef[1], cvOf(ns))
	}
	sc := StepCost{B: coef[0], A: coef[1], C: coef[2], PerSeq: true, Class: class, Budget: class.Budget, Rows: len(ys),
		AIdentified: true, CIdentified: coef[2] > 0 && cvOf(xs) >= MinComputedCV, Output: medianOf(ols)}
	if class.Speculative && len(specs) > 0 {
		sc.Spec = medianOf(specs)
	}
	var ybar, wt float64
	for i := range ys {
		ybar += ws[i] * ys[i]
		wt += ws[i]
	}
	ybar /= wt
	var sse, sst float64
	for i := range ys {
		p := sc.B + sc.A*ns[i] + sc.C*xs[i]
		sse += ws[i] * (ys[i] - p) * (ys[i] - p)
		sst += ws[i] * (ys[i] - ybar) * (ys[i] - ybar)
	}
	r2 := 0.0
	if sst > 0 {
		r2 = 1 - sse/sst
	}
	return sc, r2, len(ys), ""
}

// MeanTPOT is the line's mean TPOT at st, seconds, priced at rate (the
// step's arrivals, or its completions), split over st's serving pods by
// their measured rates; why is the refusal, and saturated says a pod's rate
// is past the aggregated knee.
func (l AggTPOTLine) MeanTPOT(st MixtureStep, rate float64) (tpot float64, why string, saturated bool) {
	if l.Unidentified != "" {
		return 0, "the aggregated TPOT line is not identified: " + l.Unidentified, false
	}
	if !(rate > 0) || !(st.Rate > 0) {
		return 0, "the step has no rate to price", false
	}
	var s, w float64
	for i, r := range st.Ranks {
		d := rankDecode(st.RankDecodes, i)
		if !(r.Rate > 0) || !(d.Output > 0) || !(r.Prompt > 0) || r.Computed < 0 {
			continue
		}
		spec := 0.0
		if l.step.Class.Speculative && d.SpecPerStep >= 0 {
			spec = d.SpecPerStep
		}
		lam := rate * r.Rate / st.Rate
		ld := aggLoad{xc: r.Computed, l: r.Prompt, md: d.Output / (1 + spec), kvq: r.Prompt + d.Output/2}
		t, _, why := l.step.solve(lam, ld)
		if why != "" {
			return 0, "a pod's rate has no step time on the aggregated TPOT line: " + why, true
		}
		s += r.Rate * t / (1 + spec)
		w += r.Rate
	}
	if !(w > 0) {
		return 0, "the step's pods read no output length or prompt to price the TPOT at", false
	}
	tpot = s / w
	if !(tpot > 0) || math.IsInf(tpot, 0) || math.IsNaN(tpot) {
		return 0, "the aggregated TPOT line priced no positive TPOT at this step", false
	}
	return tpot, "", false
}

// KneeRate is the aggregated knee of st on the line: the highest rate at
// which every serving pod of st, priced at its share of the rate as
// MeanTPOT splits it, still has a step time. ok is false where the line is
// not identified, the step has no rate to split, MeanTPOT refuses it for
// another reason, or no rate up to 2^30 times the step's own saturates.
func (l AggTPOTLine) KneeRate(st MixtureStep) (float64, bool) {
	if l.Unidentified != "" || !(st.Rate > 0) {
		return 0, false
	}
	saturated := func(rate float64) (sat, ok bool) {
		_, why, s := l.MeanTPOT(st, rate)
		return s, why == "" || s
	}
	lo, hi := 0.0, st.Rate
	for i := 0; ; i++ {
		s, ok := saturated(hi)
		if !ok {
			return 0, false
		}
		if s {
			break
		}
		if i == 30 {
			return 0, false
		}
		lo, hi = hi, 2*hi
	}
	for range 60 {
		mid := (lo + hi) / 2
		if s, _ := saturated(mid); s {
			hi = mid
		} else {
			lo = mid
		}
	}
	return lo, lo > 0
}

// AggLineSteps is cycles cut into steps of step, each its cycles pooled
// (MixtureStepOf) with the router's arrivals over them: the steps the
// aggregated TPOT line is fitted on where the aggregated TTFT model fitted
// none, as on a recording that read no router TTFT. The line reads the
// pods' own ITL, KV fill, running sequences and prefill tokens a step, not
// the router, so a step is left out only where it is not stationary
// (MixtureBacklogged) or its pods read no rate.
func AggLineSteps(cycles []FitCycle, step time.Duration) []MixtureStep {
	cycles = sortedByTime(cycles)
	order, anchors := stepAnchors(cycles, step)
	var out []MixtureStep
	for _, k := range order {
		at := cycles[anchors[k]].At
		from := k.Add(-time.Nanosecond)
		if MixtureBacklogged(cycles, from, at) != "" {
			continue
		}
		st := MixtureStepOf(MixtureCyclesIn(cycles, from, at), at)
		if !(st.Rate > 0) {
			continue
		}
		st.Arrival, st.ArrivalKnown = ArrivalIn(cycles, from, at)
		out = append(out, st)
	}
	return out
}
