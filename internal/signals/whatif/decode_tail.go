package whatif

import (
	"fmt"
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// The analytic decode tail (docs/plans/engine/model-port-1208.md, components
// 2 and 5): R_q, the q-th percentile of per-request TPOT over its mean, from
// the decode station's own state instead of a TPOT histogram. Histograms read
// R_q off bucket edges (1.14-1.98 where per-request rows read 1.01-1.07), so a
// ratio learned from them over-asks.
//
// Non-speculative engine (the steady C26 tail in its C30 form). A request's
// TPOT is its lifetime mean of the step time T = a + s N, s the per-sequence
// cost and N the running sequences. Its spread over requests is the spread of
// the lifetime-mean occupancy, lognormal with log-variance
//
//	v = u^2 (2/3) / max(Nbar, 1),   u = s Nbar / (a + s Nbar),
//
// the share of the step the co-resident load takes, so R_q = exp(z_q sqrt(v)
// - v/2). As the load falls to 0, R_q falls to 1.
//
// Speculative engine (R8-T, MTP k tokens a step, Accepted of them taken on
// average). A step emits 1 + a tokens, a request's a varies with its content,
// and the TPOT law is a mixture over the per-request acceptance of 1 / (1 + a)
// times a lognormal of log-variance SpecTailV0: the per-position acceptance
// is a logistic chain (SpecTailDecay by position, SpecTailAcceptSpread the
// per-request logit spread) solved so its mean is Accepted, and a request's
// own acceptance has the binomial spread of its out / (1 + Accepted) steps.
//
// The margin m_q is sized to the replica decision: the least margin for
// which a residual flips at most 2 % of replica questions to too few.
// RatioAt applies it, so the existing fill search solves
// T = SLO / (R_q exp(m_q)) at the target.
//
// C36 (adopted 2026-12-08, replacing C31): one mean for the forward and the
// inverse. The tail at fleet rate lam is M(lam) R_q exp(m), M the Decode's
// own mean at the fill the rate sets (its line, held-before residence and
// slot cap), R_q read at the sequences that fill holds. The forward (the
// TPOT at a load) prices it at m = 0 (Centre); the inverse (the rate, or
// the replicas, that meet an SLO) at m_q, so a replica answer is the root
// of the forward prediction with the margin. Past the slots the forward is
// the saturation latency, flagged (SLOAtReplicas).

// Constants of the speculative tail (R8-T, calibrated on the lab MTP runs).
const (
	// SpecTailV0 is the log-variance of a speculative request's TPOT left
	// once its acceptance is known.
	SpecTailV0 = 0.001060170223715376
	// SpecTailAcceptSpread is the sd of the per-request acceptance logit.
	SpecTailAcceptSpread = 1.3843324734354525
)

// SpecTailDecay is the acceptance logit's offset by draft position (the
// first position's is 0); a position past the last takes the last.
var SpecTailDecay = [...]float64{0.0, -5.430295577890616, -2.282208319030815}

// The C36 tail margins, ln units, by percentile (dt36 calibration on the
// K-A runs; C31's were 0.0265 and 0.065).
const (
	TailMarginP90 = 0.044
	TailMarginP95 = 0.0535
)

// AnalyticTPOTTail marks a TPOT percentile priced on the analytic tail
// (AnalyticTail) rather than a histogram's R_q.
const AnalyticTPOTTail Flag = "AnalyticTPOTTail"

// TailMargin is m_q for a percentile q: TailMarginP90 up to p90,
// TailMarginP95 above it, 0 for the median and below. Only p90 and p95 were
// calibrated; other percentiles take the next one up.
func TailMargin(q float64) float64 {
	switch {
	case q <= 0.5:
		return 0
	case q <= 0.9:
		return TailMarginP90
	default:
		return TailMarginP95
	}
}

// SpecDecode is a speculative engine's decode: Tokens drafted a step (k, the
// speculative config's num_speculative_tokens) and Accepted, the accepted
// draft tokens a step as measured. The zero value is a non-speculative
// engine.
type SpecDecode struct {
	Tokens   int
	Accepted float64
}

// Speculating reports whether the speculative tail applies: a drafting
// engine whose drafts are accepted. A drafting engine that accepts nothing
// decodes like a non-speculative one.
func (s SpecDecode) Speculating() bool { return s.Tokens >= 1 && s.Accepted > 0 }

// TailRatio is R_q at the step-load share u and the mean running sequences
// nbar of the busiest pod, for a request of outputTokens: the steady tail for
// a non-speculative engine, the acceptance mixture for a speculating one.
func TailRatio(q, u, nbar float64, spec SpecDecode, outputTokens float64) float64 {
	if spec.Speculating() {
		return tailRatio(q, u, nbar, spec, outputTokens, SpecTailV0, 0)
	}
	return tailRatio(q, u, nbar, spec, outputTokens, 0, 1)
}

// tailRatio is the reference law with its two variance terms stated: v0 the
// base log-variance, fano the weight of the occupancy term.
func tailRatio(q, u, nbar float64, spec SpecDecode, outputTokens, v0, fano float64) float64 {
	v := v0
	if nbar > 0 && Finite(u) {
		v += fano * u * u * (2.0 / 3.0) / max(nbar, 1)
	}
	z := math.Sqrt2 * math.Erfinv(2*q-1)
	if !spec.Speculating() {
		return math.Exp(z*math.Sqrt(v) - v/2)
	}
	cen, wt := acceptComponents(spec.Tokens, spec.Accepted, outputTokens)
	mean := 0.0
	lo, hi := math.Inf(1), math.Inf(-1)
	for i, c := range cen {
		mean += wt[i] * c
		lo, hi = min(lo, c), max(hi, c)
	}
	s := math.Sqrt(v)
	if !(s > 0) {
		s = 1e-12
	}
	lo, hi = lo*math.Exp(-8*s)*0.5, hi*math.Exp(8*s)*2
	for range 60 {
		mid := math.Sqrt(lo * hi)
		p := 0.0
		for i, c := range cen {
			p += wt[i] * normalCDF((math.Log(mid)-(math.Log(c)-v/2))/s)
		}
		if p >= q {
			hi = mid
		} else {
			lo = mid
		}
	}
	return hi / mean
}

func normalCDF(z float64) float64 { return 0.5 * math.Erfc(-z/math.Sqrt2) }

func expit(x float64) float64 { return 1 / (1 + math.Exp(-x)) }

// acceptChain is the mean and variance of the accepted tokens of one step
// whose position i is accepted with probability rho[i], given every earlier
// one was.
func acceptChain(rho []float64) (mean, variance float64) {
	p, e2 := 1.0, 0.0
	for i, r := range rho {
		p *= r
		mean += p
		e2 += p * float64(2*(i+1)-1)
	}
	return mean, max(e2-mean*mean, 0)
}

// acceptComponents is the per-request acceptance mixture: centres 1 / (1 + a)
// and their weights, over the acceptance logit (tailGX40) and the request's
// own binomial spread (tailFX8). One component 1 without acceptance.
func acceptComponents(k int, accepted, outputTokens float64) (centres, weights []float64) {
	if !(k >= 1 && accepted > 0) {
		return []float64{1}, []float64{1}
	}
	dec := make([]float64, k)
	for i := range dec {
		dec[i] = SpecTailDecay[min(i, len(SpecTailDecay)-1)]
	}
	rho := make([]float64, k)
	chain := func(level, eta float64) (float64, float64) {
		for i := range rho {
			x := level + dec[i]
			if i > 0 {
				x += eta
			}
			rho[i] = expit(x)
		}
		return acceptChain(rho)
	}
	meanAt := func(level float64) float64 {
		m := 0.0
		for g, x := range tailGX40 {
			mg, _ := chain(level, SpecTailAcceptSpread*x)
			m += tailGW40[g] * mg
		}
		return m
	}
	target := min(accepted, 0.999*float64(k))
	lo, hi := -15.0, 15.0
	for range 60 {
		mid := 0.5 * (lo + hi)
		if meanAt(mid) < target {
			lo = mid
		} else {
			hi = mid
		}
	}
	level := 0.5 * (lo + hi)
	n := 1.0
	if outputTokens > 1 {
		n = max(outputTokens/(1+accepted), 1)
	}
	centres = make([]float64, 0, len(tailGX40)*len(tailFX8))
	weights = make([]float64, 0, cap(centres))
	for g, x := range tailGX40 {
		mg, vg := chain(level, SpecTailAcceptSpread*x)
		sd := math.Sqrt(vg / n)
		for f, y := range tailFX8 {
			a := max(mg+sd*y, 0)
			centres = append(centres, 1/(1+a))
			weights = append(weights, tailGW40[g]*tailFW8[f])
		}
	}
	return centres, weights
}

// AnalyticTail is R_q of a decode pod, read at its KV fill, with the C36
// margin. A TPOTRatio carrying one prices its percentile on it (TPOTRatio.At),
// so the fill search of the existing decode model solves
// ITL(k) R_q(k) exp(m_q) = SLO.
type AnalyticTail struct {
	// Q is the percentile, in (0, 1).
	Q float64
	// Margin is m_q, ln units (TailMargin).
	Margin float64
	// LineA and LineB are the pod's ITL line, ITL(k) = LineB + LineA k:
	// LineB the step's fixed cost, LineA k the running sequences' share.
	LineA, LineB float64
	// CapacityTokens is the pod's KV capacity in tokens, and TokensPerSeq a
	// running sequence's mean KV tokens (prompt + output/2): fill k holds
	// k CapacityTokens / TokensPerSeq sequences.
	CapacityTokens, TokensPerSeq float64
	// OutputTokens is the asked mean output, which sets a speculating
	// request's own acceptance spread.
	OutputTokens float64
	// Spec is the engine's speculative decode; zero for none.
	Spec SpecDecode
	// SingleStepShare is the decode's eps (Decode.SingleStepShare): the
	// mean step at fill k is LineB (1 - eps pi1(n)) + LineA k, n the running
	// sequences there. The share u stays on the batched LineB, as the C38
	// reference reads it.
	SingleStepShare float64
	// StepEngines is the decode's (Decode.StepEngines): the running
	// sequences split over that many engines, each stepping its own batch.
	// A request's spread and pi1 are its own engine's; 0 or 1 is one.
	StepEngines int
}

// NewAnalyticTail is the tail of d's pod for percentile q, at the asked
// running-sequence size tokensPerSeq and output outputTokens, with the C36
// margin.
func NewAnalyticTail(d Decode, q, tokensPerSeq, outputTokens float64, spec SpecDecode) AnalyticTail {
	return AnalyticTail{
		Q: q, Margin: TailMargin(q),
		LineA: d.Line.A, LineB: d.Line.B,
		CapacityTokens: d.CapacityTokens, TokensPerSeq: tokensPerSeq,
		OutputTokens: outputTokens, Spec: spec, SingleStepShare: d.SingleStepShare,
		StepEngines: d.StepEngines,
	}
}

// check refuses a tail that cannot price a percentile.
func (t AnalyticTail) check() *Unanswerable {
	if !(t.Q > 0 && t.Q < 1) || !Finite(t.Margin) || !(t.LineA > 0) || !(t.LineB > 0) ||
		!(t.CapacityTokens > 0) || !(t.TokensPerSeq > 0) {
		u := refuse(InvalidInput, fmt.Sprintf("analytic tail q %g margin %g line %g + %g k capacity %g tokens/seq %g: want 0 < q < 1 and positive line and sizes",
			t.Q, t.Margin, t.LineB, t.LineA, t.CapacityTokens, t.TokensPerSeq))
		return &u
	}
	return nil
}

// Centre is t at m = 0: the forward's tail (C36), where the margin belongs
// to the replica answer, not to the latency predicted at a load.
func (t AnalyticTail) Centre() AnalyticTail {
	t.Margin = 0
	return t
}

// Valid reports whether the tail can price a percentile: q in (0, 1), a
// finite margin, a positive line and positive sizes.
func (t AnalyticTail) Valid() bool { return t.check() == nil }

// running is the mean running sequences one stepping engine runs at fill
// k: the pod's over StepEngines. The occupancy a request's TPOT averages
// over, and the batch pi1 is read at, are its own engine's; read at the
// whole group's, a four-engine group's p90 spread was read at a quarter of
// its log-variance.
func (t AnalyticTail) running(k float64) float64 {
	return max(k, 0) * t.CapacityTokens / t.TokensPerSeq / float64(max(t.StepEngines, 1))
}

// share is u at fill k: the running sequences' share of the step time.
func (t AnalyticTail) share(k float64) float64 {
	k = max(k, 0)
	return t.LineA * k / (t.LineB + t.LineA*k)
}

// RatioAt is R_q exp(m_q) at fill k.
func (t AnalyticTail) RatioAt(k float64) float64 {
	return TailRatio(t.Q, t.share(k), t.running(k), t.Spec, t.OutputTokens) * math.Exp(t.Margin)
}

// MeanFor is T1, the mean TPOT at which the margined percentile meets slo:
// the root of T R_q(T) exp(m_q) = slo, R_q read at the fill the mean T sits
// at (C30's c30_t1), by bisection, the side below the SLO. The reference
// iterates T = slo / (R_q(T) exp(m_q)) instead, which near the floor (under
// one running sequence, where R_q bends) can cycle between two values and
// stop on one whose percentile misses the SLO; where it converges the two
// agree.
func (t AnalyticTail) MeanFor(slo float64) float64 {
	at := func(T float64) float64 {
		return T * t.RatioAt(t.fillOf(T))
	}
	lo, hi := 0.0, slo/t.RatioAt(0)
	for range 64 {
		if at(hi) >= slo {
			break
		}
		lo, hi = hi, 2*hi
	}
	for range 200 {
		mid := 0.5 * (lo + hi)
		if mid == lo || mid == hi {
			break
		}
		if at(mid) < slo {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// Floor is L_floor, the least percentile TPOT any count reaches: the step's
// fixed cost with no co-resident load, times R_q there and the margin.
func (t AnalyticTail) Floor() float64 {
	return t.meanAt(0) * t.RatioAt(0)
}

// meanAt is the mean step at fill k: LineB + LineA k, less the
// single-sequence share's saving (SingleStepShare) at the sequences there.
func (t AnalyticTail) meanAt(k float64) float64 {
	m := t.LineB + t.LineA*k
	if t.SingleStepShare != 0 {
		m -= t.LineB * t.SingleStepShare * itl.SingleStepFraction(t.running(k))
	}
	return m
}

// fillOf is the fill the mean step sits at: (mean - LineB)/LineA, 0 under
// the floor; with a single-sequence share the mean is not linear in the
// fill, and the fill is bisected (meanAt rises with k: pi1 falls).
func (t AnalyticTail) fillOf(mean float64) float64 {
	if t.SingleStepShare == 0 {
		if mean > t.LineB {
			return (mean - t.LineB) / t.LineA
		}
		return 0
	}
	if !(mean > t.meanAt(0)) {
		return 0
	}
	lo, hi := 0.0, max((mean-t.LineB*(1-t.SingleStepShare))/t.LineA, 0)
	for range 64 {
		if t.meanAt(hi) >= mean {
			break
		}
		lo, hi = hi, 2*hi+1e-12
	}
	for range 200 {
		mid := 0.5 * (lo + hi)
		if mid == lo || mid == hi {
			break
		}
		if t.meanAt(mid) < mean {
			lo = mid
		} else {
			hi = mid
		}
	}
	return 0.5 * (lo + hi)
}
