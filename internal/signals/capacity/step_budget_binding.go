package capacity

import (
	"math"
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// Whether an engine pool's step budget binds (issue
// llm-d-incubation/llm-d-scaling-manager#499). The budget itself is an engine
// argument (--max-num-batched-tokens, StepBudget); whether the scheduler ever
// reaches it is a measurement, read from vLLM's vllm:iteration_tokens_total and
// recorded per pod as domain.ReplicaMetrics.IterationTokensBuckets. A budget
// that never binds is nominal: a prompt rides in one step and no chunk term
// applies. The class is detected from the engine's own series, never keyed
// by model or fleet, so the controller's analyzers and the capacity planner
// read it alike: a StepTokens pool of a variant's rows (Add), then
// EngineParams.StepBudgetBinding.
//
// What the series counts is not the tokens a step scheduled. vLLM V1
// observes, once per engine iteration of each engine core (one per
// data-parallel rank, labelled engine) that emitted any request output, the
// computed prompt tokens (the prompt net of its cache hits) of every request
// whose prefill completed in that iteration, whole, plus the tokens generated
// (vllm/v1/metrics/loggers.py, PrometheusStatLogger.record; IterationStats,
// made in AsyncLLM's output handler only for a batch with outputs). An
// iteration that only ran chunks of unfinished prompts emits nothing and is
// not counted. A chunked prompt counts
// nothing in the iterations that ran its earlier chunks and its whole computed
// length in the last. So the one direct evidence of a binding budget is an
// iteration that counts more than the budget: prompts that long could not be
// computed in one step, and the scheduler cut them at the budget. An iteration
// that counts under the budget, however near, says nothing: it is a prompt
// that fit in one step, or several that fit together, or the last chunk of
// one. The class is therefore decided on the share of iterations above the
// budget (OverShare), read at the smallest histogram bound at or over the
// budget; the share above the near bound (Share) is reported as a diagnostic.
//
// What the series cannot see. The budget also binds where several prompts,
// each under it, and the running decodes together ask for more than it in one
// step: the scheduler then chunks the last prompt it admits, every step, and
// the queue waits on the budget. No iteration counts more than the budget
// there: the chunked prompt counts its whole length, under the budget, in its
// last iteration, and the iterations that only ran its chunks are not
// counted. So an iteration share under StepBudgetBindsShare does not say the
// budget is free, only that no prompt was longer than it. Seeing the
// concurrent case needs the tokens each step scheduled, or a count of every
// engine iteration beside the tokens computed (vLLM records neither as a
// series); until one is read it is left to the prefill queue's price.
//
// One reading closes part of the gap (BindingWith, with BindingOptions; the
// capacity planner turns it on by saturation.SwitchStepBudgetPromptReading):
// prompts longer than the budget, from the computed-prompt histogram
// (domain.ReplicaMetrics.ComputedTokensBuckets, one observation per finished
// request): PromptOverShare, the share of computed prompts above the smallest
// bound at or over the budget. Each such prompt was chunked, whatever ran
// beside it. The iteration share reads the same prompts diluted: on an
// aggregated pod a request completes its prompt in one iteration and then
// decodes for hundreds, so one prompt in two over the budget can read 0.2% of
// iterations. Its bounds are 1-2-5 up to max_model_len, so the bound is above
// the budget (10000 for 8192) and the share a floor: a prompt between the
// budget and the bound was chunked and is not counted.
//
// A decode step never counts more than the budget: it schedules at most the
// budget and emits no more than it scheduled. So the iteration share says
// nothing of a decode pool's budget, speculating or not, and no reading here
// claims to. A P/D decode pool (BindingOptions.Decode) whose iterations and
// prompts show no chunked prompt therefore reads StepBudgetUnknown
// (StepBudgetDecodeSteps), not StepBudgetDoesNotBind: "does not bind" there
// would say a full decode step is free when the series cannot show one
// (llm-d-incubation/llm-d-scaling-manager#533). A speculating step makes it
// worse, not different: it schedules 1 + k tokens a request and the series
// counts the 1 + alpha it emitted, so a step that fills an 8192-token budget
// at k = 3 and one accepted counts 4096. Reading near that emitted budget
// instead lands on a power-of-two bound between half and 0.9 of it, so a
// pool at half its budget would read binds: no reading of this series tells
// a full decode step from a half-full one. Where a decode pool's prompts or
// iterations do show a chunked prompt (a local prefill on a decode pod), it
// still reads StepBudgetBinds: that is direct evidence on any pool.
//
// A second reading reads a decode pool's steps from rates, not from the
// histogram's bounds (BindingOptions.Scheduled; the capacity planner turns
// it on by saturation.SwitchStepBudgetDecodeReading): the tokens a step
// scheduled, on the mean. A decode step schedules 1 + k tokens for each
// request it runs (k = num_speculative_tokens), one more for a draft model's
// slot (whatif.DraftSlotsOf), and the prompt tokens the pod computed. The
// requests a step ran are the tokens it generated over 1 + alpha, the drafts
// a step accepted (domain.ReplicaMetrics.SpecAcceptedPerStep; with no
// speculation, one token a request), and every decode step generates, so the
// histogram's count is every step. ScheduledTokens is then
// (requests x (1 + k + d) + computed prompt tokens) / steps, pooled over the
// rows (StepTokens.AddScheduled), and ScheduledShare that over the budget.
// The pool binds where ScheduledShare reaches
// StepBudgetScheduledBindsShare and does not bind under it: a mean says how
// full the steps ran, where the bounds could only say how many passed a
// power of two. A speculating pool whose acceptance a row did not read, or
// read over k, is not read (StepBudgetAcceptanceUnread): its requests a step
// are not known.

// StepBudgetClass is what a pool's iterations say of its step budget.
type StepBudgetClass string

const (
	// StepBudgetBinds is a pool where at least StepBudgetBindsShare of the
	// iterations counted more than the budget's bound: prompts the budget
	// chunked.
	StepBudgetBinds StepBudgetClass = "binds"
	// StepBudgetDoesNotBind is a pool where fewer did: its prompts fit in a
	// step.
	StepBudgetDoesNotBind StepBudgetClass = "does-not-bind"
	// StepBudgetUnknown is a pool the series cannot classify; Reason says
	// why.
	StepBudgetUnknown StepBudgetClass = "unknown"
)

// The reasons a binding is StepBudgetUnknown (StepBudgetBinding.Reason).
const (
	// StepBudgetNoSeries is a pool with no tokens-per-iteration series:
	// SGLang, a recording made before the series was recorded, or a
	// Prometheus that drops it.
	StepBudgetNoSeries = "no tokens-per-iteration series"
	// StepBudgetNoSteps is a series that counted no iteration.
	StepBudgetNoSteps = "no engine iteration counted"
	// StepBudgetTooFew is a pool whose rows counted, all together, fewer than
	// StepBudgetMinIterations iterations: a near-idle pool or a short
	// window, too few to read a share of StepBudgetBindsShare from.
	StepBudgetTooFew = "too few iterations counted"
	// StepBudgetMixedBounds is a pool whose rows were read on different
	// histogram bounds (engines of two releases, a bucket missing): their
	// cumulative counts do not add.
	StepBudgetMixedBounds = "rows on different histogram bounds"
	// StepBudgetNotKnown is a pool whose budget no argument or default
	// resolves: TopTokens is still read.
	StepBudgetNotKnown = "step budget not known"
	// StepBudgetTooCoarse is a histogram with no finite bound at or over the
	// budget: an iteration above the budget cannot be told from one under
	// it.
	StepBudgetTooCoarse = "no finite histogram bound at or over the budget"
	// StepBudgetDecodeSteps is a P/D decode pool that showed no chunked
	// prompt (BindingOptions.Decode): its decode steps never count past the
	// budget, so a full step cannot be told from a free one.
	StepBudgetDecodeSteps = "a decode pool's steps never count past the budget"
	// StepBudgetAcceptanceUnread is a speculating decode pool, read with
	// BindingOptions.Scheduled, where a row read no accepted drafts per step
	// or read more than k: the requests its steps ran are not known.
	StepBudgetAcceptanceUnread = "a speculating decode pool's accepted drafts not read"
)

const (
	// StepBudgetBindsShare is the least share of iterations above the
	// budget's bound that is read as a binding budget.
	StepBudgetBindsShare = 0.05
	// StepBudgetMinIterations is the fewest iterations a pool must have
	// counted, over all its rows, for the pool to be read: at 400 a share of
	// StepBudgetBindsShare is read to about one point (its binomial standard
	// error is 1.1%). It is a count, not a rate: a prefill pod emits an
	// output once per prompt it completes, a few times a second, where a
	// decode pod emits one every step.
	StepBudgetMinIterations = 400.0
	// StepBudgetNearFraction places the near bound, a diagnostic: the
	// largest histogram bound under this fraction of the budget. With
	// vLLM's power-of-two bounds and a budget of 8192 it is 4096.
	StepBudgetNearFraction = 0.9
	// StepBudgetTopQuantile is the share of iterations TopTokens holds.
	StepBudgetTopQuantile = 0.999
	// StepBudgetMinPrompts is the fewest computed prompts a pool must have
	// counted for PromptOverShare to be read, as StepBudgetMinIterations is
	// for iterations: at 400, a share of StepBudgetPromptBindsShare is read
	// to the same 1.1% binomial standard error.
	StepBudgetMinPrompts = 400.0
	// StepBudgetPromptBindsShare is the least share of computed prompts above
	// the budget's bound that is read as a binding budget. It is a share of
	// requests, not of iterations: one prompt in twenty chunked. That is the
	// same 5% as StepBudgetBindsShare on purpose, so a prefill pod, where each
	// iteration completes about one prompt and the two shares read alike,
	// gets one answer from either; on an aggregated pod the prompt share is
	// the undiluted one, and 5% of requests chunked puts a chunk term in one
	// TTFT in twenty: enough to reach a p95.
	StepBudgetPromptBindsShare = 0.05
	// StepBudgetScheduledBindsShare is the least mean share of the budget a
	// decode pool's steps scheduled (StepBudgetBinding.ScheduledShare) that
	// is read as a binding budget. On a lab staircase of four budgeted arms
	// (EAGLE at k 1, 2 and 3, a draft model at k 3), every step whose running
	// requests had reached their plateau scheduled 0.91 to 1.00 of the budget
	// on the mean, and steps below it at most 0.93; the ITL's bend was at 50%
	// to 58%. A pool whose steps run at 90% of the budget is at it: the
	// budget, not the batch cap, holds its batch.
	StepBudgetScheduledBindsShare = 0.9
)

// StepTokens is a pool's tokens-per-iteration histogram: its rows' cumulative
// histograms, each made monotone on its own, weighted by the seconds it stands
// for and added bound by bound, so the pool counts iterations.
type StepTokens struct {
	// Buckets is the pooled cumulative histogram, iterations at or under
	// each bound, sorted by bound; nil with no row added.
	Buckets []domain.LengthBucket
	// Samples is how many rows were added: pods times cycles.
	Samples int
	// MixedBounds says a row was read on other bounds than the first one's,
	// so the pool is not read (StepBudgetMixedBounds).
	MixedBounds bool
	// Prompts is the pooled cumulative computed-prompt histogram (AddPrompts),
	// prompts at or under each bound; PromptSamples and PromptMixedBounds are
	// Samples and MixedBounds for it. Empty unless a reader pools it.
	Prompts           []domain.LengthBucket
	PromptSamples     int
	PromptMixedBounds bool
	// Requests is the requests the pooled decode steps ran, all together
	// (AddScheduled): each row's tokens generated over 1 + its accepted
	// drafts a step, times the seconds it stands for; Computed the prompt
	// tokens they computed. ScheduledSamples is how many rows were added,
	// and ScheduledUnread says a row with iterations read no generation
	// rate, so Requests undercounts the steps; AcceptanceUnread that a row of
	// a speculating engine read no acceptance, or one over k. All zero unless
	// a reader pools them.
	Requests, Computed float64
	ScheduledSamples   int
	ScheduledUnread    bool
	AcceptanceUnread   bool
}

// Add pools one row's histogram, domain.ReplicaMetrics.IterationTokensBuckets
// (iterations a second at or under each bound), as the iterations of the
// seconds it stands for: the time since the row before it of the same pod,
// at most the window its rate is taken over. An empty row adds nothing, and a
// row of no seconds adds its bounds and no iteration. Its rates are made
// monotone first: rate() extrapolates each bucket on its own, and a bound may
// read a hair under the one below. A row whose bounds are not the pool's
// marks the pool MixedBounds and adds nothing.
func (s *StepTokens) Add(row []domain.LengthBucket, seconds float64) {
	poolCumulative(&s.Buckets, &s.Samples, &s.MixedBounds, row, seconds)
}

// AddPrompts pools one row's computed-prompt histogram,
// domain.ReplicaMetrics.ComputedTokensBuckets (prompts a second at or under
// each bound), into Prompts, as Add pools the iterations.
func (s *StepTokens) AddPrompts(row []domain.LengthBucket, seconds float64) {
	poolCumulative(&s.Prompts, &s.PromptSamples, &s.PromptMixedBounds, row, seconds)
}

// AddScheduled pools what one decode row's steps scheduled
// (BindingOptions.Scheduled), as the seconds it stands for: the requests its
// steps ran, its generation rate over 1 + the accepted drafts a step it read
// (domain.ReplicaMetrics.AcceptedPerStep, read against k,
// num_speculative_tokens as the engine's flags state it; 0 with no
// speculation), and the prompt tokens it computed. A row of a speculating
// engine (k above 0) with no acceptance read, or one over k by more than the
// rounding allowance (domain.AcceptedOverMax), marks AcceptanceUnread; a row
// with no generation rate marks ScheduledUnread. Add the same row's
// iterations with Add, at the same seconds.
func (s *StepTokens) AddScheduled(rm domain.ReplicaMetrics, k int, seconds float64) {
	seconds = max(seconds, 0)
	s.ScheduledSamples++
	if !rm.GenerationTokenRateKnown || !(rm.GenerationTokenRate >= 0) || math.IsInf(rm.GenerationTokenRate, 0) {
		s.ScheduledUnread = true
		return
	}
	accepted := 0.0
	if k > 0 {
		a, ok := rm.AcceptedPerStep(0)
		if !ok || domain.AcceptedOverMax(a, k) {
			s.AcceptanceUnread = true
			return
		}
		accepted = a
	}
	s.Requests += seconds * rm.GenerationTokenRate / (1 + accepted)
	if rm.PrefillComputedTokenRateKnown && rm.PrefillComputedTokenRate > 0 && !math.IsInf(rm.PrefillComputedTokenRate, 0) {
		s.Computed += seconds * rm.PrefillComputedTokenRate
	}
}

// poolCumulative adds one row's cumulative histogram of rates, made monotone
// and weighted by seconds, into the pool buckets of samples rows; a row on
// other bounds sets mixed and adds nothing (Add).
func poolCumulative(buckets *[]domain.LengthBucket, samples *int, mixed *bool, row []domain.LengthBucket, seconds float64) {
	seconds = max(seconds, 0)
	if len(row) == 0 {
		return
	}
	cum := make([]domain.LengthBucket, 0, len(row))
	running := 0.0
	for _, b := range row {
		if math.IsNaN(b.UpperBound) || math.IsNaN(b.Rate) || math.IsInf(b.Rate, 0) || b.Rate < 0 {
			continue
		}
		running = max(running, b.Rate)
		cum = append(cum, domain.LengthBucket{UpperBound: b.UpperBound, Rate: running * seconds})
	}
	if len(cum) == 0 {
		return
	}
	if !slices.IsSortedFunc(cum, func(a, b domain.LengthBucket) int { return cmpBound(a.UpperBound, b.UpperBound) }) {
		*mixed = true
		return
	}
	if *samples == 0 {
		*buckets, *samples = cum, 1
		return
	}
	if !slices.EqualFunc(*buckets, cum, func(a, b domain.LengthBucket) bool { return a.UpperBound == b.UpperBound }) {
		*mixed = true
		return
	}
	for i := range cum {
		(*buckets)[i].Rate += cum[i].Rate
	}
	*samples++
}

// Clone is a copy of s that shares nothing with it.
func (s StepTokens) Clone() StepTokens {
	s.Buckets = slices.Clone(s.Buckets)
	s.Prompts = slices.Clone(s.Prompts)
	return s
}

func cmpBound(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// StepBudgetBinding is a pool's step budget against its measured
// iterations.
type StepBudgetBinding struct {
	Class StepBudgetClass
	// Reason is why Class is StepBudgetUnknown; "" otherwise.
	Reason string
	// Budget is the budget read against, tokens per step of one engine core
	// (one data-parallel rank; its tensor- and expert-parallel GPUs share
	// it), as the histogram counts each engine core's iterations; 0 where it
	// is not known.
	Budget int64
	// Iterations is how many iterations the pool counted: the weight of the
	// reading, 0 with none.
	Iterations float64
	// BoundTokens is the smallest finite bound at or over the budget, and
	// OverShare the share of iterations that counted more: completions of
	// prompts the budget chunked, the evidence the class is decided on. A
	// floor on the share above the budget where BoundTokens is above it.
	// Both 0 where not read.
	BoundTokens float64
	OverShare   float64
	// NearTokens is the near bound, and Share the share of iterations that
	// counted more: a diagnostic, not the class. Both 0 where not read.
	NearTokens float64
	Share      float64
	// TopTokens is the bound at or under which StepBudgetTopQuantile of the
	// iterations counted: the observed top. TopOpen says that share reached
	// the +Inf bucket, and TopTokens is then the last finite bound, a floor.
	TopTokens float64
	TopOpen   bool
	// Prompts is how many computed prompts the pool counted,
	// PromptBoundTokens the smallest bound of their histogram at or over the
	// budget, and PromptOverShare the share of prompts above it: prompts the
	// budget chunked, a floor where the bound is above the budget. All 0 where
	// not read (BindingOptions.Prompts, at least StepBudgetMinPrompts
	// prompts, a bound at or over the budget). PromptBoundTokens marks the
	// reading: a share of 0 with a bound is a read share of none.
	Prompts           float64
	PromptBoundTokens float64
	PromptOverShare   float64
	// ScheduledTokens is the tokens a decode step scheduled on the mean, and
	// ScheduledShare that over the budget (BindingOptions.Scheduled). Both 0
	// where not read.
	ScheduledTokens float64
	ScheduledShare  float64
}

// BindingOptions are the readings BindingWith adds to Binding's.
type BindingOptions struct {
	// Prompts reads the computed prompts above the budget (StepTokens.Prompts,
	// PromptOverShare); the class binds where the prompts reach
	// StepBudgetPromptBindsShare or the iterations StepBudgetBindsShare. A
	// histogram whose iterations have no bound at or over the budget (a
	// budget over 16384, vLLM's last) is then classified by the prompts where
	// they bind, and is StepBudgetTooCoarse where they do not.
	Prompts bool
	// Decode says the pool is a P/D decode pool (domain.RoleDecode): a pool
	// whose iterations and prompts show no chunked prompt reads
	// StepBudgetUnknown (StepBudgetDecodeSteps) in place of
	// StepBudgetDoesNotBind, because its decode steps never count past the
	// budget whether they fill it or not. Binds still reads binds.
	Decode bool
	// Scheduled reads a decode pool (Decode) by the tokens its steps
	// scheduled (StepBudgetBinding.ScheduledShare, StepTokens.AddScheduled):
	// it binds at StepBudgetScheduledBindsShare of the budget, and does not
	// under it, in place of StepBudgetDecodeSteps. SpecTokens is k
	// (num_speculative_tokens) and DraftSlots a draft model's extra slot a
	// request (whatif.DraftSlotsOf), the budget a request takes a step beyond
	// its one token.
	Scheduled              bool
	SpecTokens, DraftSlots int
}

// StepBudgetBinding is the binding of p's step budget (StepBudget) against
// steps, a pool's pooled iterations. A nil p has no known budget.
func (p *EngineParams) StepBudgetBinding(steps StepTokens) StepBudgetBinding {
	return steps.Binding(p.StepBudget())
}

// ReadStepBudgetBinding classifies one cumulative tokens-per-iteration
// histogram of counts, iterations at or under each bound (a window's
// increase), against budget: StepTokens.Binding of a pool of that histogram
// alone.
func ReadStepBudgetBinding(steps []domain.LengthBucket, budget int64) StepBudgetBinding {
	var s StepTokens
	s.Add(steps, 1)
	return s.Binding(budget)
}

// Binding classifies the pool against budget, tokens per step of one engine
// core; a budget of 0 or below is not known.
func (s StepTokens) Binding(budget int64) StepBudgetBinding {
	return s.BindingWith(budget, BindingOptions{})
}

// BindingWith is Binding with the readings o turns on: with none, Binding.
func (s StepTokens) BindingWith(budget int64, o BindingOptions) StepBudgetBinding {
	out := StepBudgetBinding{Class: StepBudgetUnknown, Budget: max(budget, 0)}
	switch {
	case s.MixedBounds:
		out.Reason = StepBudgetMixedBounds
		return out
	case s.Samples == 0 || len(s.Buckets) == 0:
		out.Reason = StepBudgetNoSeries
		return out
	}
	cum := s.Buckets
	total := cum[len(cum)-1].Rate
	if !(total > 0) {
		out.Reason = StepBudgetNoSteps
		return out
	}
	out.Iterations = total
	lastFinite := 0.0
	for _, b := range cum {
		if !math.IsInf(b.UpperBound, 1) {
			lastFinite = b.UpperBound
		}
	}
	for _, b := range cum {
		if b.Rate >= StepBudgetTopQuantile*total {
			out.TopTokens, out.TopOpen = b.UpperBound, math.IsInf(b.UpperBound, 1)
			if out.TopOpen {
				out.TopTokens = lastFinite
			}
			break
		}
	}
	if total < StepBudgetMinIterations {
		out.Reason = StepBudgetTooFew
		return out
	}
	if budget <= 0 {
		out.Reason = StepBudgetNotKnown
		return out
	}
	b := float64(budget)
	if o.Prompts {
		s.readPrompts(&out, b)
	}
	promptsBind := out.PromptBoundTokens > 0 && out.PromptOverShare >= StepBudgetPromptBindsShare
	for _, c := range cum {
		if !math.IsInf(c.UpperBound, 1) && c.UpperBound < StepBudgetNearFraction*b {
			out.NearTokens, out.Share = c.UpperBound, (total-c.Rate)/total
		}
	}
	found := false
	for _, c := range cum {
		if !math.IsInf(c.UpperBound, 1) && c.UpperBound >= b {
			out.BoundTokens, out.OverShare, found = c.UpperBound, (total-c.Rate)/total, true
			break
		}
	}
	scheduled := o.Decode && o.Scheduled && s.readScheduled(&out, b, total, o)
	switch {
	case !found && promptsBind:
		// The iterations cannot be told over the budget from under it, but
		// the prompts are evidence enough on their own: each was chunked.
		out.Class = StepBudgetBinds
		return out
	case !found && scheduled:
		// The bounds cannot place a step, but the mean of what the steps
		// scheduled can.
	case !found:
		out.Reason = StepBudgetTooCoarse
		return out
	}
	switch {
	case out.OverShare >= StepBudgetBindsShare || promptsBind:
		out.Class = StepBudgetBinds
	case scheduled && out.ScheduledShare >= StepBudgetScheduledBindsShare:
		out.Class = StepBudgetBinds
	case scheduled:
		out.Class = StepBudgetDoesNotBind
	case o.Decode && o.Scheduled && o.SpecTokens > 0 && s.AcceptanceUnread:
		out.Reason = StepBudgetAcceptanceUnread
	case o.Decode:
		out.Reason = StepBudgetDecodeSteps
	default:
		out.Class = StepBudgetDoesNotBind
	}
	return out
}

// readScheduled sets out's scheduled reading of a decode pool against
// budget, tokens, over total iterations, and reports whether it read: the
// requests its steps ran times 1 + k + the draft slots, plus the prompt
// tokens it computed, over its steps. Not read where no row pooled it, a row
// read no generation rate, a speculating row no acceptance, or the pool ran
// no request.
func (s StepTokens) readScheduled(out *StepBudgetBinding, budget, total float64, o BindingOptions) bool {
	if s.ScheduledSamples == 0 || s.ScheduledUnread || !(s.Requests > 0) || !(total > 0) {
		return false
	}
	if o.SpecTokens > 0 && s.AcceptanceUnread {
		return false
	}
	perRequest := 1 + float64(max(o.SpecTokens, 0)+max(o.DraftSlots, 0))
	out.ScheduledTokens = (s.Requests*perRequest + s.Computed) / total
	out.ScheduledShare = out.ScheduledTokens / budget
	return true
}

// readPrompts sets out's prompt reading against budget, tokens: the share of
// the pooled computed prompts above the smallest finite bound at or over it.
// Left at zero with the prompts on mixed bounds, fewer than
// StepBudgetMinPrompts of them, or no such bound. A prompt is scheduled one
// token for one, so the budget is read as it stands.
func (s StepTokens) readPrompts(out *StepBudgetBinding, budget float64) {
	if s.PromptMixedBounds || len(s.Prompts) == 0 {
		return
	}
	total := s.Prompts[len(s.Prompts)-1].Rate
	if !(total >= StepBudgetMinPrompts) {
		return
	}
	for _, c := range s.Prompts {
		if !math.IsInf(c.UpperBound, 1) && c.UpperBound >= budget {
			out.Prompts, out.PromptBoundTokens, out.PromptOverShare = total, c.UpperBound, (total-c.Rate)/total
			return
		}
	}
}
