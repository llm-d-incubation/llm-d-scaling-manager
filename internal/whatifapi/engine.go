package whatifapi

import (
	"context"
	"errors"
	"fmt"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// Resolver resolves a source for one model: the replay of a recording, or of
// a Prometheus window captured and generated in memory, to one cycle. It is
// slow (seconds), and the server calls it once per POST /v1/inputs.
type Resolver interface {
	Resolve(ctx context.Context, req InputsRequest) (*Resolved, error)
}

// SourceLister is implemented by a Resolver that can list the sources it
// reads; the server answers GET /v1/sources from it, and with empty lists
// when the Resolver does not implement it. The server sets SchemaVersion and
// replaces nil lists with empty ones. An error is answered as writeErr
// classes it, so it must name no server path.
type SourceLister interface {
	Sources(ctx context.Context) (SourcesResponse, error)
}

// SourceIdentifier is implemented by a Resolver that can name the version of
// the bytes a request's source reads now without resolving it: a recording
// file's identity, size, modification time and hash. The server answers a
// request it resolved before on the same version from what it resolved
// then, and resolves again once the version moves. ok is false for a source
// with no such version (a Prometheus window), one that cannot be named now,
// or a request that ended; the request is then resolved as it would be
// without this. previous, when set, is a version named before: an
// implementation may answer it without reading the source again where the
// source's cheap marks (a file's identity, size and time) did not move. The
// server passes it to check that a resolve read the version it looked up.
// The version is never shown: it may name a server path.
type SourceIdentifier interface {
	SourceVersion(ctx context.Context, req InputsRequest, previous string) (version string, ok bool)
}

// Resolved is a source resolved: the inputs as the API reports them, less
// their id, and the Pricer that prices fleets from them.
type Resolved struct {
	// Inputs is the response body, but for SchemaVersion and InputsID, which
	// the server sets.
	Inputs InputsResponse
	// Content names the inputs by content (the recording's bytes, the cycle,
	// the model and the variants): the server hashes it into the inputsId.
	Content string
	Pricer  Pricer
	// Series is every cycle of the source, oldest first, for a day plan
	// (POST /v1/dayplan); nil where the source carries none.
	Series []SeriesSample
	// Latency is each cycle's measured latency, Latency[i] the cycle of
	// Series[i], for a backtest (POST /v1/backtest); nil where the source
	// carries none. Nothing that prices a fleet reads it; a plan's
	// estimates read its trends (Config.Estimates, entryTrends).
	Latency []LatencySample
	// Config is the configuration the source says the fleet ran, which a
	// backtest compares between its fit and its test.
	Config RunConfig
	// Folds is the source read at earlier cycles, for the self-check
	// (SelfCheckOf); nil where none was asked. PlannerVersion is what the
	// self-check stamps an issue with.
	Folds          []FoldFit
	PlannerVersion string
	// Mixture is each cycle as the experimental rank-mixture TTFT model
	// reads it, Mixture[i] the cycle of Series[i]
	// (learnreplay.MixtureSeriesFrom); nil unless that model was asked for
	// (BacktestRequest.TTFTModel).
	Mixture []whatif.MixtureCycle
	// Decode is each cycle as the experimental TPOT distribution reads it,
	// Decode[i] the cycle of Series[i] (learnreplay.DecodeSeriesFrom); nil
	// unless that model was asked for (BacktestRequest.TPOTModel).
	Decode []whatif.DecodeCycle
	// TPOTModel is the experimental TPOT distribution Decode was read for
	// (whatif.TPOTRenewalLognormal or whatif.TPOTPerLengthMixture; "" the
	// former), what a day plan and at-replicas fit on it.
	TPOTModel string
	// Engine is the engines' flags those models read, as the source gives
	// them; zero where neither model was asked for. A backtest request that
	// does not state them takes the fit's.
	Engine EngineSlots
	// TTFTModel is how a caller outside a server fits the TTFT model on
	// Mixture (DayPlan): the zero value is v2 at its defaults.
	TTFTModel TTFTModelOptions
	// TPOTMinFitSteps is the fewest fit steps the TPOT distribution fits on
	// for that caller (DayPlan), 0 MinTPOTDistFitSteps.
	TPOTMinFitSteps int
	// Bytes is an estimate of the memory the entry keeps alive (the Pricer,
	// the Series and the Inputs), its weight in the inputs cache
	// (Config.MaxInputsBytes); 0 weighs nothing.
	Bytes int
	// Check, where set, is what the self-check scores Folds on in place of
	// Series, Latency and Decode: a live window's learned span as it stood
	// when its anchor was set (CheckSpan).
	Check *CheckSpan
}

// CheckSpan is the span a live window's self-check is scored on: the cycles
// from the anchor to the folds' cut, fixed until the anchor moves, so that
// the self-check does not move with each read. Key names it, its folds and
// the replay they were read in: a self-check of the same key and terms is
// the same, and the server answers it again (Server.checks).
type CheckSpan struct {
	Key     string
	Series  []SeriesSample
	Latency []LatencySample
	Decode  []whatif.DecodeCycle
}

// EngineSlots is what the experimental backtest models read of the engines'
// flags: the prefill and decode engines' max-num-seqs (PrefillSlots as the
// prompts a prefill rank runs at once: 1 without chunked prefill) and the
// decode engine's num_speculative_tokens; 0 not read (or no speculative
// decoding).
type EngineSlots struct {
	PrefillSlots, DecodeSlots, SpecTokens int
	// Aggregated is the aggregated pods' engine flags as read, for
	// whatif.QueueRankMixtureAgg; nil where none are read.
	Aggregated *whatif.AggEngine
}

// Pricer builds the fleet a scenario prices. It must be safe to call from
// several goroutines.
type Pricer interface {
	// Fleet is the fleet at k. An error is a knob the CLI refuses as a usage
	// error (InputError); a refusal of the data is a figure's, not an error.
	Fleet(k Knobs) (Fleet, error)
}

// AlwaysAnswerer is implemented by a Pricer whose figures are answered at
// their band's safe edge where the model refuses them (the planner's
// slo-always-answer switch, whatif.AnswerRefused): its sizers then answer a
// count where none within the bound meets the targets, the largest they
// searched, flagged whatif.SLOUnmetAtMax, in place of an unmet refusal.
type AlwaysAnswerer interface {
	// AlwaysAnswer reports whether the switch is on.
	AlwaysAnswer() bool
}

// alwaysAnswers reports whether pr answers every figure (AlwaysAnswerer).
func alwaysAnswers(pr Pricer) bool {
	a, ok := pr.(AlwaysAnswerer)
	return ok && a.AlwaysAnswer()
}

// FlagSLOUnmetAtMax is whatif.SLOUnmetAtMax on the wire: a count no count
// within the bound bettered, the largest searched, the need above it.
const FlagSLOUnmetAtMax = string(whatif.SLOUnmetAtMax)

// TimedFleet is a Fleet that can charge the pricing of its figures' bands,
// at the corners of V_P and f, to a request's Timing (StageCorners).
type TimedFleet interface {
	Fleet
	// WithTiming is the fleet charging its corners to t.
	WithTiming(t *Timing) Fleet
}

// fleetFor is pr's fleet at k, charging its corners to ctx's Timing where
// it can.
func fleetFor(ctx context.Context, pr Pricer, k Knobs) (Fleet, error) {
	fl, err := pr.Fleet(k)
	if err != nil {
		return nil, err
	}
	if t := timingOf(ctx); t != nil {
		if tf, ok := fl.(TimedFleet); ok {
			return tf.WithTiming(t), nil
		}
	}
	return fl, nil
}

// Knobs is what changes the fleet a scenario prices: the replica counts, the
// traffic's lengths, the statistics asked, and every assumed term. The rate
// and the targets are not knobs: one fleet prices every rate and target.
type Knobs struct {
	Prefill, Decode int
	// TTFTAnchor is a TTFT measured at the fleet's operating point, which
	// holds the TTFT fallback's band there (whatif.FallbackAnchor); nil
	// holds none. A backtest never sets it: its steps are what it checks.
	TTFTAnchor *TTFTAnchor
	// TPOTScale holds decode's TPOT to a TPOT measured at the fleet's
	// operating point: the measured TPOT over the model's own figure there,
	// at the TPOT target's statistic, on the fleet that ran
	// (bucketTPOTScale). The engine prices decode's steps times it
	// (whatif.Decode.Scaled). 0 prices them as they stand. A backtest never
	// sets it: its steps are what it checks.
	TPOTScale float64
	// TPOTRatioAnchor is R_q at TPOTPercentile as the router measured it at
	// the fleet's operating point, where its histogram's bucket was too
	// wide to place the percentile (routerTPOTRatio): the engine prices the
	// percentile at the mean times it, in place of the R_q it learned over
	// the window, unless one is assumed. Set only beside TPOTScale, under
	// the knee. 0 prices the learned one. A backtest never sets it.
	TPOTRatioAnchor float64
	// TPOTRatioAnchorLower is the least R_q the router's histogram allows
	// where TPOTRatioAnchor was read inside a bucket too wide to place the
	// percentile: that bucket's lower edge over the mean. A percentile
	// priced at TPOTRatioAnchor is an estimate inside the bucket, so a
	// target under its floor but over this edge's is unresolved, not
	// unreachable (whatif.TPOTRatio.Lower). 0 where none was read.
	TPOTRatioAnchorLower float64
	// DecodeServed is a decode rate the fleet that ran served stably at the
	// fleet's operating point (bucketServedRate): the engine holds decode's
	// knee at every count to at least that count's share of it
	// (whatif.Decode.Served), so a rate the fleet was measured to carry is
	// not priced Saturated. The zero value holds none. A backtest never
	// sets it.
	DecodeServed whatif.ServedRate
	// PromptTokens and OutputTokens are stated mean lengths, priced in place
	// of the observed ones (the CLI's --assume-input-tokens and
	// --assume-output-tokens, flagged AssumedShape); 0 is the observed one.
	PromptTokens, OutputTokens float64
	// PromptTokensRead says PromptTokens is a whole prompt read from the
	// source's own cycles (a day plan's bucket, a backtest's step), not
	// stated: its hit is then the source's too, and on a P/D fleet the
	// prefill pods' computed-token hit nets it, as it nets a PrefixHit read
	// from the load's cycles (PrefixHitRead). The decode rows' prefix-cache
	// hit is not a hit of the prefill pods: netted by it, the prompt their
	// caches served was priced as computed.
	PromptTokensRead bool
	// PrefixHit is a stated prefix-cache hit rate in [0, 1), nil the
	// observed one (flagged AssumedShape).
	PrefixHit *float64
	// PrefixHitRead says PrefixHit was read from the source (the load's
	// cycles, ReportShapeAsk.Load), not stated: on a P/D fleet the prefill
	// pods' computed-token hit replaces it, with slo.SwitchTTFTComputedHit on
	// or off, and a stated one governs.
	PrefixHitRead bool
	// PrefillComputedTokens is the prompt the prefill pods computed a
	// request, read over the same cycles as PromptTokens (a backtest's
	// step), off the prefill pods' rows where PromptTokens is read off the
	// decode rows; 0 is none. The prefill work is this prompt, not
	// PromptTokens netted by the hit of the fit's rows: the request-time
	// law is in computed tokens, and a whole prompt netted by another mix's
	// hit prices tokens no pod computed. With slo.SwitchTTFTPrefixAttention
	// on, PromptTokens less it is also the cached context its attention
	// spans (whatif.Prefill.CachedContextRead). PrefixHit is not used for
	// it: that hit nets the decode variant's prompt too.
	PrefillComputedTokens float64
	// PrefillComputedFrom names where PrefillComputedTokens was read where
	// it is not the cycles of PromptTokens themselves: an estimate for a
	// stated prompt with no hit stated (withNearestComputed). Empty is the
	// step's or the bucket's own.
	PrefillComputedFrom string
	// PromptMissScale is a stated prefix hit's move off a bucket's own, as
	// a ratio of misses, (1 - stated) / (1 - the bucket's): the prompt the
	// bucket's prefill pods compute a request is priced that many times as
	// long, netted as the bucket's is (statedAtBucket). 0 or 1 moves none.
	PromptMissScale float64
	// StatedHit is a prefix-cache hit stated at a bucket that shows its
	// own, priced as a move off it (PromptMissScale): PrefixHit and
	// PrefixHitRead stay the bucket's, so the TTFT model still nets the
	// prompt as the bucket's. nil where none was stated there. What reads
	// the source's measurements at their own hits judges the plan at this
	// hit (trendSet.withHit).
	StatedHit *float64
	// CachedTokenCost is phi, the cost of a cached prompt token, priced in
	// place of the one the pricer fitted (CachedTokenCost); nil is the
	// pricer's own. It moves a figure only where the replay turned
	// slo.SwitchTTFTCachedTokenCost on and the prompt has a cached share.
	CachedTokenCost *float64
	// TTFTPercentile and TPOTPercentile are q in (0, 1); 0 is the mean.
	TTFTPercentile, TPOTPercentile float64
	// E2E is the end-to-end target of the requests sent with no stream
	// (Scenario.E2E); zero with none.
	E2E    whatif.E2ETarget
	Assume Assume
	// PromptMaxRatio is the longest prompt over the mean that the histogram
	// Assume.PromptCV was read from bounds (whatif.PromptSpread.MaxRatio),
	// priced beside it: a backtest states each step's own spread, and the
	// bound is the same histogram's. 0 is none; it is ignored without
	// Assume.PromptCV, and where the replay did not turn on
	// slo.SwitchTTFTPromptSupport.
	PromptMaxRatio float64
	// PromptBody is the prompt split at the prefill step budget
	// (whatif.ReadPromptBody) of the same histograms, stated by a backtest
	// step where the Pricer prices one (ChunkedTailPricer); nil is none, and
	// the pricer reads its own window's.
	PromptBody *whatif.PromptBody
	// PromptSizes is the measured computed-prompt size distribution
	// (whatif.ReadPromptSizes) of the same histograms, stated by a
	// backtest step where the Pricer prices one (QueueTailPricer); nil
	// is none, and the pricer reads its own window's. Its budget and
	// slots are the pricer's to state.
	PromptSizes *whatif.PromptSizes
	// OutputDispersion is the spread of the output lengths, D =
	// E[O^2]/E[O]^2 (shape.Dispersion), that a backtest step's decode rows
	// read, priced in place of the fit's where the replay turned
	// saturation.SwitchBacktestStepOutputDispersion on (the planner's
	// default); 0 is the fit's. No flag sets it.
	OutputDispersion float64
	ArrivalCV2       *float64
	// Headroom is the operating point's fraction of the lower knee.
	Headroom float64
}

// TTFTAnchor is a TTFT the router measured at the fleet's operating point:
// Seconds at the TTFT target's statistic, over Rate requests a second, on
// the fleet and shape of At (its counts, its prompt and output read from
// the cycles measured). The engine prices the TTFT fallback at At and Rate
// and holds the band's upper side against Seconds there
// (whatif.FallbackAnchor).
type TTFTAnchor struct {
	At      Knobs
	Rate    float64
	Seconds float64
}

// Fleet prices one fleet. Each method is one of the CLI's own figures, with
// its flags, band and span as the CLI prints them.
type Fleet interface {
	// PrefillKnee is the prefill knee, with its span over V_P and f.
	PrefillKnee() whatif.Result
	// DecodeKnee is decode's knee, banded.
	DecodeKnee() whatif.Result
	// DecodeHold is decode's knee as the fleet's limit holds it: the
	// reading (whatif.KneeEdge) the limits are priced on, at the rate a
	// fleet of decode's variant was measured to serve, scaled to this
	// fleet's decode replicas. The plan's operating-point cap reads this
	// same value, so that the cap and the limit cannot disagree on it.
	DecodeHold() whatif.KneeReading
	// Onsets is the flow-control onsets, nil with flow control off.
	Onsets() whatif.Result
	// TTFTAt is the TTFT at rate, with its span: a curve's point.
	TTFTAt(rate float64) whatif.Result
	// TTFTPoint is the TTFT at rate as replicas-to-slo --rate prints it, and
	// what the CLI's assumed row adds of it (an assumed decode term that
	// decides it).
	TTFTPoint(rate float64) (whatif.Result, []string)
	// TPOTAt is decode's mean TPOT at rate, and its percentile (nil with the
	// mean asked), each banded, as replicas-to-slo --rate prints them.
	TPOTAt(rate float64) (mean, percentile whatif.Result)
	// Limits is slo-to-rate's rates at the targets: decode's at the TPOT
	// target, the prefill role's at the TTFT target, and the fleet's at
	// headroom and at headroom 1, each spanned. With no TPOT target, decode's
	// is nil, unless DecodeKnee is refused: then nothing bounds decode, and
	// decode's limit and the fleet's are that refusal.
	Limits(ttftSeconds, tpotSeconds, headroom float64) LimitSet
	// PlainLimits is Limits' decode, prefill and fleet rates at headroom with
	// no span over V_P and f, a fifth of the cost: the marginal steps' and a
	// bucket line's. A refused decode knee with no TPOT target is decode's
	// limit and the fleet's, as in Limits.
	PlainLimits(ttftSeconds, tpotSeconds, headroom float64) (decode, prefill, fleet whatif.Result)
	// TPOTRatio is R_q as resolved for the percentile asked: its value and
	// source, or its refusal; the zero Ratio with the mean asked.
	TPOTRatio() Ratio
	// Assumed is every assumed input of the fleet as read, in words, as the
	// CLI's assumed row names them.
	Assumed() []string
	// Class is the class the envelope judges the fleet's figures by
	// (whatif.FigureClass): its pods, accelerator, shape and flow control.
	Class() whatif.FigureClass
}

// TPOTRatioFleet is a Fleet whose TPOT percentile is its mean TPOT times a
// ratio R_q, and which can price it at a ratio an experimental model gives
// in place of its own (tpot_model_main.go): its percentile curve, its point
// and decode's limit at a percentile target alike.
type TPOTRatioFleet interface {
	Fleet
	// WithTPOTRatio is the fleet with its TPOT percentile priced at r.
	WithTPOTRatio(r ModelRatio) Fleet
}

// ModelRatio is R_q as an experimental model gives it: Value, the Flag on
// every figure priced with it, the Source the plan's ratio names, and the
// Assumed line the fleet adds.
type ModelRatio struct {
	Value float64
	Flag  whatif.Flag
	// More is the flags the ratio's figures carry beside Flag.
	More    []whatif.Flag
	Source  string
	Assumed string
}

// LimitSet is slo-to-rate's rates at one set of targets. Notes is what the
// CLI's assumed row adds of them.
type LimitSet struct {
	Decode, Prefill, Fleet, WithoutHeadroom whatif.Result
	Notes                                   []string
}

// InputError is a request the caller asked wrongly: the server answers it
// with 400 and its message.
type InputError struct{ Err error }

// Error is what the caller asked wrongly.
func (e InputError) Error() string {
	if e.Err == nil {
		return "invalid request"
	}
	return e.Err.Error()
}

// Unwrap is the error, for errors.Is and errors.As.
func (e InputError) Unwrap() error { return e.Err }

// InputErrorf is an InputError of a formatted message.
func InputErrorf(format string, args ...any) error {
	return InputError{Err: fmt.Errorf(format, args...)}
}

// IsInputError reports whether err is an InputError.
func IsInputError(err error) bool {
	var e InputError
	return errors.As(err, &e)
}
