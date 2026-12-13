package prefill

import (
	"math"
	"time"
)

// The decode step law: decode's part of a TTFT on a P/D fleet, read as
//
//	T = x0 + x1*P + k*tau
//
// where P is the request's whole prompt, tau the decode step time at the load
// (a step, not a token: AvgITL of the row, which on a speculating engine is a
// step that emits 1+accepted tokens), x1 the KV transfer per whole-prompt token
// and k the decode steps a request waits before its first token.
//
// What moves and what does not was read on 15 units of a P/D fleet's own
// decode rows (199k rows, three client days and three live windows):
//   - k does not move with traffic, nor across the days and windows: pooled
//     7.55, the client days 7.06, the live windows 7.70. It is pooled across
//     every deployment of a class (StepCountPool), starting from a prior.
//   - x1 does not move with traffic, but moves with the deployment: 2.34 ms
//     per 1k whole-prompt tokens on the client days, 0.20 to 0.48 on the live
//     windows. It and x0 are learned per deployment, as running sums with
//     decay, and start over when the engine's configuration changes
//     (DecodeTermWindow.Under).
//
// Per-period x1 with the pooled k predicted each unit's mean decode TTFT,
// leaving its window out, at R2 0.98 and a median error of 12 ms, over unit
// means from 165 to 563 ms.

const (
	// StepCountPrior is the prior on k, the decode steps before a request's
	// first token: the 15 units above read with one k and x1 per period,
	// 7.44. A prior from data, not a property of any
	// model or engine: every deployment's own readings move it
	// (StepCountPool).
	StepCountPrior = 7.4
	// StepCountSpread is how far, in steps, one deployment's k stands from
	// the pooled one beyond its own standard error: the units' between-unit
	// standard deviation (a random-effects tau of 1.7, the units' own
	// standard errors near 1.3 taken out). It is the prior's standard
	// deviation, and it is added to every deployment's own error, so that no
	// one deployment, however long, reads k for the class alone.
	StepCountSpread = 1.7
	// StepCountPriorUnits is the units the prior was read on. The pool is
	// never weighed past as many deployments' worth of readings
	// (MaxStepCountPrecision): past it the sums are scaled down, the mean
	// kept, so that a new deployment's readings still move k.
	StepCountPriorUnits = 15
	// MaxStepCountPrecision is StepCountPriorUnits deployments at
	// StepCountSpread, in 1/steps².
	MaxStepCountPrecision = StepCountPriorUnits / (StepCountSpread * StepCountSpread)
	// MinStepCount bounds the pooled k from below: a request on a decode pod
	// waits one step at the least for its first token. Nothing bounds it from
	// above but the readings: the rows are admitted quiet (no capacity
	// queue), so a k read high is steps, not a queue.
	MinStepCount = 1.0
	// StepLawHalfLife is the half-life of a deployment's running sums: the
	// window's Retention. x1 does not move with traffic, so the sums forget
	// slowly; a change of configuration starts them over.
	StepLawHalfLife = Retention
)

// StepLawFit is the step law as a decode variant's window supports it:
// T = Base + PerToken*P + StepCount*tau, seconds, tau a step.
type StepLawFit struct {
	// Base is x0, seconds; it may be under zero, the plane is not.
	// PerToken is x1, seconds per whole-prompt token; 0 with
	// HeldPromptTokens, where the rows' prompts did not span
	// MinPromptSpread and Base is the whole prompt's part at that prompt,
	// their mean.
	Base, PerToken, HeldPromptTokens float64
	// StepCount is k, pooled (StepCountPool.StepCount); StepCountFromPrior
	// says no deployment has read k yet, so it is StepCountPrior.
	StepCount          float64
	StepCountFromPrior bool
	// StepTokens is the tokens a step emits on the rows read, 1 + their mean
	// accepted drafts, set where the line the term is priced on is per token
	// (DecodeTermCycle.ITLPerToken); 0 where it is per step.
	StepTokens float64
	// Rows is the deployment's admitted pod-minutes.
	Rows int
	// Refused says why no law stands; "" with one.
	Refused Refusal
}

// stepLawSums is one deployment's running sums of z = (1, P, tau) against y,
// the decode engine's TTFT, each weight halved every StepLawHalfLife.
type stepLawSums struct {
	at                                         time.Time
	w, p, t, pp, pt, tt, y, py, ty, yy, tokens float64
	rows                                       int
	pMin, pMax, tMin, tMax                     float64
}

// add folds one row in at now: prompt p tokens, step tau and TTFT y seconds,
// stepTokens tokens a step.
func (s *stepLawSums) add(now time.Time, p, tau, y, stepTokens float64) {
	if !s.at.IsZero() && now.After(s.at) {
		f := math.Exp2(-float64(now.Sub(s.at)) / float64(StepLawHalfLife))
		for _, x := range []*float64{&s.w, &s.p, &s.t, &s.pp, &s.pt, &s.tt, &s.y, &s.py, &s.ty, &s.yy, &s.tokens} {
			*x *= f
		}
	}
	if s.rows == 0 {
		s.pMin, s.pMax, s.tMin, s.tMax = p, p, tau, tau
	}
	s.at = now
	s.w++
	s.p += p
	s.t += tau
	s.pp += p * p
	s.pt += p * tau
	s.tt += tau * tau
	s.y += y
	s.py += p * y
	s.ty += tau * y
	s.yy += y * y
	s.tokens += stepTokens
	s.rows++
	s.pMin, s.pMax = min(s.pMin, p), max(s.pMax, p)
	s.tMin, s.tMax = min(s.tMin, tau), max(s.tMax, tau)
}

// promptSpread says the rows' prompts span MinPromptSpread.
func (s *stepLawSums) promptSpread() bool {
	return s.pMin > 0 && s.pMax >= MinPromptSpread*s.pMin
}

// stepCount is the deployment's own k and its precision, 1/steps²: the slope
// of y on tau with (1, P) partialled out, weighed by one over its own variance
// plus StepCountSpread squared. 0 precision where the steps do not span MinStepSpread or
// the rows are too few: load has not moved, and k is the pool's.
func (s *stepLawSums) stepCount() (k, precision float64) {
	if s.rows < MinDecodeMinutes || !(s.tMin > 0) || s.tMax < MinStepSpread*s.tMin || !(s.w > 3) {
		return 0, 0
	}
	// Residual sums of tau and y after (1, P), or after 1 alone where the
	// prompt does not spread.
	tt, ty, yy := s.tt-s.t*s.t/s.w, s.ty-s.t*s.y/s.w, s.yy-s.y*s.y/s.w
	if s.promptSpread() {
		pp, pt, py := s.pp-s.p*s.p/s.w, s.pt-s.p*s.t/s.w, s.py-s.p*s.y/s.w
		if pp > 0 {
			tt, ty, yy = tt-pt*pt/pp, ty-pt*py/pp, yy-py*py/pp
		}
	}
	if !(tt > 0) {
		return 0, 0
	}
	k = ty / tt
	// The slope's own variance, plus the spread of one deployment's k about
	// the class's (StepCountSpread).
	own := max((yy-k*ty)/(s.w-3), 0) / tt
	variance := own + StepCountSpread*StepCountSpread
	if !isFinite(k) || !isFinite(variance) {
		return 0, 0
	}
	return k, 1 / variance
}

// fit is the deployment's x0 and x1 at the pooled k: the least squares of
// y - k*tau on (1, P), or its mean held at the rows' mean prompt where the
// prompts do not spread or the slope reads under zero.
func (s *stepLawSums) fit(k float64) StepLawFit {
	out := StepLawFit{StepCount: k, Rows: s.rows}
	if s.rows < MinDecodeMinutes || !(s.w > 0) {
		out.Refused = TooFewDecodeMinutes
		return out
	}
	y, py := s.y-k*s.t, s.py-k*s.pt
	held := true
	if s.promptSpread() {
		if det := s.w*s.pp - s.p*s.p; det > 0 {
			x1 := (s.w*py - s.p*y) / det
			if x1 >= 0 && isFinite(x1) {
				out.PerToken, out.Base, held = x1, (y-x1*s.p)/s.w, false
			}
		}
	}
	if held {
		out.Base = y / s.w
		if out.Base > 0 {
			// Held at the mean prompt: flat below it, scaled up above it
			// (whatif.PromptLine), the side that asks for more.
			out.HeldPromptTokens = s.p / s.w
		}
	}
	if !(out.Base+out.PerToken*s.pMin+k*s.tMin > 0) || !isFinite(out.Base) {
		out.Refused = NonPositiveDecodePlane
	}
	return out
}

// StepCountPool is the class's k, pooled across its decode variants and their
// deployments: a precision-weighted mean of each deployment's own reading
// (stepLawSums.stepCount) and StepCountPrior. A deployment whose configuration
// changes hands its reading to the pool, which keeps it. It takes its lock from
// its owner, as the windows do.
type StepCountPool struct {
	// precision and weighted are the finished deployments' sums: Σ precision
	// and Σ precision*k.
	precision, weighted float64
	// live is each window's current deployment's reading.
	live map[*DecodeTermWindow][2]float64
}

// NewStepCountPool returns a pool that holds the prior alone.
func NewStepCountPool() *StepCountPool {
	return &StepCountPool{live: map[*DecodeTermWindow][2]float64{}}
}

// set is w's current deployment's reading.
func (p *StepCountPool) set(w *DecodeTermWindow, k, precision float64) {
	if precision > 0 {
		p.live[w] = [2]float64{precision, precision * k}
		return
	}
	delete(p.live, w)
}

// finish moves w's current reading into the finished sums, bounded.
func (p *StepCountPool) finish(w *DecodeTermWindow) {
	if r, ok := p.live[w]; ok {
		p.precision += r[0]
		p.weighted += r[1]
		delete(p.live, w)
	}
	if p.precision > MaxStepCountPrecision {
		f := MaxStepCountPrecision / p.precision
		p.precision, p.weighted = MaxStepCountPrecision, p.weighted*f
	}
}

// StepCount is the pooled k and whether it is the prior alone: no deployment
// has read one.
func (p *StepCountPool) StepCount() (k float64, fromPrior bool) {
	precision, weighted := p.precision, p.weighted
	for _, r := range p.live {
		precision += r[0]
		weighted += r[1]
	}
	if !(precision > 0) {
		return StepCountPrior, true
	}
	if precision > MaxStepCountPrecision {
		f := MaxStepCountPrecision / precision
		precision, weighted = MaxStepCountPrecision, weighted*f
	}
	prior := 1 / (StepCountSpread * StepCountSpread)
	k = (prior*StepCountPrior + weighted) / (prior + precision)
	return max(k, MinStepCount), false
}
