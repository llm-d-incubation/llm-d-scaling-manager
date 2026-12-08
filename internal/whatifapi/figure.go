package whatifapi

import (
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The units a figure is in.
const (
	unitRate    = "r/s"
	unitSeconds = "s"
)

// figureOf is r on the wire, in unit: an answer's value and what it rests on,
// or a refusal with no number. worseIsHigh says which side of a span a refused
// corner takes: the higher TTFT, or the lower rate. A nil r (a question not
// asked) is the zero Figure; callers leave it out.
func figureOf(r whatif.Result, unit string, worseIsHigh bool) Figure {
	switch v := r.(type) {
	case whatif.Answer:
		f := Figure{Value: ptr(v.Value), Unit: unit, Sensitivity: spanOf(v.Sensitivity, worseIsHigh), Flags: FlagNames(v.Flags)}
		if v.Band != nil {
			f.Band = &FigureBand{Lo: v.Band.Lo, Hi: v.Band.Hi, Blocks: v.Band.Blocks}
			if c := v.Band.Calibration; c != nil {
				f.Band.Calibration = BandCalibrationOf(c)
			}
		}
		if k := v.Basis.Kappa; k != nil {
			f.Kappa = ptr(*k)
		}
		for _, b := range v.Basis.BoundBy {
			f.BoundBy = append(f.BoundBy, string(b))
		}
		if v.Basis.Uncapped > 0 {
			f.Uncapped = ptr(v.Basis.Uncapped)
		}
		if v.Basis.Floor > 0 {
			f.Floor = ptr(v.Basis.Floor)
		}
		if t := v.Basis.TTFT; t != nil {
			if t.Floor > 0 {
				f.Floor = ptr(t.Floor)
			}
			if t.PrefillOnlyRate > 0 {
				f.PrefillOnlyRate = ptr(t.PrefillOnlyRate)
			}
			if t.FixedSeconds > 0 {
				f.FixedSeconds = ptr(t.FixedSeconds)
			}
		}
		if b := v.Basis.Batch; b != nil {
			f.BatchBeyondFit = &BatchBeyondFit{Priced: b.Priced, Fitted: b.Fitted, Ranks: b.Ranks}
		}
		if g := v.Basis.LoopGain; g != nil {
			f.LoopGain = LoopGainOf(*g)
		}
		f.Estimate = decodeFallbackEstimate(v, unit)
		return f
	case whatif.TTFT:
		f := Figure{Value: ptr(v.Seconds), Unit: unitSeconds, Sensitivity: spanOf(v.Sensitivity, true), Flags: FlagNames(v.Flags)}
		if v.Floor > 0 {
			f.Floor = ptr(v.Floor)
		}
		if v.Continuous > 0 {
			f.Continuous = ptr(v.Continuous)
		}
		if v.Streamed > 0 {
			f.Streamed = ptr(v.Streamed)
		}
		f.Steps = TTFTStepsOf(v.Steps)
		f.NonStreamed = NonStreamedOf(v.NonStreamed)
		f.Estimate = ttftFallbackEstimate(v)
		return f
	case whatif.Unanswerable:
		return Figure{Refused: refusalOf(v)}
	}
	return Figure{}
}

// decodeFallbackEstimate is the estimate of a figure priced on the decode
// fallback line (whatif.DecodeFallbackLine): its own value, from
// EstimateDecodeFallback, with whatif.DecodeFallbackBand's band either
// side, or the band the planner chose by class (whatif.Basis.DecodeBand).
// A figure priced on the decode class prior (whatif.DecodeClassPrior) is
// banded the same way, by the prior's band. nil for any other answer.
func decodeFallbackEstimate(a whatif.Answer, unit string) *Estimate {
	prior := slices.Contains(a.Flags, whatif.DecodeClassPrior)
	if !prior && !slices.Contains(a.Flags, whatif.DecodeFallbackLine) || !whatif.Finite(a.Value) {
		return nil
	}
	b := whatif.DecodeFallbackBand
	if a.Basis.DecodeBand != nil {
		b = *a.Basis.DecodeBand
	}
	reason := "priced on the decode fallback line: no full ITL line fits the window, so the line runs through the floor " +
		"read below the band with the readings' slope about it; provisional, "
	if prior {
		reason = "priced on the decode class prior: too few readings for any line of the variant's own, so the line runs " +
			"through the latest readings at the slope over intercept its model class holds; provisional, "
	}
	clusters := b.Recordings
	if b.Clusters > 0 {
		clusters = b.Clusters
	}
	return &Estimate{Value: ptr(a.Value), Unit: unit, Source: string(b.EstimateSourceOf()), Reason: reason + b.Words(),
		Band: &EstimateBand{Lo: a.Value / b.Factor, Hi: ptr(a.Value * b.Factor), Factor: b.Factor, Spread: ptr(b.Spread()),
			Wide: b.Wide(), Coverage: b.Coverage, Calibration: b.Calibration, Clusters: clusters}}
}

// ttftFallbackEstimate is the estimate of a TTFT the TTFT fallback priced
// (whatif.TTFT.Fallback): its own value, from EstimateTTFTFallback, its
// basis the refusal it stands in for, with its band, the upper side widened
// past the served peak. nil for the model's own figure.
func ttftFallbackEstimate(t whatif.TTFT) *Estimate {
	fb := t.Fallback
	if fb == nil || !whatif.Finite(t.Seconds) {
		return nil
	}
	b := fb.Band
	band := &EstimateBand{Lo: fb.Lo, Hi: ptr(fb.Hi), Factor: fb.HiFactor, Wide: fb.HiFactor > whatif.EstimateWideFactor,
		Coverage: b.Coverage, Calibration: b.Calibration, Clusters: b.Recordings}
	if fb.HiFactor == b.Factor {
		band.Spread = ptr(b.Spread())
	}
	return &Estimate{Value: ptr(t.Seconds), Unit: unitSeconds, Source: string(whatif.EstimateTTFTFallback),
		ModelRefused: string(fb.Refused), Reason: fb.FallbackWords(), Band: band}
}

// LoopGainOf is g on the wire.
func LoopGainOf(g whatif.LoopGain) *LoopGain {
	return &LoopGain{Gain: g.Gain, KneeGain: g.KneeGain, Move: g.Move, Saturates: g.Saturates}
}

// TTFTFromLowerBoundVP says a TTFT carrying flags is priced from a V_P that
// is only a lower bound (whatif.VPLowerBound), not a stated one
// (whatif.AssumedVP). Its V_P terms, the prompt's work and the queue's
// wait, read high; its other terms (the fixed latency, the decode and
// router terms, the engine's sharing beyond the prompt's own work) are
// point estimates or not priced, and can read low by more. So the figure is
// not a bound either way: it is a point figure, scored apart in a backtest
// (UnscoredVPLowerBound), and over its target its miss is not known
// (issue llm-d-incubation/llm-d-scaling-manager#515).
func TTFTFromLowerBoundVP(flags []whatif.Flag) bool {
	return slices.Contains(flags, whatif.VPLowerBound) && !slices.Contains(flags, whatif.AssumedVP)
}

// lowerBoundVPFigure says f is a latency priced from a lower bound of V_P
// (TTFTFromLowerBoundVP), read from its flags.
func lowerBoundVPFigure(f Figure) bool {
	return f.Value != nil && f.Unit == unitSeconds && slices.Contains(f.Flags, string(whatif.VPLowerBound)) &&
		!slices.Contains(f.Flags, string(whatif.AssumedVP))
}

// refusalOf is a refusal on the wire.
func refusalOf(u whatif.Unanswerable) *Refusal {
	r := &Refusal{Reason: string(u.Reason), Detail: u.Detail, Flags: FlagNames(u.Flags), AssumedTermDecides: u.AssumedTermDecides,
		FixedSteps: TTFTStepsOf(u.FixedSteps)}
	if u.Band != nil {
		r.Band = &Band{Lo: u.Band.Lo, Hi: u.Band.Hi}
	}
	return r
}

// spanOf is a span on the wire: a refused corner leaves its worse side with no
// number, as the CLI prints the reason in that side's place.
func spanOf(s *whatif.Sensitivity, worseIsHigh bool) *Span {
	if s == nil {
		return nil
	}
	out := &Span{Lo: ptr(s.Lo), Hi: ptr(s.Hi)}
	switch {
	case s.Refused == "":
	case worseIsHigh:
		out.Hi, out.HiRefused = nil, string(s.Refused)
	default:
		out.Lo, out.LoRefused = nil, string(s.Refused)
	}
	return out
}

// FlagNames is flags as strings, nil with none: how every flag reaches the
// wire.
func FlagNames(flags []whatif.Flag) []string {
	if len(flags) == 0 {
		return nil
	}
	out := make([]string, len(flags))
	for i, f := range flags {
		out[i] = string(f)
	}
	return out
}

// ptr is a pointer to a copy of x.
func ptr(x float64) *float64 { return &x }

// valueOf is an answered figure's value; ok false on a refusal or nil.
func valueOf(r whatif.Result) (float64, bool) {
	switch v := r.(type) {
	case whatif.Answer:
		return v.Value, true
	case whatif.TTFT:
		return v.Seconds, true
	}
	return 0, false
}

// refusedFigure is a figure that is the refusal u.
func refusedFigure(u *Refusal) Figure {
	c := *u
	c.Flags = slices.Clone(u.Flags)
	return Figure{Refused: &c}
}

// Validation is the calibration envelope's verdict on a figure
// (whatif.Envelope; docs/guides/capacity-planner/accuracy.md): the measured
// row whose region holds it, or why none does.
type Validation struct {
	Validated bool `json:"validated"`
	// Label is the verdict in words: "validated in-sample: error -5..+18%
	// (min-max, n=6 load levels, 12 readings; q32 staircase)", or "OUTSIDE
	// VALIDATED REGION (why)".
	Label string `json:"label"`
	// Source, Shape, ErrorLo, ErrorHi, Spread, Readings, Levels and Holdout
	// are the row that holds the figure, absent outside it. The errors are
	// signed shares, the model over the measured figure less 1; one absent
	// is unbounded on its side. Spread is the kind of range they are
	// ("min-max", "p10-p90", "bracket" or "one-sided"); Readings the
	// readings the range rests on, Levels the independent load levels among
	// them; Holdout is set with every row, true only for a row whose run
	// never tuned the planner and false for an in-sample one, and absent
	// outside every row.
	Source   string   `json:"source,omitempty"`
	Shape    string   `json:"shape,omitempty"`
	ErrorLo  *float64 `json:"errorLo,omitempty"`
	ErrorHi  *float64 `json:"errorHi,omitempty"`
	Spread   string   `json:"spread,omitempty"`
	Readings int      `json:"readings,omitempty"`
	Levels   int      `json:"levels,omitempty"`
	Holdout  *bool    `json:"holdout,omitempty"`
	// Outside is why no row holds the figure.
	Outside string `json:"outside,omitempty"`
}

// ValidationOf is v on the wire.
func ValidationOf(v whatif.Validation) *Validation {
	w := &Validation{Validated: v.Validated(), Label: v.String(), Outside: v.Outside}
	if r := v.Row; r != nil {
		w.Source, w.Shape, w.ErrorLo, w.ErrorHi, w.Readings = r.Source, r.Shape, r.ErrorLo, r.ErrorHi, r.Readings
		holdout := r.Holdout
		w.Spread, w.Levels, w.Holdout = r.Spread, r.Levels, &holdout
	}
	return w
}

// validate is f with the shipped envelope's verdict on it, as a figure of
// kind at statistic q, priced at share of its knee (0: none); a refused
// figure has no number to judge, and is f as it is.
func validate(f Figure, kind whatif.FigureKind, q float64, class whatif.FigureClass, share float64) Figure {
	return judged(f, whatif.Figure{Kind: kind, Percentile: q, Class: class, KneeShare: share})
}

// validateRate is validate for a rate at a target, judged as the CLI judges
// it (whatif.RateFigure): by what bound it, at its share of the lower knee.
func validateRate(f Figure, q float64, class whatif.FigureClass, lowerKnee float64) Figure {
	if f.Value == nil {
		return f
	}
	return judged(f, whatif.RateFigure(*f.Value, f.BoundBy, q, class, lowerKnee, nil))
}

// judged is f with the verdict on wf, which takes f's flags.
func judged(f Figure, wf whatif.Figure) Figure {
	if f.Value == nil {
		return f
	}
	wf.Flags = make([]whatif.Flag, len(f.Flags))
	for i, name := range f.Flags {
		wf.Flags[i] = whatif.Flag(name)
	}
	v := whatif.DefaultEnvelope().Judge(wf)
	f.Validation = ValidationOf(v)
	if v.Validated() {
		// A figure the measured run covered is not flagged unvalidated beside
		// its own label, as the CLI's (settled).
		f.Flags = slices.DeleteFunc(slices.Clone(f.Flags), func(name string) bool { return name == string(whatif.UnvalidatedTTFT) })
		if len(f.Flags) == 0 {
			f.Flags = nil
		}
	}
	return f
}

// shareOf is rate over knee; 0 where either is not a figure.
func shareOf(rate, knee float64) float64 {
	if !(rate > 0 && knee > 0) {
		return 0
	}
	return rate / knee
}

// PastKnee is whatif.PastKnee on the wire: f is a figure at a rate the
// replicas do not carry, refused Saturated or answered in place of that
// refusal (whatif.PastKneeFlags). A target is never met there, and a
// backtest scores no such figure against a measurement.
func (f Figure) PastKnee() bool {
	if f.Refused != nil {
		return f.Refused.Reason == string(whatif.Saturated)
	}
	return slices.Contains(f.Flags, string(whatif.RefusedReason(whatif.Saturated)))
}

// refusedReason is the refusal f stands for: its own, or Saturated for a
// figure answered past the knee (PastKnee). ok is false for a figure that
// stands for none.
func refusedReason(f Figure) (reason string, ok bool) {
	switch {
	case f.Refused != nil:
		return f.Refused.Reason, true
	case f.PastKnee():
		return string(whatif.Saturated), true
	}
	return "", false
}
