package prefill

import (
	"maps"
	"math"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The decode side of a TTFT on a P/D fleet
// (docs/proposals/slo-capacity-planner-ttft.md, "As built: the decode term"):
//
//	router TTFT = prefill engine's + D + R
//	D(I, ITL)   = base + perToken*I + perStep*ITL
//
// D is the decode engine's mean TTFT: the KV pull and its first steps. It
// grows with the prompt, and with the step time, because a request that
// arrives on a decode pod waits on the steps that pod is running. R is the hop
// between the router and the engines, the router's mean less the two engines'.
//
// Neither is a constant of the model. Both are learned here per variant from
// what the collector reads, by the learner rules of this package: readings are
// admitted by state, and a figure the readings cannot support is refused with a
// reason, for the caller to flag (whatif.TermFromEstimate).
//
// D reads a row's AvgTTFT, AvgITL, input tokens, request rate and capacity
// queue, all on the scaling queries of every cycle. R reads the router's TTFT
// _sum and _count, over the router's window. The router's histogram cannot
// stand in for them: its buckets are 25 to 100 ms wide around a figure of 5 to
// 15 ms, and on the warm-up of the staircase run a residual read from them fell
// with the prompt where the true one rises.

const (
	// MinDecodeRequestRate is the least request rate, per second, a decode row
	// must carry to be admitted: below it a one-minute mean holds a few
	// requests.
	MinDecodeRequestRate = 0.05
	// MaxDecodePromptDrift is how far, relatively, a row's one-minute prompt
	// may be from its longer-window prompt: further, the mean TTFT of the
	// minute was not read at the prompt the row states.
	MaxDecodePromptDrift = 0.15
	// MaxDecodeQueue is the most requests a decode row may hold waiting. A few
	// is the KV pull in transit, which D is. Past that the pod is behind on
	// pulls, and its TTFT is a queue no step time explains: on the staircase
	// run's 3,300 rows, 3% of those at 6 to 9 waiting read over 30 ms above
	// the fit, against 44% at 10 to 14 and 81% at 15 to 24. Stated from
	// that one model, not a property of the engine.
	MaxDecodeQueue = 9
	// MaxDecodeQueueWait is the longest the waiting count, over the row's
	// request rate, may read in seconds (Little's law). MaxDecodeQueue alone
	// let a saturating warm-up's rows through, 6 waiting at 8 r/s with a TTFT
	// of 373 ms and an ITL of 2 ms, and that row was held as D. Of the
	// staircase run's rows, none under 0.4 s read over 30 ms above the fit,
	// against 49% at 0.4 to 0.8 s. Stated from that one model.
	MaxDecodeQueueWait = 0.4
	// MinDecodeMinutes is the fewest admitted pod-minutes D is fitted from.
	MinDecodeMinutes = 10
	// MinStepSpread is the least ratio of the longest to the shortest step
	// time the admitted minutes must span for perStep to be read, between the
	// second shortest and the second longest so that each end holds two
	// minutes. At 1.4 the staircase's warm-up read a slope of -1.0; at 3.9
	// its 6.8 was the final figure's.
	MinStepSpread = 1.5
	// MinHopWindows is the fewest admitted router windows R is read from.
	MinHopWindows = 5
	// MinHopMeanWindows is the fewest admitted router windows R is read from
	// on window means (DecodeTermCycle.HopWindowMeans): half an hour of
	// windows, one a SampleSpacing, so that the median spans six router
	// windows that share no cycle. Stated, fixed before any recording was
	// read with it.
	MinHopMeanWindows = 30
	// MinHopCycles is the fewest cycles a router window must hold for its
	// engines' means to be read over it.
	MinHopCycles = 4
	// MinHopRequestRate is the least request rate, per second over the
	// model, of a cycle in a router window: below it the means are a few
	// requests.
	MinHopRequestRate = 0.1
	// MaxHopRateRatio is the most the request rate may move across a router
	// window, largest over least. The router's mean is weighted by the
	// window's requests and the engines' by their cycles' rates; a ramp
	// inside the window parts the two.
	MaxHopRateRatio = 1.3
	// FitSetCycles is how many consecutive cycles a fit must stand before it
	// is priced, and so the dwell on a fall-back: one refused cycle restarts
	// the count. FitClearCycles is how many consecutive refused cycles end a
	// fit that is priced; until then the last fit stands. The fall-back is the
	// safe side, the higher-priced source on every case read, so the way to it
	// is the shorter. Tuned on AR(1) noise at phi 0.9, a correlation of about
	// 10 cycles, around a crossing 80 cycles long at 0.3 of the excursion:
	// one reversal per excursion over 400 draws, against about 9 flips with
	// no latch. At 0.5 of it the mean is 2.0 flips, the worst 4. Shorter
	// settings, 20 and 10, read 4 at 0.3 too. At 15 s a cycle: 7.5 minutes
	// and 3.75.
	FitSetCycles   = 30
	FitClearCycles = 15
	// HeldDecodeAge is how recent a quiet row must be for its TTFT to be held
	// where no fit stands: the five cycles' window of the decode engine's
	// measured TTFT, in minutes, since a row is sampled once a minute.
	HeldDecodeAge = 5 * time.Minute
	// minHopWindowShare is how much of the router's window the cycles must
	// span.
	minHopWindowShare = 0.8
	// engineHorizon is how long a cycle's engine means are kept with no
	// router mean to set them against: twice the router's window.
	engineHorizon = 10 * time.Minute
	// maxDecodeSamples bounds a window's pod-minutes, and maxHopSamples its
	// router windows, whatever the cycle interval: six hours of a dozen pods.
	maxDecodeSamples = 12 * maxSamples
	maxHopSamples    = maxSamples
)

// Why a term of D or R was not learned.
const (
	// TooFewDecodeMinutes is D with fewer than MinDecodeMinutes admitted
	// pod-minutes.
	TooFewDecodeMinutes Refusal = "TooFewDecodeMinutes"
	// NoStepSpread is D whose minutes do not span MinStepSpread in step time:
	// load has not moved enough to tell perStep from base. A flat fleet lands
	// here for as long as it stays flat.
	NoStepSpread Refusal = "NoStepSpread"
	// NonPositiveStepSlope is a fitted perStep not above zero.
	NonPositiveStepSlope Refusal = "NonPositiveStepSlope"
	// NegativePromptSlope is a fitted perToken below zero.
	NegativePromptSlope Refusal = "NegativePromptSlope"
	// NonPositiveDecodePlane is a plane not above zero at the shortest prompt
	// and the shortest step it read: it prices no time where it was measured.
	// Its intercept may be under zero: nothing reads it there, and no figure
	// prices under the old sum wherever it is read (whatif.DecodeTerm). On the
	// staircase run's warm-up it is -2.1 ms and the plane is sound.
	NonPositiveDecodePlane Refusal = "NonPositiveDecodePlane"
	// NonPositiveDecodeBase is D fitted at one prompt with a base not above
	// zero: there the base stands for the whole prompt's part.
	NonPositiveDecodeBase Refusal = "NonPositiveDecodeBase"
	// TooFewHopWindows is R with fewer than MinHopWindows admitted windows.
	TooFewHopWindows Refusal = "TooFewHopWindows"
	// NonPositiveHop is an R not above zero, at one prompt length or at any
	// of a line's: the engines' means already hold the router's.
	NonPositiveHop Refusal = "NonPositiveHop"
	// NoRouterMean is R with no router TTFT _sum and _count read at all.
	NoRouterMean Refusal = "NoRouterMean"
	// FitNotSettled is a fit that stands but has not for FitSetCycles: the
	// fall-back is still priced.
	FitNotSettled Refusal = "FitNotSettled"
)

// DecodeFit is D as learned: base + perToken*I + perStep*ITL, seconds.
type DecodeFit struct {
	// Base is the intercept, seconds. With HeldPromptTokens it is the prompt's
	// part too.
	Base float64
	// PerToken is seconds per prompt token; 0 with HeldPromptTokens.
	PerToken float64
	// PerStep is TTFT seconds per second of ITL.
	PerStep float64
	// HeldPromptTokens is the shortest prompt the minutes read, set when they
	// did not span MinPromptSpread: no perToken can be told from Base, and the
	// caller scales Base by the prompt from there (whatif.PromptLine). 0 with
	// a PerToken fitted.
	HeldPromptTokens float64
	// Minutes is the admitted pod-minutes.
	Minutes int
	// Refused says why no fit stands; "" with one.
	Refused Refusal
}

// HopFit is R as learned: Base + PerToken*I, seconds.
type HopFit struct {
	// Base is the intercept, seconds, and with HeldPromptTokens the median R.
	Base float64
	// PerToken is seconds per prompt token; 0 with HeldPromptTokens.
	PerToken float64
	// HeldPromptTokens is the shortest prompt read, set with too few prompt
	// lengths for a line. 0 with PerToken fitted.
	HeldPromptTokens float64
	// Windows is the admitted router windows.
	Windows int
	// FromWindowMeans says R was read on its windows' means
	// (DecodeTermCycle.HopWindowMeans): the median of every admitted window,
	// held at their median prompt, with no line in the prompt.
	FromWindowMeans bool
	// Refused says why no R stands; "" with one.
	Refused Refusal
}

// HeldDecode is the decode engine's TTFT on the window's quiet rows: the
// largest of the last HeldDecodeAge, as a pair with its prompt and step time.
// Quiet is what admits a row to the fit, so it holds no slot wait, which the
// model prices apart, and no speculating row, whose AvgITL is a step and not a
// token. With DecodeTermCycle.SpeculatingHeld, a speculating quiet row is held
// where no other is (StepTokens). Zero with no such row.
type HeldDecode struct {
	Seconds, PromptTokens, ITLSeconds float64
	// StepTokens is the tokens a step of a speculating row emitted, 1 + its
	// SpecAcceptedPerStep, when ITLSeconds is that row's AvgITL over them
	// (DecodeTermCycle.ITLPerToken): per token, as the line it is set
	// against. 0 for a row read as it is.
	StepTokens float64
}

// DecodeTermEstimate is what a decode variant's window has learned.
type DecodeTermEstimate struct {
	Decode DecodeFit
	Hop    HopFit
	// Held is what stands in for D with no fit.
	Held HeldDecode
	// WholePromptTokens is the decode rows' mean whole prompt on the last
	// cycle that read one, request-weighted; 0 with none.
	WholePromptTokens float64
	// Rest is the router's rest (rest_level.go), read on every router window;
	// the zero value where none is read.
	Rest RestFit
	// StreamMix is the non-streamed share and output length (stream_mix.go),
	// read on every router window; the zero value with none read.
	StreamMix StreamMixFit
	// StepLaw is the decode step law (decode_step_law.go), which stands for
	// D ahead of Decode and Held wherever it is not refused.
	StepLaw StepLawFit
}

// DecodeTermCycle is what one cycle gives a window.
type DecodeTermCycle struct {
	Now time.Time
	// Prefill and Decode are the rows of the model's prefill variants and of
	// the one decode variant.
	Prefill, Decode []domain.ReplicaMetrics
	// PromptTokens is the model's E[I_eff] of the cycle, the prompt of the
	// router's window; D reads each row's own prompt of the minute. 0 admits
	// nothing.
	PromptTokens float64
	// Router is the router's latency of the cycle; nil with none read.
	Router *domain.RouterLatency
	// Settled is nil, or the settle tracker's reading of a row: a replica
	// still warming up is not admitted.
	Settled *Settle
	// RouterHeld says the router held requests this cycle: a router window
	// over it holds a flow-control wait, which is not the hop.
	RouterHeld bool
	// HopUnqueued admits a router window to R only when no cycle of it had a
	// prefill row with requests waiting (prefillQueued). Off, the queue is
	// no gate, as before. A queued prefill pod's mean TTFT is its queue: the
	// window's R is then the router's five-minute mean less the engines'
	// one-minute means, two figures of many seconds read while both climb,
	// and not the hop. On the Qwen3-32B staircase's warm-up the 15 windows
	// of a burst at the prefill knee read R from 0.03 to 0.56 s, against 4 ms
	// at low load, and the line through them put 0.31 s on every 8k prompt
	// (slo.SwitchTTFTHopUnqueued).
	HopUnqueued bool
	// SpeculatingHeld reads a decode row that speculates (SpecAcceptedPerStep
	// above 0), quiet by every other gate, for the held D alone, never for
	// D's fit: its AvgTTFT is the decode engine's own measured mean, the KV
	// pull, the queue for it and the first steps, whatever a step emits. Its
	// AvgITL is a step, so where the line it is set against is per token
	// (ITLPerToken) it is read over the tokens a step emits. Off, as before,
	// such a row is no reading, and where every decode row speculates the
	// term is omitted: T_xfer + ITL stands for a measured decode TTFT
	// (slo.SwitchTTFTDecodeSpeculatingHeld). It counts the decode engine
	// once: R is the router's mean less both engines' means (hopOver), every
	// decode row's TTFT taken out whether it speculates or not, so R never
	// holds the decode engine's time, and D supplies it. The switch reads no
	// router window and leaves R as it is.
	SpeculatingHeld bool
	// ITLPerToken says the line the term is priced on is per accepted token
	// (saturation.SwitchITLPerToken), as the planner's is; the slo analyzer's
	// is per step. Read with SpeculatingHeld only.
	ITLPerToken bool
	// HopWindowMeans reads R on its router windows' means, not on each
	// cycle's (slo.SwitchTTFTHopWindowMeans). Off, as before.
	//
	// Why: the per-cycle gates hold every cycle of a window to
	// MaxHopRateRatio on the rate and MaxPromptDrift on the prompt, largest
	// over least. They are there to keep out a ramp, which parts the
	// router's request-weighted mean from the engines' cycle means. On a
	// production fleet the one-minute rate and prompt a 15 s cycle reads
	// move past both from noise alone, ramp or none: a P/D fleet's day
	// admitted no window, and R was priced at the assumed
	// AssumedRouterHopSeconds against a measured remainder many times it.
	//
	// The rule, stated before any recording was read with it:
	//   - Admission (hopOverMeans), per router window: the cycles enough and
	//     spanning the window, as before; no cycle with the router holding
	//     requests, as before; no cycle with a prefill row queued
	//     (prefillQueued), whatever HopUnqueued says; the window's mean rate
	//     at least MinHopRequestRate. The steadiness gates are read on means:
	//     the window's cycles split in time into an earlier and a later half,
	//     the halves' mean rates within MaxHopRateRatio of each other, and
	//     their rate-weighted mean prompts within 1+MaxPromptDrift. A ramp
	//     moves the halves apart; noise around a level averages out of both.
	//   - R of a window: the router's mean less the engines' rate-weighted
	//     means, as before.
	//   - The fit (fitHopMeans): with fewer than MinHopMeanWindows admitted
	//     windows, TooFewHopWindows. Otherwise R is the median of every
	//     admitted window's, and is held at the median of their prompts
	//     (HeldPromptTokens): flat below it, scaled up with the prompt above
	//     it, so that a line through it with a base at or above zero never
	//     reads higher. No line is fitted: a noisy prompt makes clusters of
	//     no real length. A median not above zero is NonPositiveHop.
	//   - The fit is flagged HopFit.FromWindowMeans.
	HopWindowMeans bool
	// RestHalfLife is the half-life of the router's rest, its mean less both
	// engines' (rest_level.go, DecodeTermEstimate.Rest), DefaultRestHalfLife
	// where 0. The rest is learned on every cycle that reads a router mean,
	// whatever the switches: with no hop fit it stands for R
	// (whatif.TermFromEstimate). It was learned only with
	// slo.SwitchTTFTPrefillQueueTail once; without it a refused hop fell back
	// to whatif.AssumedRouterHopSeconds, 20 ms, where a coordinated fleet's live
	// window measured a rest of 0.8 s.
	RestHalfLife time.Duration
}

// decodeSample is one pod-minute of a decode row.
type decodeSample struct {
	at                time.Time
	ttft, itl, prompt float64
	// stepTokens is HeldDecode.StepTokens.
	stepTokens float64
}

// engineCycle is one cycle's engine means, for the router's window.
type engineCycle struct {
	at                    time.Time
	prefill, decode, rate float64
	prompt                float64
	// itl and out are the decode rows' rate-weighted mean ITL and output
	// tokens, 0 where not read (the rest's generation time).
	itl, out float64
	// papi and dapi are the prefill and decode rows' rate-weighted mean API
	// server time outside the engine (domain.ReplicaMetrics.AvgFrontendTime),
	// read where papiOK and dapiOK (the rest's steps, RestSteps).
	papi, dapi     float64
	papiOK, dapiOK bool
	// held is the router holding requests; queued a prefill row with
	// requests waiting (prefillQueued).
	held, queued bool
}

// hopSample is one router window's R.
type hopSample struct {
	at        time.Time
	r, prompt float64
}

// DecodeTermWindow is one decode variant's readings of D and R. It holds no
// persisted state, as the rest of the package does not, and takes its lock from
// its owner.
type DecodeTermWindow struct {
	lastAt map[string]time.Time
	decode []decodeSample
	// spec is the speculating rows' minutes, read with
	// DecodeTermCycle.SpeculatingHeld for held alone, never for D's fit.
	spec    []decodeSample
	engines []engineCycle
	hops    []hopSample
	lastHop time.Time
	// rests is the router windows' rest (rest_level.go),
	// lastRest the last taken and restHalfLife the last cycle's half-life.
	rests        []restSample
	lastRest     time.Time
	restHalfLife time.Duration
	// mixes is the router windows' non-streamed mix (stream_mix.go), lastMix
	// the last taken.
	mixes   []mixSample
	lastMix time.Time
	// now is the last cycle seen, whole the decode rows' whole prompt there
	// and routerSeen whether a router mean was ever read.
	now        time.Time
	whole      float64
	routerSeen bool
	// windowMeans is the last cycle's DecodeTermCycle.HopWindowMeans: which
	// fit reads the windows.
	windowMeans bool
	// accelerator and args are what the readings were taken under.
	accelerator, args string
	// decodeLatch and hopLatch say whether a fit of D and of R is priced, and
	// decodeFit and hopFit are what the last cycle priced. stoodDecode and
	// stoodHop are the last fit that stood, which a priced fit holds to while
	// refused readings count up to FitClearCycles.
	decodeLatch, hopLatch  fitLatch
	decodeFit, stoodDecode DecodeFit
	hopFit, stoodHop       HopFit
	// law is the current deployment's running sums of the step law
	// (decode_step_law.go), pool the class's k it reads and feeds, and
	// itlPerToken the last cycle's DecodeTermCycle.ITLPerToken.
	law         stepLawSums
	pool        *StepCountPool
	itlPerToken bool
}

// fitLatch is the choice between a fit and its fall-back. It is not persisted: a
// restart comes up on the fall-back, the safe side, and needs FitSetCycles of a
// fit again, which the empty window would need more than anyway.
type fitLatch struct {
	fit bool
	// run counts the consecutive cycles against the choice.
	run int
}

// step takes one cycle's verdict and returns the choice.
func (l *fitLatch) step(admissible bool) bool {
	if admissible == l.fit {
		l.run = 0
		return l.fit
	}
	l.run++
	need := FitClearCycles
	if admissible {
		need = FitSetCycles
	}
	if l.run >= need {
		l.fit, l.run = admissible, 0
	}
	return l.fit
}

// settle fits this cycle's readings and latches each fit against its fall-back.
func (w *DecodeTermWindow) settle() {
	if w.pool != nil {
		k, precision := w.law.stepCount()
		w.pool.set(w, k, precision)
	}
	d, h := fitDecode(w.decode), fitHop(w.hops)
	if w.windowMeans {
		h = fitHopMeans(w.hops)
	}
	if !w.routerSeen {
		h.Refused = NoRouterMean
	}
	dOK, hOK := d.Refused == "", h.Refused == ""
	if dOK {
		w.stoodDecode = d
	}
	if hOK {
		w.stoodHop = h
	}
	switch priced := w.decodeLatch.step(dOK); {
	case priced:
		w.decodeFit = w.stoodDecode
	case dOK:
		w.decodeFit = DecodeFit{Minutes: d.Minutes, Refused: FitNotSettled}
	default:
		w.decodeFit = d
	}
	switch priced := w.hopLatch.step(hOK); {
	case priced:
		w.hopFit = w.stoodHop
	case hOK:
		w.hopFit = HopFit{Windows: h.Windows, FromWindowMeans: h.FromWindowMeans, Refused: FitNotSettled}
	default:
		w.hopFit = h
	}
}

// NewDecodeTermWindow returns an empty window, with a pool of its own.
func NewDecodeTermWindow() *DecodeTermWindow {
	return NewDecodeTermWindowIn(nil)
}

// NewDecodeTermWindowIn returns an empty window that reads and feeds the class's
// pooled k (StepCountPool); nil gives it a pool of its own.
func NewDecodeTermWindowIn(pool *StepCountPool) *DecodeTermWindow {
	if pool == nil {
		pool = NewStepCountPool()
	}
	w := &DecodeTermWindow{lastAt: map[string]time.Time{}, pool: pool}
	w.settle()
	return w
}

// Under says what the next readings are taken under. D and R are properties of
// the engine, so a change of accelerator or of engine arguments sweeps the
// window, as the line's does (slo.linesUnderArgs): the old engine's minutes are
// neither refitted nor held as the new one's. An unknown value changes nothing.
// The step law's x0 and x1 start over with the rest; its k does not: the old
// deployment's reading is handed to the pool, which keeps it.
func (w *DecodeTermWindow) Under(accelerator, args string) {
	moved := accelerator != "" && w.accelerator != "" && accelerator != w.accelerator ||
		args != "" && w.args != "" && args != w.args
	if accelerator != "" {
		w.accelerator = accelerator
	}
	if args != "" {
		w.args = args
	}
	if moved {
		w.pool.finish(w)
		*w = DecodeTermWindow{lastAt: map[string]time.Time{}, now: w.now, routerSeen: w.routerSeen,
			accelerator: w.accelerator, args: w.args, pool: w.pool}
	}
}

// Observe takes one cycle.
func (w *DecodeTermWindow) Observe(c DecodeTermCycle) {
	defer w.settle()
	w.now = c.Now
	w.windowMeans = c.HopWindowMeans
	w.itlPerToken = c.ITLPerToken
	w.prune(c.Now)
	if whole, ok := wholePrompt(c.Decode); ok {
		w.whole = whole
	}
	if !finitePositive(c.PromptTokens) {
		return
	}
	for _, rm := range c.Decode {
		itl, ttft, prompt, ok := admittedDecodeRow(rm, c.SpeculatingHeld)
		if !ok || !c.Settled.Settled(rm, c.Now) {
			continue
		}
		if at, seen := w.lastAt[rm.PodName]; seen && c.Now.Sub(at) < SampleSpacing {
			continue
		}
		w.lastAt[rm.PodName] = c.Now
		// Every quiet row the switch admits reads the step law: its AvgITL is
		// a step, which is what the law is in. With the switch off a row that
		// speculates is no reading of any kind, as before.
		w.law.add(c.Now, prompt, itl, ttft, 1+max(rm.SpecAcceptedPerStep, 0))
		speculating := rm.SpecAcceptedPerStep > 0
		s := decodeSample{at: c.Now, ttft: ttft, itl: itl, prompt: prompt}
		if !speculating {
			w.decode = append(w.decode, s)
			continue
		}
		if c.ITLPerToken {
			s.stepTokens = 1 + rm.SpecAcceptedPerStep
			s.itl /= s.stepTokens
		}
		w.spec = append(w.spec, s)
	}
	if len(w.decode) > maxDecodeSamples {
		w.decode = slices.Clone(w.decode[len(w.decode)-maxDecodeSamples:])
	}
	if len(w.spec) > maxDecodeSamples {
		w.spec = slices.Clone(w.spec[len(w.spec)-maxDecodeSamples:])
	}
	w.observeRouter(c)
}

// admittedDecodeRow is a row's step time and TTFT, in seconds, and its prompt of
// the same minute, when the row is admitted: serving, both means known, carrying
// requests at the prompt it states, with its slot queue read and empty (that
// wait is W_decode, priced apart; an unknown queue is not an empty one) and no
// more than MaxDecodeQueue waiting at all, and with no speculation, where AvgITL
// is a step and the line a token. speculating admits a row that speculates,
// every other gate held: the caller reads it for the held D alone, never for
// D's fit (DecodeTermCycle.SpeculatingHeld).
func admittedDecodeRow(rm domain.ReplicaMetrics, speculating bool) (itl, ttft, prompt float64, ok bool) {
	switch {
	case !Serving(rm), !rm.AvgTTFTKnown, !finitePositive(rm.AvgTTFT),
		rm.ITLState() != domain.ITLFinite, !finitePositive(rm.AvgITL),
		rm.SpecAcceptedPerStep > 0 && !speculating, !rm.CapacityQueueKnown, rm.CapacityQueueLength > 0, rm.QueueLength > MaxDecodeQueue:
		return 0, 0, 0, false
	}
	rate, known := requestRate(rm)
	if !known || !(rate >= MinDecodeRequestRate) || float64(rm.QueueLength)/rate > MaxDecodeQueueWait {
		return 0, 0, 0, false
	}
	recent, long := rm.AvgInputTokensRecent, rm.AvgInputTokens
	if !finitePositive(recent) || !finitePositive(long) || !(math.Abs(recent/long-1) <= MaxDecodePromptDrift) {
		return 0, 0, 0, false
	}
	return rm.AvgITL, rm.AvgTTFT, recent, true
}

// observeRouter folds the cycle's engines into the router's window and, with
// the router's mean to set them against, takes R once per SampleSpacing.
func (w *DecodeTermWindow) observeRouter(c DecodeTermCycle) {
	p, pRate, pOK := engineMean(c.Prefill)
	d, _, dOK := engineMean(c.Decode)
	if pOK && dOK {
		e := engineCycle{at: c.Now, prefill: p, decode: d, rate: pRate, prompt: c.PromptTokens,
			held: c.RouterHeld, queued: prefillQueued(c.Prefill)}
		e.itl, e.out = decodeGeneration(c.Decode)
		e.papi, e.papiOK = frontendMean(c.Prefill)
		e.dapi, e.dapiOK = frontendMean(c.Decode)
		w.engines = append(w.engines, e)
	}
	r := c.Router
	if r == nil || !(r.WindowSeconds > 0) || !finitePositive(r.TTFTSumRate) || !finitePositive(r.TTFTCountRate) {
		return
	}
	w.routerSeen = true
	span := time.Duration(r.WindowSeconds * float64(time.Second))
	cut := slices.IndexFunc(w.engines, func(e engineCycle) bool { return c.Now.Sub(e.at) < span })
	if cut < 0 {
		w.engines = nil
		return
	}
	w.engines = slices.Clone(w.engines[cut:])
	w.observeMix(c, r)
	w.observeRest(c, r.TTFTSumRate/r.TTFTCountRate, r, span)
	if !w.lastHop.IsZero() && c.Now.Sub(w.lastHop) < SampleSpacing {
		return
	}
	over := hopOver
	if c.HopWindowMeans {
		over = hopOverMeans
	}
	hop, prompt, ok := over(w.engines, r.TTFTSumRate/r.TTFTCountRate, span, c.HopUnqueued)
	if !ok {
		return
	}
	w.lastHop = c.Now
	w.hops = append(w.hops, hopSample{at: c.Now, r: hop, prompt: prompt})
	if len(w.hops) > maxHopSamples {
		w.hops = slices.Clone(w.hops[len(w.hops)-maxHopSamples:])
	}
}

// hopOver is R over one router window: the router's mean less the engines'
// means over its cycles, each weighted by its cycle's rate. False unless the
// window is steady: cycles enough, spanning it, the prompt held to
// MaxPromptDrift, the rate to MaxHopRateRatio, and no cycle with the router
// holding requests: the router's mean starts before flow control, so such a
// window would count the queue in R, and the model prices it apart. With
// unqueued (DecodeTermCycle.HopUnqueued), no cycle with a prefill row
// holding requests waiting either.
func hopOver(cycles []engineCycle, router float64, span time.Duration, unqueued bool) (hop, prompt float64, ok bool) {
	if len(cycles) < MinHopCycles {
		return 0, 0, false
	}
	first, last := cycles[0], cycles[len(cycles)-1]
	if float64(last.at.Sub(first.at)) < minHopWindowShare*float64(span) {
		return 0, 0, false
	}
	loRate, hiRate, loPrompt, hiPrompt := first.rate, first.rate, first.prompt, first.prompt
	var p, d, weight, tokens float64
	for _, e := range cycles {
		if e.held || unqueued && e.queued {
			return 0, 0, false
		}
		loRate, hiRate = min(loRate, e.rate), max(hiRate, e.rate)
		loPrompt, hiPrompt = min(loPrompt, e.prompt), max(hiPrompt, e.prompt)
		p += e.prefill * e.rate
		d += e.decode * e.rate
		tokens += e.prompt * e.rate
		weight += e.rate
	}
	if !(loRate >= MinHopRequestRate) || !(hiRate <= MaxHopRateRatio*loRate) || !(hiPrompt <= (1+MaxPromptDrift)*loPrompt) {
		return 0, 0, false
	}
	hop = router - p/weight - d/weight
	return hop, tokens / weight, isFinite(hop)
}

// hopOverMeans is R over one router window read on its means
// (DecodeTermCycle.HopWindowMeans, where the rule is): hopOver's cycle, span
// and held gates; no cycle with a prefill row queued, unqueued or not; and the
// rate and prompt gates read on the window's earlier and later halves, not on
// each cycle. unqueued is taken for hopOver's signature: the queue's gate
// always holds here.
func hopOverMeans(cycles []engineCycle, router float64, span time.Duration, _ bool) (hop, prompt float64, ok bool) {
	if len(cycles) < MinHopCycles {
		return 0, 0, false
	}
	first, last := cycles[0], cycles[len(cycles)-1]
	if float64(last.at.Sub(first.at)) < minHopWindowShare*float64(span) {
		return 0, 0, false
	}
	for _, e := range cycles {
		if e.held || e.queued {
			return 0, 0, false
		}
	}
	half := len(cycles) / 2
	early, late := halfMeans(cycles[:half]), halfMeans(cycles[half:])
	whole := halfMeans(cycles)
	if !(whole.rate >= MinHopRequestRate) || !(early.rate > 0) || !(late.rate > 0) || !(early.prompt > 0) || !(late.prompt > 0) {
		return 0, 0, false
	}
	if !(max(early.rate, late.rate) <= MaxHopRateRatio*min(early.rate, late.rate)) ||
		!(max(early.prompt, late.prompt) <= (1+MaxPromptDrift)*min(early.prompt, late.prompt)) {
		return 0, 0, false
	}
	hop = router - whole.prefill - whole.decode
	return hop, whole.prompt, isFinite(hop)
}

// cycleMeans is a run of cycles' means: the rate a plain mean, the engines'
// TTFTs and the prompt weighted by each cycle's rate, as hopOver weighs them.
type cycleMeans struct {
	rate, prefill, decode, prompt float64
}

// halfMeans is the means of cycles; zero with no rate among them.
func halfMeans(cycles []engineCycle) cycleMeans {
	var out cycleMeans
	var weight float64
	for _, e := range cycles {
		out.rate += e.rate
		out.prefill += e.prefill * e.rate
		out.decode += e.decode * e.rate
		out.prompt += e.prompt * e.rate
		weight += e.rate
	}
	if len(cycles) == 0 || !(weight > 0) {
		return cycleMeans{}
	}
	out.rate /= float64(len(cycles))
	out.prefill, out.decode, out.prompt = out.prefill/weight, out.decode/weight, out.prompt/weight
	return out
}

// prefillQueued says a serving prefill row holds requests waiting for compute:
// its capacity queue where the row reads one (the deferred part is not a
// queue, as Cycle.QueueByCapacity reads it), else its whole waiting count. An
// unread waiting count reads as none, as queuedForCapacity reads it.
func prefillQueued(rows []domain.ReplicaMetrics) bool {
	for _, rm := range rows {
		if !Serving(rm) {
			continue
		}
		waiting := rm.QueueLength
		if rm.CapacityQueueKnown {
			waiting = rm.CapacityQueueLength
		}
		if waiting > 0 {
			return true
		}
	}
	return false
}

// wholePrompt is the serving rows' mean one-minute prompt, weighted by request
// rate. False with no such row.
func wholePrompt(rows []domain.ReplicaMetrics) (float64, bool) {
	var weighted, weight float64
	for _, rm := range rows {
		rr, known := requestRate(rm)
		if !Serving(rm) || !known || !finitePositive(rr) || !finitePositive(rm.AvgInputTokensRecent) {
			continue
		}
		weighted += rr * rm.AvgInputTokensRecent
		weight += rr
	}
	if !(weight > 0) {
		return 0, false
	}
	return weighted / weight, true
}

// decodeGeneration is the serving decode rows' rate-weighted mean ITL and
// output tokens a request, 0 and 0 with no row reading both.
func decodeGeneration(rows []domain.ReplicaMetrics) (itl, out float64) {
	var wi, wo, rw float64
	for _, rm := range rows {
		rr, known := requestRate(rm)
		if !Serving(rm) || !known || !finitePositive(rr) || rm.ITLState() != domain.ITLFinite || !finitePositive(rm.AvgITL) ||
			!finitePositive(rm.AvgOutputTokens) {
			continue
		}
		wi += rr * rm.AvgITL
		wo += rr * rm.AvgOutputTokens
		rw += rr
	}
	if !(rw > 0) {
		return 0, 0
	}
	return wi / rw, wo / rw
}

// frontendMean is the serving rows' mean API server time outside the engine
// (AvgFrontendTime), weighted by request rate; false with no row reading it.
func frontendMean(rows []domain.ReplicaMetrics) (float64, bool) {
	var sum, rw float64
	for _, rm := range rows {
		rr, known := requestRate(rm)
		if !Serving(rm) || !known || !finitePositive(rr) || !rm.AvgFrontendTimeKnown || !isFinite(rm.AvgFrontendTime) {
			continue
		}
		sum += rr * rm.AvgFrontendTime
		rw += rr
	}
	if !(rw > 0) {
		return 0, false
	}
	return sum / rw, true
}

// engineMean is the serving rows' mean AvgTTFT, weighted by request rate, and
// that rate's sum. False with no such row.
func engineMean(rows []domain.ReplicaMetrics) (mean, rate float64, ok bool) {
	var weighted float64
	for _, rm := range rows {
		rr, known := requestRate(rm)
		if !Serving(rm) || !rm.AvgTTFTKnown || !finitePositive(rm.AvgTTFT) || !known || !finitePositive(rr) {
			continue
		}
		weighted += rr * rm.AvgTTFT
		rate += rr
	}
	if !(rate > 0) {
		return 0, 0, false
	}
	return weighted / rate, rate, true
}

// prune drops what is older than Retention.
func (w *DecodeTermWindow) prune(now time.Time) {
	w.decode = slices.DeleteFunc(w.decode, func(s decodeSample) bool { return now.Sub(s.at) > Retention })
	w.spec = slices.DeleteFunc(w.spec, func(s decodeSample) bool { return now.Sub(s.at) > Retention })
	w.hops = slices.DeleteFunc(w.hops, func(s hopSample) bool { return now.Sub(s.at) > Retention })
	w.rests = slices.DeleteFunc(w.rests, func(s restSample) bool { return now.Sub(s.at) > Retention })
	w.mixes = slices.DeleteFunc(w.mixes, func(s mixSample) bool { return now.Sub(s.at) > Retention })
	w.engines = slices.DeleteFunc(w.engines, func(e engineCycle) bool { return now.Sub(e.at) > engineHorizon })
	maps.DeleteFunc(w.lastAt, func(_ string, at time.Time) bool { return now.Sub(at) > Retention })
}

// Estimate is what the window supports now, as of its last cycle: each fit past
// its latch, or its fall-back with the reason.
func (w *DecodeTermWindow) Estimate() DecodeTermEstimate {
	est := DecodeTermEstimate{Decode: w.decodeFit, Hop: w.hopFit, Held: w.held(), WholePromptTokens: w.whole,
		StepLaw: w.stepLaw()}
	if len(w.rests) > 0 {
		est.Rest = fitRest(w.rests, w.now, w.restHalfLife)
	}
	if len(w.mixes) > 0 {
		est.StreamMix = fitStreamMix(w.mixes, w.now, w.restHalfLife)
	}
	return est
}

// stepLaw is the step law at the pool's k, as of the last cycle.
func (w *DecodeTermWindow) stepLaw() StepLawFit {
	if w.pool == nil {
		return StepLawFit{Refused: TooFewDecodeMinutes}
	}
	k, prior := w.pool.StepCount()
	out := w.law.fit(k)
	out.StepCountFromPrior = prior
	if w.itlPerToken && w.law.w > 0 {
		out.StepTokens = w.law.tokens / w.law.w
	}
	return out
}

// held is the largest TTFT of the last HeldDecodeAge's quiet rows, a pair from
// one row: the largest, as S1 reads the measured figure, the side that asks for
// more. With no such row that does not speculate, the largest of the
// speculating ones (DecodeTermCycle.SpeculatingHeld), by the same rule.
func (w *DecodeTermWindow) held() HeldDecode {
	if top := w.largest(w.decode); top.Seconds > 0 {
		return top
	}
	return w.largest(w.spec)
}

// largest is the sample of the last HeldDecodeAge with the largest TTFT, as a
// held pair.
func (w *DecodeTermWindow) largest(samples []decodeSample) HeldDecode {
	var top HeldDecode
	for _, s := range samples {
		if w.now.Sub(s.at) <= HeldDecodeAge && s.ttft > top.Seconds {
			top = HeldDecode{Seconds: s.ttft, PromptTokens: s.prompt, ITLSeconds: s.itl, StepTokens: s.stepTokens}
		}
	}
	return top
}

// fitDecode fits D over the admitted minutes, untrimmed. With the prompts
// spanning MinPromptSpread it is the three-term least squares; otherwise TTFT
// against ITL alone, whose intercept is then the prompt's part as well, held at
// the shortest prompt read, so that the caller's scaling reads high. A plane must
// stand above zero at the shortest prompt and step it read.
func fitDecode(samples []decodeSample) DecodeFit {
	out := DecodeFit{Minutes: len(samples)}
	if len(samples) < MinDecodeMinutes {
		out.Refused = TooFewDecodeMinutes
		return out
	}
	itl := make([]float64, len(samples))
	prompt := make([]float64, len(samples))
	ttft := make([]float64, len(samples))
	for i, s := range samples {
		itl[i], prompt[i], ttft[i] = s.itl, s.prompt, s.ttft
	}
	if spreadOf(itl) < MinStepSpread {
		out.Refused = NoStepSpread
		return out
	}
	if spreadOf(prompt) < MinPromptSpread {
		base, slope := ols(itl, ttft)
		switch {
		case !(slope > 0) || !isFinite(slope):
			out.Refused = NonPositiveStepSlope
		case !(base > 0) || !isFinite(base):
			out.Refused = NonPositiveDecodeBase
		default:
			out.Base, out.PerStep, out.HeldPromptTokens = base, slope, slices.Min(prompt)
		}
		return out
	}
	base, perToken, perStep, ok := olsTwo(prompt, itl, ttft)
	switch {
	case !ok || !(perStep > 0):
		out.Refused = NonPositiveStepSlope
	case !(perToken >= 0):
		out.Refused = NegativePromptSlope
	case !(base+perToken*slices.Min(prompt)+perStep*slices.Min(itl) > 0):
		out.Refused = NonPositiveDecodePlane
	default:
		out.Base, out.PerToken, out.PerStep = base, perToken, perStep
	}
	return out
}

// spreadOf is the second largest of xs over the second smallest: each end holds
// two minutes. 0 with fewer than two.
func spreadOf(xs []float64) float64 {
	if len(xs) < 2 {
		return 0
	}
	s := slices.Sorted(slices.Values(xs))
	return s[len(s)-2] / s[1]
}

// olsTwo is the least-squares plane y = a + b*u + c*v. ok is false when the
// solve is singular: u and v move together, or one of them not at all.
func olsTwo(us, vs, ys []float64) (a, b, c float64, ok bool) {
	n := float64(len(us))
	var mu, mv, my float64
	for i := range us {
		mu += us[i]
		mv += vs[i]
		my += ys[i]
	}
	mu, mv, my = mu/n, mv/n, my/n
	var suu, svv, suv, suy, svy float64
	for i := range us {
		du, dv, dy := us[i]-mu, vs[i]-mv, ys[i]-my
		suu += du * du
		svv += dv * dv
		suv += du * dv
		suy += du * dy
		svy += dv * dy
	}
	det := suu*svv - suv*suv
	if !(det > minSolveDet*suu*svv) {
		return 0, 0, 0, false
	}
	b = (suy*svv - svy*suv) / det
	c = (svy*suu - suy*suv) / det
	a = my - b*mu - c*mv
	return a, b, c, isFinite(a) && isFinite(b) && isFinite(c)
}

// fitHop reads R from the admitted windows. A window that held a queue or a ramp
// its gates missed reads far off (one phase of the staircase run read a spread of
// 28 ms around a median of 12.5 ms), so each prompt length gives its median, as
// a's clusters do: two lengths or more, spanning
// MinPromptSpread, give a line through the medians; otherwise R is the median
// of all, held at the shortest prompt. A slope below zero is held too, at the
// largest median, the side that asks for more.
func fitHop(samples []hopSample) HopFit {
	out := HopFit{Windows: len(samples)}
	if len(samples) < MinHopWindows {
		out.Refused = TooFewHopWindows
		return out
	}
	prompt := make([]float64, len(samples))
	r := make([]float64, len(samples))
	for i, s := range samples {
		prompt[i], r[i] = s.prompt, s.r
	}
	var xs, ys []float64
	for _, c := range promptClusters(prompt, r) {
		if c.n >= MinQuadraticClusterMinutes {
			xs, ys = append(xs, c.x), append(ys, c.y)
		}
	}
	held := median(slices.Clone(r))
	shortest := slices.Min(prompt)
	if len(xs) >= 2 && xs[len(xs)-1] >= MinPromptSpread*xs[0] {
		if !(slices.Min(ys) > 0) {
			out.Refused = NonPositiveHop
			return out
		}
		base, slope := ols(xs, ys)
		if slope >= 0 && isFinite(base) {
			out.Base, out.PerToken = base, slope
			return out
		}
		held = slices.Max(ys)
	}
	if !(held > 0) {
		out.Refused = NonPositiveHop
		return out
	}
	out.Base, out.HeldPromptTokens = held, shortest
	return out
}

// fitHopMeans reads R on window means (DecodeTermCycle.HopWindowMeans, where
// the rule is): the median of the admitted windows' R, held at the median of
// their prompts, from MinHopMeanWindows windows; no line in the prompt.
func fitHopMeans(samples []hopSample) HopFit {
	out := HopFit{Windows: len(samples), FromWindowMeans: true}
	if len(samples) < MinHopMeanWindows {
		out.Refused = TooFewHopWindows
		return out
	}
	prompt := make([]float64, len(samples))
	r := make([]float64, len(samples))
	for i, s := range samples {
		prompt[i], r[i] = s.prompt, s.r
	}
	held := median(r)
	if !(held > 0) || !isFinite(held) {
		out.Refused = NonPositiveHop
		return out
	}
	out.Base, out.HeldPromptTokens = held, median(prompt)
	return out
}
