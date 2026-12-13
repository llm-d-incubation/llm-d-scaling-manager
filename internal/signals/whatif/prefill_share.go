package whatif

import (
	"fmt"
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// The prefill share of an aggregated replica (the expert review's item B3,
// llm-systems F6).
//
// An aggregated pod computes the prompts it admits inside its decode steps.
// With x prefill tokens a step at c seconds a token, and x = R_p*ITL for R_p
// prefill tokens a second, a step takes
//
//	ITL = (B + A*k) / (1 - c*R_p)
//
// where rho = c*R_p is the prefill share of the GPU's time. The pod's own
// low-load prefill cost a token (itl.SequenceLine.PrefillSecPerToken) reads
// c, so one shape is enough: the shape term of the analyzer
// (saturation.SwitchITLAggregatedShapeTerm) reads c off the slopes of two
// shapes or more. The line is then the decode step's own, fitted on readings
// with their share taken out (itl.SequenceLine.Deflated), and a price at a
// fleet rate reads it stretched at that rate's share, rho =
// lambda_rep*I_eff*b: the knee and the fill at a rate are each the fixed
// point of the share they price.

// PrefillShare is the prefill an aggregated replica computes beside its
// decode steps. The zero value is none.
type PrefillShare struct {
	// SecPerToken is b, the seconds a prefill token costs the replica,
	// read as a request's prefill time over the prompt tokens it computed
	// (itl.SequenceLine.PrefillSecPerToken). On an aggregated pod with
	// chunked prefill that wall time also holds the decode work of the
	// steps the prompt shared, so b may read high; the readings of the
	// fewest sequences, where little decode shares a step, limit that
	// bias but do not remove it.
	SecPerToken float64
	// TokensPerRequest is I_eff, the prompt tokens a request makes the
	// replica compute.
	TokensPerRequest float64
}

// IsZero reports a share that stretches nothing.
func (p PrefillShare) IsZero() bool {
	return !(p.SecPerToken > 0) || !(p.TokensPerRequest > 0) || !Finite(p.SecPerToken) || !Finite(p.TokensPerRequest)
}

// Rho is the share of the replica's time prefill takes at lam requests a
// second on it.
func (p PrefillShare) Rho(lam float64) float64 { return lam * p.TokensPerRequest * p.SecPerToken }

// maxRate is the most requests a second one replica can take before the
// share reaches itl.SequenceLineMaxPrefillShare: past it 1/(1 - rho) is not
// priced.
func (p PrefillShare) maxRate() float64 {
	return itl.SequenceLineMaxPrefillShare / (p.TokensPerRequest * p.SecPerToken)
}

// atRate is d at fleet rate rate: its line, batch term and floors stretched by
// 1/(1 - rho) at the rate's share a replica, and no share left. A rate whose
// share is at or past the cap is stretched at the cap; callers refuse it
// first.
func (d Decode) atRate(rate float64) Decode {
	lam := max(rate, 0) / float64(max(d.Replicas, 1))
	rho := min(d.Prefill.Rho(lam), itl.SequenceLineMaxPrefillShare)
	d = d.stepsTimes(1 / (1 - rho))
	d.Prefill = PrefillShare{}
	return d
}

// Scaled is d with every step s times as long (stepsTimes), so every TPOT
// it prices is s times the one d prices at the same fill. A line on the
// default intercept (OnDefaultB) is d as it stands: its B is a guess, not
// a step measured, and scaled it would read as measured
// (MeasuredIntercept). The scale is kept (StepScale): a scale under 1
// moves the latency, never the capacity (the knee, the fill a rate sets,
// the admission chain: capacity), which stays the unscaled one's; a scale
// over 1 lowers both. s is to be finite and positive: Scaled does not check
// it. A scale at or under 0, or NaN, gives steps of 0 or NaN that the knee
// and capacity do not hold to the unscaled ones (they read a StepScale of
// at most 0, or NaN, as none), so callers check s first, as the planner's
// TPOT anchor does.
func (d Decode) Scaled(s float64) Decode {
	if d.onDefaultB() {
		return d
	}
	out, prev := d.stepsTimes(s), d.StepScale
	// !(prev > 0), not prev <= 0: a NaN scale reads as none, deliberately.
	if !(prev > 0) {
		prev = 1
	}
	out.StepScale = s * prev
	return out
}

// stepsTimes is d with its line, batch term and floors below the band
// times s.
func (d Decode) stepsTimes(s float64) Decode {
	d.Line = itl.Model{A: d.Line.A * s, B: d.Line.B * s}
	d.Batch.Slope *= s
	d.BelowBand.LeastITL *= s
	if m := d.BelowBand.ByCount; itl.ValidModel(m.A, m.B) {
		d.BelowBand.ByCount = itl.Model{A: m.A * s, B: m.B * s}
	}
	return d
}

// shareKnee is the fleet's knee with the share: the rate K at which the
// line stretched at K's own share saturates, K = kneeRate(atRate(K)). The
// knee of the stretched line falls as the rate rises, so the fixed point is
// bisected; a share that reaches its cap first caps the knee there.
func (d Decode) shareKnee() float64 {
	top := d.Prefill.maxRate() * float64(d.Replicas)
	if d.atRate(top).kneeRate() >= top {
		return top
	}
	lo, hi := 0.0, top
	for range 100 {
		mid := (lo + hi) / 2
		if mid == lo || mid == hi {
			break
		}
		if d.atRate(mid).kneeRate() > mid {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// shareKneeAnswer is KneeRate with the share: the knee's fixed point, read
// on the line stretched there.
func (d Decode) shareKneeAnswer() Answer {
	knee := d.shareKnee()
	a := d.atRate(knee).kneeAnswer()
	a.Value, a.Basis.KneeRate = knee, knee
	return a
}

// shareCeilingKnee is ceilingKnee with the share: the fleet rate C at which
// each replica, its steps stretched at C's own share, runs the measured
// ceiling's sequences, C = atRate(C).ceilingKnee(). The ceiling's rate on the stretched line falls as the rate
// rises, so the fixed point is bisected under knee, the share's knee. ok
// is false with no ceiling, or one not under the knee, which then holds
// nothing.
func (d Decode) shareCeilingKnee(knee float64) (rate float64, ok bool) {
	if !(d.Measured.Ceiling() > 0) || !FinitePositive(knee) {
		return 0, false
	}
	// at is the ceiling's rate on the line stretched at r's share; past
	// the stretched knee the ceiling holds nothing there.
	at := func(r float64) float64 {
		if ck, _, ok := d.atRate(r).ceilingKnee(); ok {
			return ck
		}
		return math.Inf(1)
	}
	if at(knee) >= knee {
		return 0, false
	}
	lo, hi := 0.0, knee
	for range 100 {
		mid := (lo + hi) / 2
		if mid == lo || mid == hi {
			break
		}
		if at(mid) > mid {
			lo = mid
		} else {
			hi = mid
		}
	}
	if _, _, ok := d.atRate(lo).ceilingKnee(); !ok || !(lo > 0) {
		return 0, false
	}
	return lo, true
}

// shareFillAtRate is FillAtRate with the share.
func (d Decode) shareFillAtRate(rate float64) Result {
	if u := checkRate(rate); u != nil {
		return *u
	}
	knee := d.shareKnee()
	if rate >= knee {
		return refuse(Saturated, fmt.Sprintf("rate %.4g r/s at or above the knee %.4g r/s, with the prefill share", rate, knee))
	}
	return withKnee(d.atRate(rate).fillAtRate(rate), knee)
}

// shareSLOAtReplicas is SLOAtReplicas with the share: the knee's fixed
// point, and the TPOTs on the line stretched at the operating rate's share.
func (d Decode) shareSLOAtReplicas(q ReplicasQuery) DecodeSLO {
	kneeAnswer := d.shareKneeAnswer()
	knee := kneeAnswer.Value
	plain := d
	plain.Prefill = PrefillShare{}
	var rate float64
	var rateBy []Bound
	switch {
	case q.Rate != 0 && q.Headroom != 0, q.Rate != 0 && (!Finite(q.Rate) || q.Rate < 0),
		q.Rate == 0 && !(q.Headroom > 0 && q.Headroom < 1):
		// The query's own refusals, as SLOAtReplicas words them.
		out := SLOAtReplicas(plain, q)
		out.KneeRate = kneeAnswer
		return out
	case q.Rate != 0:
		rate = q.Rate
	default:
		rate, rateBy = q.Headroom*knee, []Bound{BoundOperatingPoint}
		// The measured ceiling with the share (shareCeilingKnee): the
		// operating point is held to it, not to headroom times it, as
		// SLOAtReplicas holds it. A rate asked past it is refused by the
		// SLOAtReplicas below, on the line stretched at that rate.
		if ck, ok := d.shareCeilingKnee(knee); ok && ck < rate {
			rate, rateBy = ck, []Bound{BoundMeasuredSequences}
		}
	}
	if rate >= knee {
		// The forward never refuses (SLOAtReplicas): the TPOTs at
		// saturation on the line stretched at the knee's share, the rate
		// refused.
		u := refuse(Saturated, fmt.Sprintf("rate %.4g r/s at or above the knee %.4g r/s, with the prefill share", rate, knee))
		out := SLOAtReplicas(d.atRate(knee), ReplicasQuery{Rate: math.MaxFloat64, PercentileTarget: q.PercentileTarget})
		out.KneeRate, out.Rate = kneeAnswer, u
		return out
	}
	out := SLOAtReplicas(d.atRate(rate), ReplicasQuery{Rate: rate, PercentileTarget: q.PercentileTarget})
	out.KneeRate = kneeAnswer
	if a, ok := out.Rate.(Answer); ok {
		a.Basis.BoundBy = rateBy
		out.Rate = a
	}
	out.Rate, out.MeanTPOT = withKnee(out.Rate, knee), withKnee(out.MeanTPOT, knee)
	if out.PercentileTPOT != nil {
		out.PercentileTPOT = withKnee(out.PercentileTPOT, knee)
	}
	return out
}

// shareRateForTPOT is RateForTPOT with the share: the rate R at which the
// line stretched at R's own share just holds the target, R =
// RateForTPOT(atRate(R)). The rate the stretched line allows falls as R
// rises, so the fixed point is bisected under the knee, and the operating
// point is headroom times the share's knee.
func (d Decode) shareRateForTPOT(q RateQuery) Result {
	knee := d.shareKnee()
	first := RateForTPOT(d.atRate(0), q)
	if _, refused := first.(Unanswerable); refused {
		return first
	}
	allowed := func(rate float64) float64 {
		if a, ok := RateForTPOT(d.atRate(rate), RateQuery{Target: q.Target, Headroom: 1}).(Answer); ok {
			return a.Value
		}
		return 0
	}
	lo, hi := 0.0, knee
	for range 100 {
		mid := (lo + hi) / 2
		if mid == lo || mid == hi {
			break
		}
		if allowed(mid) > mid {
			lo = mid
		} else {
			hi = mid
		}
	}
	rate := lo
	capped := q.Headroom < 1 && rate > q.Headroom*knee
	if capped {
		rate = q.Headroom * knee
	}
	// The measured ceiling with the share caps the rate as it stands, not
	// scaled by the headroom (ceilingKnee), and names it alone, as
	// RateForTPOT does.
	ck, atCeiling := d.shareCeilingKnee(knee)
	atCeiling = atCeiling && ck < rate
	if atCeiling {
		rate, capped = ck, false
	}
	res := RateForTPOT(d.atRate(rate), RateQuery{Target: q.Target, Headroom: 1})
	a, ok := res.(Answer)
	if !ok {
		return res
	}
	a.Basis.Uncapped = lo
	a.Value = rate
	if capped {
		a.Basis.BoundBy = append([]Bound{BoundOperatingPoint}, a.Basis.BoundBy...)
	}
	if atCeiling {
		a.Basis.BoundBy = []Bound{BoundMeasuredSequences}
	}
	return withKnee(a, knee)
}

// withKnee is r with its basis's knee set to knee, where r is an answer.
func withKnee(r Result, knee float64) Result {
	if a, ok := r.(Answer); ok {
		a.Basis.KneeRate = knee
		return a
	}
	return r
}
