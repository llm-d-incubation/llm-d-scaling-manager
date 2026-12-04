package whatif

// This file prices the first-come prefill queue with the prompt split at the
// step budget (Prefill.ChunkedTail). Under chunked prefill a prompt longer
// than max_num_batched_tokens is computed a chunk a step, and the steps it
// runs in carry the other prompts too, so it is taken as processor sharing:
// it holds a share of the pod, not the queue. The body, the prompts up to
// the budget, queues first-come among itself.
//
// With rho the worst pod's utilization and w the body's share of the
// computed tokens, the tail holds rho_t = rho (1 - w) of the pod, and the
// body sees a server at speed 1 - rho_t: its own work stretched by
// 1/(1 - rho_t), at utilization rho_b = rho w/(1 - rho_t), so
// 1 - rho_b = (1 - rho)/(1 - rho_t) and it saturates with the pod. Its wait
// is the first-come one (engineWait, Kingman's mean
// lambda_b E[S_b^2]/(2 (1 - rho_t)(1 - rho)) at Poisson) at the body's mean
// work and spread alone: a tail prompt is not a residual a body prompt waits
// out. Every request's own time is stretched by 1/(1 - rho_t), and the
// tail's, as processor sharing prices it, by 1/(1 - rho) in the mean
// (chunkedTailPlan.tailExtra); the percentiles are the body's, the tail
// being the requests past them. The spread of the own time stays the whole
// mix's.

// ChunkedTailShared is a TTFT whose first-come prefill wait is the prompt
// body's, with the prompts past the step budget priced as processor sharing
// (Prefill.ChunkedTail, slo.SwitchTTFTChunkedTailPS). Not validated.
const ChunkedTailShared Flag = "ChunkedTailShared"

// valid says b is a body ReadPromptBody could have read.
func (b PromptBody) valid() bool {
	return b.CV >= 0 && b.CV <= maxPromptCV && b.RequestShare > 0 && b.RequestShare <= 1 &&
		b.WorkShare > 0 && b.WorkShare <= 1 && Finite(b.Cut) && b.Cut >= 0
}

// chunkedTailPlan is the first-come queue the body waits in at one rate.
type chunkedTailPlan struct {
	// queue is the body's queue: its mean work per request stretched by the
	// tail's share, and its spread; rho its utilization.
	queue prefillPlan
	rho   float64
	// scale is 1/(1 - rho_t), the stretch of every own time; tailExtra the
	// tail's further stretch in the mean, in units of the mean own time.
	scale, tailExtra float64
}

// chunkedTail is the first-come queue at the worst pod's utilization rho
// with the prompt split at the step budget; false with no body
// (Prefill.ChunkedTail) or rho outside [0, 1).
func (pl prefillPlan) chunkedTail(rho float64) (chunkedTailPlan, bool) {
	b := pl.p.ChunkedTail
	if !b.Set() || !(rho >= 0 && rho < 1) {
		return chunkedTailPlan{}, false
	}
	w := b.WorkShare
	rhoT := rho * (1 - w)
	scale := 1 / (1 - rhoT)
	q := pl
	q.work = pl.work * w / b.RequestShare * scale
	q.cv = b.CV
	if q.cv < minPromptCV {
		q.cv = 0
	}
	q.cs2 = q.cv * q.cv
	return chunkedTailPlan{queue: q, rho: rho * w * scale, scale: scale,
		tailExtra: (1 - w) * (1/(1-rho) - scale)}, true
}

// scaled is the own time stretched by s: every quantile times s.
func (o ownTime) scaled(s float64) ownTime {
	if s == 1 {
		return o
	}
	o.mean *= s
	o.hold *= s
	if !o.det {
		o.b /= s
	}
	return o
}
