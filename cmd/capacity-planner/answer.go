package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/shape"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource"
)

// The questions, as their commands name them.
const (
	replicasQuestion = "replicas-to-slo"
	rateQuestion     = "slo-to-rate"
)

// The output formats -o takes.
const (
	outputText = "text"
	outputJSON = "json"
)

// The planner's TTFT defaults that the SLO analyzer reads as replay switches,
// read from learnreplay.PlannerSwitches so that one list says what is on for
// the planner. Each flag overrides its own default for the figure it prices.
var (
	// plannerRouterWaitInPrefill is --router-wait-in-prefill's default:
	// slo.SwitchTTFTRouterWaitInPrefill in PlannerSwitches
	// (whatif.DefaultRouterWaitInPrefill).
	plannerRouterWaitInPrefill = learnreplay.PlannerSwitches()[learnreplay.PackageSLO][slo.SwitchTTFTRouterWaitInPrefill]
	// plannerImbalanceAcrossCounts is --imbalance-across-counts' default:
	// slo.SwitchTTFTImbalanceAcrossCounts in PlannerSwitches
	// (whatif.DefaultPlannerImbalanceAcrossCounts).
	plannerImbalanceAcrossCounts = learnreplay.PlannerSwitches()[learnreplay.PackageSLO][slo.SwitchTTFTImbalanceAcrossCounts]
	// plannerLatencyEstimates puts an estimate beside every TTFT and TPOT
	// figure serve's plans and every backtest price
	// (whatifapi.Config.Estimates, BacktestRequest.Estimates):
	// slo.SwitchLatencyEstimates in PlannerSwitches.
	plannerLatencyEstimates = learnreplay.PlannerSwitches()[learnreplay.PackageSLO][slo.SwitchLatencyEstimates]
)

// answerFlags are the flags both questions take: where to read the fleet,
// and what to assume about it.
type answerFlags struct {
	recording, cycle, model, variant, output string
	// noSelfCheck is --no-self-check; serveSelfCheck the server's request
	// to self-check (selfCheckOn). folds is the states read at the folds'
	// cuts, and checked the self-check the answer prints with it.
	noSelfCheck, serveSelfCheck bool
	// replayFleet says the request is serve --replay's own
	// (whatifapi.InPlayback): a refusal that asks for the fleet names
	// --replay-model, --replay-decode-variant and --replay-prefill-variant.
	replayFleet bool
	folds       map[int]*learnreplay.State
	checked     *whatifapi.SelfCheck
	// snapshotPick, when set, picks the earlier cycles the replay also
	// reads the state at, into snapshots, in place of the folds'
	// (servedSources.ResolveCycles).
	snapshotPick func(cycle int) []int
	snapshots    map[int]*learnreplay.State
	// withLatency asks readState to keep each cycle's series and measured
	// latency, in series and latency (at-replicas withholds an over the
	// router measured missing, as POST /v1/report does).
	withLatency bool
	series      []whatifapi.SeriesSample
	latency     []whatifapi.LatencySample
	// readSeries, when set, has stateOf read the recording in two passes:
	// the check, which counts the model's cycles too, and the replay, which
	// collects the series readSeries names in its own pass, every line
	// decoded once (learnreplay.StatesRead), into seriesSet. The server sets
	// it; the CLI reads a pass per reader.
	readSeries *learnreplay.SeriesWant
	seriesSet  *learnreplay.SeriesSet
	// cachedCost is phi as fitted on the source (fitCachedCosts), nil where
	// none was; cachedPhi is the phi priced, and cachedPhiSet says it was
	// stated by the fit's own pass (whatifapi.Knobs.CachedTokenCost), not
	// fitted.
	cachedCost   *whatifapi.CachedTokenCost
	cachedPhi    float64
	cachedPhiSet bool
	// regularOnly refuses a --recording that is no regular file rather than
	// read it whole: the server's (openRecording).
	regularOnly bool
	// hint, when hintSet, is the words a refusal names a calm cycle in, set
	// by a caller that prices for another source (the server, the report);
	// else they follow the CLI's own source (hintSource).
	hint                      hintSource
	hintSet                   bool
	decode                    int
	batchCap                  int64
	inputTokens, outputTokens float64
	headroom, tpotRatio       float64
	seed                      uint64
	// assumeITLB is --assume-itl-b: the decode line's intercept B, a
	// duration or "floor", where the recording measured none (itl_b.go).
	assumeITLB string
	// ttft, ttftPercentile, assumeVP, assumePromptCV, arrivalCV2, prefill and
	// prefillVariant are the TTFT half's flags (ttft.go); inputBucket only
	// refuses per-bucket answers.
	ttft, ttftPercentile, prefillVariant, inputBucket string
	// e2e is --e2e, the end-to-end target of the requests sent with no
	// stream, and e2eTarget it parsed (checkTTFT), or set by the server.
	e2e       string
	e2eTarget whatif.E2ETarget
	// e2eSizing is --e2e-sizing (whatif.TTFTFleet.E2ESizing).
	e2eSizing                            bool
	assumeVP, assumePromptCV, arrivalCV2 float64
	// statedPromptMaxRatio is the bound of the histogram a stated cv was
	// read from (whatifapi.Knobs.PromptMaxRatio): a backtest's step. No
	// flag sets it; 0 is none.
	statedPromptMaxRatio float64
	// stepOutputDispersion is a backtest step's own output spread
	// (whatifapi.Knobs.OutputDispersion), priced in place of the fit's on
	// saturation.SwitchBacktestStepOutputDispersion. No flag sets it; 0 is
	// none.
	stepOutputDispersion float64
	assumeRouterHop      time.Duration
	prefill              int
	set                  map[string]bool
	// inputTokensRead says inputTokens was read from the source's cycles (a
	// day plan's bucket, a backtest's step), not stated
	// (whatifapi.Knobs.PromptTokensRead).
	inputTokensRead bool
	// inputTokensWords names where inputTokens came from in the assumed
	// words; empty is the flag, assumeInputTokensWords.
	inputTokensWords string
	// prefixHit is a stated prefix-cache hit rate, nil the measured one (a
	// report shape, at-replicas --shape).
	prefixHit *float64
	// prefixHitRead says prefixHit was read from the source (the load
	// cycles, --shape load), not stated (whatifapi.Knobs.PrefixHitRead).
	prefixHitRead bool
	// prefillComputed is the prompt a backtest step's prefill pods computed
	// a request (whatifapi.Knobs.PrefillComputedTokens), read beside the
	// whole prompt inputTokens; 0 none. No flag sets it; the prefill pods
	// are priced at it (stepComputedPrompt).
	prefillComputed float64
	// prefillComputedFrom names where prefillComputed was read where it is
	// not the step's own (whatifapi.Knobs.PrefillComputedFrom); empty is
	// the step's.
	prefillComputedFrom string
	// promptMissScale is a stated hit's move off a day plan bucket's own,
	// as a ratio of misses (whatifapi.Knobs.PromptMissScale): the prompt
	// netted from the read one is priced that many times as long
	// (prefillShape). 0 or 1 moves none; no flag sets it.
	promptMissScale float64
	// assumeA is --assume-a, a TTFT flag (ttft.go).
	assumeA time.Duration
	// assumeTransferBase is --assume-transfer-base, a TTFT flag (ttft.go,
	// transferPerToken): the KV transfer's fixed part per request; 0, the
	// default, prices none, as before.
	assumeTransferBase time.Duration
	// flowControl is --flow-control, a TTFT flag (ttft.go): the router's flow
	// control stated, on or off, in place of its inference from the queue series.
	flowControl string
	// priceRouterWait is --price-router-wait, a TTFT flag (ttft.go): opt-in,
	// off by default.
	priceRouterWait bool
	// routerWaitInPrefill is --router-wait-in-prefill, a TTFT flag (ttft.go):
	// on by default (plannerRouterWaitInPrefill), measured on router
	// v1.0.0 only; --price-router-wait turns it off unless it is set too
	// (routerWaitGivesWay).
	routerWaitInPrefill bool
	// psOnsets is --ps-onsets, chargeDecodeGate --charge-decode-gate and
	// prefillRunningCap --prefill-running-cap, TTFT flags (ttft.go): off by
	// default, as in the SLO analyzer.
	psOnsets, chargeDecodeGate bool
	prefillRunningCap          int
	// ttftSizesDecode is --ttft-sizes-decode, the TTFT target each role is
	// sized against (role_sizing.go): 0, the default, is off, as
	// slo.SwitchTTFTSizesDecode is in the SLO analyzer.
	ttftSizesDecode time.Duration
	// router is --router-config and its single-parameter flags
	// (router_config.go).
	router routerConfigFlags
	// engineTPOT says R_q was read from the engine's TPOT histogram
	// (tpotRatioFor).
	engineTPOT bool
	// imbalanceAcrossCounts is --imbalance-across-counts, a TTFT flag
	// (ttft.go): on by default (plannerImbalanceAcrossCounts),
	// where the SLO analyzer's is off.
	imbalanceAcrossCounts bool
	// loadAwareRouter is --load-aware-router, a TTFT flag (ttft.go): f
	// falls to 1 at the pooled prefill knee (whatif.Prefill.LoadAwareRouter);
	// off by default (whatif.DefaultPlannerLoadAwareRouter).
	loadAwareRouter bool
	// vpPlateau is --prefill-vp-plateau: the replay reads V_P from the
	// occupancy plateau (replayOptions); off by default.
	vpPlateau bool
	// hitAtCount is --prefill-hit-at-count: the replay turns
	// saturation.SwitchPrefillHitAtCount on (replayOptions); off by default.
	hitAtCount bool
	// extrap is the extrapolation coverage switches' flags
	// (extrap_coverage.go), applied where set (replayOptions).
	extrap extrapValues
	// vpServiceLine is --prefill-vp-service-line: the replay turns
	// saturation.SwitchPrefillVPServiceLine on (replayOptions); off by default.
	vpServiceLine bool
	// chunkedTailPS is --prefill-chunked-tail-ps: the replay turns
	// slo.SwitchTTFTChunkedTailPS on (replayOptions); off by default.
	chunkedTailPS bool
	// statedPromptBody is the prompt body a backtest step states
	// (whatifapi.Knobs.PromptBody); nil is none.
	statedPromptBody *whatif.PromptBody
	// queueTail is --prefill-queue-tail: the replay turns
	// slo.SwitchTTFTPrefillQueueTail on (replayOptions); off by default.
	queueTail bool
	// prefillV3 is --prefill-v3 (prefill_v3.go).
	prefillV3 bool
	// statedPromptSizes is the prompt sizes a backtest step states
	// (whatifapi.Knobs.PromptSizes); nil is none.
	statedPromptSizes *whatif.PromptSizes
	// fLoadCurve is --prefill-f-load-curve: the replay turns
	// saturation.SwitchPrefillFLoadCurve on (replayOptions), and f is priced
	// against the load (f_load_curve.go); off by default.
	fLoadCurve bool
	// decodeLoopGain is --decode-loop-gain: every decode TPOT carries its
	// loop gain, and one that amplifies its line's slope is flagged
	// (decode_loop_gain.go); off by default.
	decodeLoopGain bool
	// tpotAnalyticTail is --tpot-analytic-tail (tpot_analytic_tail.go).
	tpotAnalyticTail bool
	// saturationEvents is --saturation-events: the decode answer carries
	// the recording's saturation events by resource (saturation_events.go);
	// off by default.
	saturationEvents bool
	// experimentalTTFT is --experimental-ttft: the replay turns the TTFT
	// model's off-by-default switches on (replayOptions); off by default.
	experimentalTTFT bool
	// rankMixtureTTFT is --experimental-ttft=v2: at-replicas prices its
	// tables' TTFT with the experimental rank-mixture model, fitted on the
	// recording (experimental_ttft_v2.go); refused elsewhere.
	// rankMixtureNLLine is its =v2nl-line: the variant
	// (whatif.QueueRankMixtureNLLine) in place of v2, rankMixtureTTFT set
	// too.
	rankMixtureTTFT, rankMixtureNLLine bool
	// rankMixtureAgg is its =v2agg: the aggregated model
	// (whatif.QueueRankMixtureAgg), rankMixtureTTFT set too.
	rankMixtureAgg bool
	// ttftFallback is the TTFT model fitted where the one the class table
	// chose abstains (whatif.ClassModels.TTFTFallback), "" none.
	ttftFallback string
	// rankMixtureStratified is --rank-mixture-stratified, read with
	// rankMixtureTTFT (whatifapi.ApplyTTFTModel): nil is the default
	// (whatif.DefaultRankMixtureStratified).
	rankMixtureStratified *bool
	// rankMixtureFit is the variant's modes and the shortest fit window
	// (rank_mixture_fit.go), read with rankMixtureTTFT.
	rankMixtureFit rankMixtureFit
	// tpotFit is --tpot-dist-min-fit-steps (rank_mixture_fit.go), read
	// with tpotDistribution.
	tpotFit tpotDistFit
	// experimentalTPOT is --experimental-tpot (=v2): at-replicas prices its
	// tables' TPOT p90 and p95 with the experimental per-request TPOT
	// distribution, fitted on the recording (experimental_tpot.go); refused
	// elsewhere. tpotDistribution is it read, and tpotModel the distribution
	// it names (experimentalTPOTOf).
	experimentalTPOT string
	tpotDistribution bool
	tpotModel        string
	// fixedImbalance, above zero, is f at every prefill count above one,
	// assumed: the report's sensitivity to f (fSensitivity). No flag sets
	// it.
	fixedImbalance float64
	// window is the --prometheus mode's flags, capture's own, and its
	// namespace the --namespace both modes take; captured is the window
	// read, once it is. question names the command, and warn is where a
	// capture's warnings go (stderr).
	window   captureFlags
	captured *capturedWindow
	question string
	warn     io.Writer
	// held, set by serve, is what the server read of the window's
	// Prometheus and namespace: the capture asks only for what it does not
	// hold (heldWindow), at most cap(rangeSlots) range queries at once,
	// and read is how it read it. Nil reads the whole window. With
	// heldReadOnly the read neither prunes what is held nor writes it to
	// disk: a read of part of the window (the controller's replay over the
	// window shown) leaves the inputs' span as it is.
	held         *heldWindow
	rangeSlots   chan struct{}
	read         *readStats
	heldReadOnly bool
	// chartFrom, set by serve on a live window, is where the window the
	// page shows begins: the capture reads from the window's anchor, which
	// may be earlier (serve_learned.go), and the inputs' series are those
	// from chartFrom on. checkSpan is the series the folds are scored on,
	// and learned what the response says of the learned state.
	chartFrom time.Time
	checkSpan *learnreplay.SeriesSet
	checkKey  string
	learned   *whatifapi.LearnedInfo
}

// capturedWindow is what the output says of the window a --prometheus
// answer was captured from: no client, no credentials.
type capturedWindow struct {
	from, to         time.Time
	step             time.Duration
	kubeStateMetrics bool
}

func (f *answerFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.recording, "recording", "", "a learner recording (.jsonl or .jsonl.gz) to answer from; this or --prometheus is required")
	fs.BoolVar(&f.noSelfCheck, "no-self-check", false, "do not check the planner on the recording beside the answer")
	fs.StringVar(&f.cycle, "cycle", "last", "the model's cycle to answer at: a number from 1, or last")
	fs.StringVar(&f.model, "model", "", "the model to answer for; empty takes the recording's only model")
	fs.StringVar(&f.window.namespace, "namespace", "", "the model's namespace; empty matches any (with --prometheus, the namespace to capture: required)")
	fs.StringVar(&f.window.modelConfig, modelConfigFlag, "", modelConfigUsage)
	fs.StringVar(&f.variant, "variant", "", "price this decode variant only; empty prices every decode variant")
	fs.IntVar(&f.decode, "decode", 0, "decode replicas to price; 0 takes the recorded count")
	fs.Int64Var(&f.batchCap, "batch-cap", 0, "batch cap per engine rank; 0 takes the one the analyzer priced at "+
		"(with --prometheus, the engine's batch cap the window is captured with, as capture --batch-cap)")
	fs.Float64Var(&f.inputTokens, "assume-input-tokens", 0, "mean prompt length to price at, in place of the recorded one (flagged)")
	fs.Float64Var(&f.outputTokens, "assume-output-tokens", 0, "mean output length to price at, in place of the recorded one (flagged)")
	fs.Float64Var(&f.headroom, "headroom", 0, "the operating point as a fraction of the knee; default the policy's scaleUpThreshold")
	fs.Float64Var(&f.tpotRatio, "assume-tpot-ratio", 0, "R_q, a TPOT percentile over its mean, assumed rather than learned (flagged)")
	fs.StringVar(&f.assumeITLB, "assume-itl-b", "", "the decode line's intercept B (12ms), or floor for B from the floor read below the band, "+
		"where the recording measured none (PinnedDefaultB); the slope is refitted through it (flagged AssumedITLB)")
	fs.Uint64Var(&f.seed, "seed", whatif.DefaultResampling().Seed, "the seed of the bands' bootstrap")
	fs.StringVar(&f.output, "o", outputText, "output: text or json")
	fs.StringVar(&f.output, "output", outputText, "output: text or json (the same as -o)")
	fs.StringVar(&f.ttft, "ttft", "", "the TTFT target of slo-to-rate, end to end: a mean (200ms) or a percentile (200ms@p95)")
	fs.StringVar(&f.ttftPercentile, "ttft-percentile", "", "the TTFT percentile, in percent (90); on replicas-to-slo, default the policy's, else 90")
	fs.StringVar(&f.e2e, "e2e", "", "the end-to-end target of the requests sent with no stream, a mean (20s) or a percentile (20s@p90): "+
		"they are not in the TTFT; judged and reported, and sized on only with --e2e-sizing; read with the TTFT priced")
	fs.BoolVar(&f.e2eSizing, "e2e-sizing", whatif.DefaultE2ESizing, "experimental, not scored: let --e2e hold the TTFT rate down "+
		"(bound non-streamed end-to-end); off, the end-to-end target is judged and reported only")
	fs.Float64Var(&f.assumeVP, "assume-vp", 0, "V_P, a prefill pod's prompt tokens per second, in place of the learned one (flagged)")
	fs.Float64Var(&f.assumePromptCV, "assume-prompt-cv", 0, "the prompt's coefficient of variation, 0 to 3, in place of the measured one or the default 2 (flagged)")
	fs.StringVar(&f.flowControl, "flow-control", "", "the router's flow control, on or off, in place of its inference from the queue series (flagged as stated)")
	fs.Float64Var(&f.arrivalCV2, "arrival-cv2", 0, "Ca^2, the arrivals' squared coefficient of variation at the prefill queue, in place of Poisson's 1 (flagged)")
	fs.DurationVar(&f.assumeRouterHop, "assume-router-hop", 0, "the hop between the router and the engines (8ms), in place of the learned or default one (flagged)")
	fs.IntVar(&f.prefill, "prefill", 0, "prefill replicas to price; 0 takes the recorded count")
	fs.StringVar(&f.prefillVariant, "prefill-variant", "", "the prefill variant to price, when the model has several")
	fs.DurationVar(&f.assumeA, "assume-a", 0, "a, the fixed latency one request pays on a prefill pod (11ms), in place of the learned one (flagged)")
	fs.DurationVar(&f.assumeTransferBase, "assume-transfer-base", 0, "replicas-to-slo and slo-to-rate only: the fixed part of the KV transfer per request, e.g. 20ms; the rest of the measured transfer scales with the tokens moved. Held at the measured transfer; ignored with none. Default 0: all of it scales (named on the assumed line)")
	fs.BoolVar(&f.priceRouterWait, "price-router-wait", whatif.DefaultPriceRouterWait, "opt-in, validated at one staircase step: price the flow-control gate past the prefill onset, its wait at the router and behind the burst it releases to one prefill pod (FlowControlWaitPriced), for router v0.11.0; set, it turns the default --router-wait-in-prefill off")
	fs.BoolVar(&f.routerWaitInPrefill, "router-wait-in-prefill", plannerRouterWaitInPrefill, "on by default, measured on router v1.0.0 only: take the router's wait past the prefill onset, up to 0.9 of the prefill knee, as inside the processor-sharing prefill price, so the figure stands (FlowControlWaitPriced) and a rate answer may pass the onset; on router v0.11.0 it reads short where the gate collapses, so set =false there (off, the wait is flagged AboveFlowControlOnset, a miss); --price-router-wait turns it off")
	fs.BoolVar(&f.psOnsets, "ps-onsets", whatif.DefaultPSOnsets, "experimental, unvalidated: place the prefill flow-control onset on the processor-sharing model, the prompts past --prefill-running-cap counted as waiting")
	fs.IntVar(&f.prefillRunningCap, "prefill-running-cap", 0, "with --ps-onsets, the most prompts a prefill pod computes at once (about max_num_batched_tokens over the prompt); 0 (unknown, the default) takes the lower of processor sharing at 1 and first come")
	fs.BoolVar(&f.chargeDecodeGate, "charge-decode-gate", whatif.DefaultChargeDecodeGate, "experimental, unvalidated, slo-to-rate only: charge the time the decode flow-control gate is closed below its onset to the rate answer")
	fs.DurationVar(&f.ttftSizesDecode, "ttft-sizes-decode", 0, "experimental, unvalidated, replicas-to-slo only: at the operating rate, size each role from its own side of this TTFT target (at the TTFT percentile), the split where the GPUs cost least, and say which role binds and any rebalance with its reason; decode is held at its recorded count at least, its TPOT row beside; 0 (the default) is off")
	f.router.register(fs)
	fs.StringVar(&f.inputBucket, "input-bucket", "", "not supported: per-bucket answers are the planner's M1")
	fs.BoolVar(&f.loadAwareRouter, "load-aware-router", whatif.DefaultPlannerLoadAwareRouter, "state that the router scores each pod's queue (llm-d's EPP queue scorer): f is held to the load it was learned at, then falls to 1 at full load, so the prefill knee is the pooled one less the margin and f prices only the latency below it; off by default, because no recording says what the router scores")
	fs.BoolVar(&f.vpPlateau, vpPlateauFlag, false, vpPlateauUsage)
	fs.BoolVar(&f.hitAtCount, hitAtCountFlag, false, hitAtCountUsage)
	f.extrap = extrapValues{}
	f.extrap.register(fs)
	fs.BoolVar(&f.vpServiceLine, vpServiceLineFlag, false, vpServiceLineUsage)
	fs.BoolVar(&f.chunkedTailPS, chunkedTailPSFlag, false, chunkedTailPSUsage)
	fs.BoolVar(&f.queueTail, queueTailFlag, false, queueTailUsage)
	fs.BoolVar(&f.prefillV3, prefillV3Flag, false, prefillV3Usage)
	fs.BoolVar(&f.fLoadCurve, fLoadCurveFlag, false, fLoadCurveUsage)
	fs.BoolVar(&f.decodeLoopGain, decodeLoopGainFlag, false, decodeLoopGainUsage)
	fs.BoolVar(&f.tpotAnalyticTail, tpotAnalyticTailFlag, plannerTPOTAnalyticTail, tpotAnalyticTailUsage)
	fs.BoolVar(&f.saturationEvents, saturationEventsFlag, false, saturationEventsUsage)
	fs.Var(experimentalTTFTValue{switches: &f.experimentalTTFT, v2: &f.rankMixtureTTFT, nlLine: &f.rankMixtureNLLine, agg: &f.rankMixtureAgg}, experimentalTTFTFlag,
		experimentalTTFTUsage+". On at-replicas, =v2 instead prices the tables' TTFT with the experimental rank-mixture model, fitted on "+
			"the --recording, and "+experimentalTTFTNLLineUsage)
	fs.Var(optionalBool{&f.rankMixtureStratified, whatif.DefaultRankMixtureStratified}, rankMixtureStratifiedFlag, rankMixtureStratifiedUsage)
	f.rankMixtureFit.registerModes(fs)
	f.rankMixtureFit.registerWindow(fs)
	f.tpotFit.register(fs)
	fs.StringVar(&f.experimentalTPOT, experimentalTPOTFlag, "", "at-replicas only: =v2 prices the measured shape's (--shape measured) TPOT p90 and p95 with an "+
		"experimental per-request TPOT distribution fitted on the --recording, around the planner's own mean; every percentile it prices "+
		"is flagged TPOTDistribution and reads OUTSIDE VALIDATED REGION")
	fs.BoolVar(&f.imbalanceAcrossCounts, "imbalance-across-counts", plannerImbalanceAcrossCounts, fmt.Sprintf("at a prefill count P1 has not learned, price f off a curve fitted to the counts it learned; with none learned, and with =false, max(%g, f) (flagged AssumedImbalance either way)", whatif.ImbalanceFloor))
	f.window.registerWindow(fs)
	fs.Lookup("prometheus").Usage = "answer from a window of this Prometheus (base URL), captured and generated in memory, in place of --recording"
	fs.Lookup("from").Usage = "with --prometheus, the window's start: RFC 3339 or Unix seconds, to the millisecond (required)"
	fs.Lookup("to").Usage = "with --prometheus, the window's end: RFC 3339 or Unix seconds, to the millisecond (required)"
}

// check validates the flags both questions share once they are parsed.
func (f *answerFlags) check(fs *flag.FlagSet) error {
	f.set = map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { f.set[fl.Name] = true })
	routerWaitGivesWay(f.set, f.priceRouterWait, &f.routerWaitInPrefill)
	if f.recording != "" && f.window.grafana != "" {
		return usagef("--recording and --grafana both name where to answer from; give one")
	}
	if err := f.window.resolveGrafana(context.Background(), f.warn); err != nil {
		return err
	}
	if err := f.checkSource(); err != nil {
		return err
	}
	if err := f.checkTTFT(); err != nil {
		return err
	}
	model, err := experimentalTPOTOf(f.experimentalTPOT)
	if err != nil {
		return err
	}
	f.tpotDistribution, f.tpotModel = model != "", model
	if err := f.rankMixtureFit.check(f.rankMixtureTTFT, f.rankMixtureNLLine); err != nil {
		return err
	}
	if err := f.tpotFit.check(f.tpotDistribution); err != nil {
		return err
	}
	switch {
	case f.tpotDistribution && f.question != reportQuestion:
		return usagef("--%s=%s is backtest's, day-plan's, serve's and at-replicas'", experimentalTPOTFlag, experimentalTPOTV2)
	case f.tpotDistribution && f.recording == "":
		return usagef("--%s=%s fits the model on a --recording", experimentalTPOTFlag, experimentalTPOTV2)
	case f.rankMixtureTTFT && f.question != reportQuestion:
		return usagef("--%s=%s is backtest's, day-plan's, predict's, serve's and at-replicas'", experimentalTTFTFlag, f.rankMixtureValue())
	case f.rankMixtureTTFT && f.recording == "":
		return usagef("--%s=%s fits the model on a --recording", experimentalTTFTFlag, f.rankMixtureValue())
	case f.output != outputText && f.output != outputJSON:
		return usagef("-o %q, want text or json", f.output)
	case f.decode < 0:
		return usagef("--decode %d, want 0 (the recorded count) or more", f.decode)
	case f.batchCap < 0:
		return usagef("--batch-cap %d, want 0 (the priced cap) or more", f.batchCap)
	case f.set["assume-input-tokens"] && !(f.inputTokens >= 0 && finite(f.inputTokens)):
		return usagef("--assume-input-tokens %g, want a finite length of at least 0", f.inputTokens)
	case f.set["assume-output-tokens"] && !(f.outputTokens > 0 && finite(f.outputTokens)):
		return usagef("--assume-output-tokens %g, want a finite length above 0", f.outputTokens)
	}
	if f.set["assume-itl-b"] {
		if _, _, err := parseAssumeITLB(f.assumeITLB); err != nil {
			return err
		}
	}
	if _, err := f.cycleNumber(); err != nil {
		return err
	}
	return nil
}

// checkSource checks where the answer is read from: a recording, or a
// window of Prometheus (--prometheus), never both. The window's flags are
// capture's and are refused without --prometheus. It changes no flag.
func (f *answerFlags) checkSource() error {
	switch {
	case f.recording != "" && f.prometheus():
		return usagef("--recording and --prometheus both name where to answer from; give one")
	case f.recording == "" && !f.prometheus():
		return usagef("--recording or --prometheus is required")
	case f.prometheus():
		return nil
	}
	for _, name := range windowFlags() {
		if f.set[name] {
			return usagef("--%s is for --prometheus, and the answer is read from --recording", name)
		}
	}
	return nil
}

// pricedBatchCap is the batch cap per rank --batch-cap asks to price at, 0
// for the one the analyzer priced at. With --prometheus it is always 0:
// --batch-cap is then the engine's batch cap the window is captured with,
// as capture's is (windowOptions), and the engine prices at it, so the
// answer is the one capture, generate and --recording give, flag for flag.
// A stated cap is taken as given: it is not held to the step budget
// (saturation.SwitchPlannerCapAtStepBudget holds the analyzer's).
func (f *answerFlags) pricedBatchCap() int64 {
	if f.prometheus() {
		return 0
	}
	return f.batchCap
}

// windowOptions is the capture the --prometheus flags ask for, as capture
// builds it from the same flags: --batch-cap is the engine's batch cap.
func (f *answerFlags) windowOptions() (whatifsource.Options, error) {
	w := f.window
	w.batchCap = int(f.batchCap)
	return w.options(f.question, f.warn)
}

func finite(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }

// cycleNumber is --cycle as a StateQuery's Cycle: 0 for last.
func (f *answerFlags) cycleNumber() (int, error) {
	if f.cycle == "last" {
		return 0, nil
	}
	n, err := strconv.Atoi(f.cycle)
	if err != nil || n < 1 {
		return 0, usagef("--cycle %q, want a cycle number from 1, or last", f.cycle)
	}
	return n, nil
}

// engineRowsFix is what an operator does about a recording whose engine rows
// do not stand for the fleet (whatifapi.EngineRowsShort): the troubleshooting
// guide's row says the same.
const engineRowsFix = "scrape every rank's engine metrics and record again (capacity-planner troubleshooting guide)"

// readState replays the recording to the cycle asked for: the --recording
// file, or with --prometheus the window captured and generated in memory
// (windowRecording). A file that cannot be read or is no recording, and a
// model or a cycle the recording does not hold, and a recording whose engine
// rows do not stand for the fleet (whatifapi.EngineRowsShort), are input
// errors; a recording that fails inside the analyzers, or a replay
// cancelled, is an internal one.
func (f *answerFlags) readState(ctx context.Context) (*learnreplay.State, error) {
	name, src, err := f.recordingSource(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = src.Close() }()
	st, err := f.stateOf(ctx, name, src)
	if err != nil {
		return nil, err
	}
	// The variants asked; an empty name counts every variant of the role,
	// rows and replicas alike, where the server counts the variant it
	// resolved. Both compare a role's rows with its own replicas.
	sq, sv := learnreplay.StateQuery{Namespace: st.Namespace, ModelID: st.ModelID}, learnreplay.SeriesVariants{Prefill: f.prefillVariant, Decode: f.variant}
	var cycles []learnreplay.CycleSample
	var lat []learnreplay.CycleLatency
	if f.withLatency {
		cycles, lat, err = learnreplay.SeriesWithLatencyFrom(src.open, sq, sv)
	} else {
		cycles, err = learnreplay.SeriesFrom(src.open, sq, sv)
	}
	if cerr := src.unchanged(); cerr != nil {
		return nil, cerr
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	series := seriesSamplesOf(cycles)
	if f.withLatency {
		f.series, f.latency = series, latencySamplesOf(lat)
	}
	if why := whatifapi.EngineRowsShort(series); why != "" {
		// Every per-replica rate and knee would read low by the ranks the
		// rows leave out (issue llm-d-incubation/llm-d-scaling-manager#331).
		return nil, usagef("%s: %s; the planner reads a replica as its engine rows, so it answers nothing from this %s; %s", name, why, whatifapi.SourceNoun(f.sourceKind()), engineRowsFix)
	}
	f.checkRecording(ctx, st, src)
	return st, nil
}

// stateOf is readState on a recording already opened: src, and the name its
// errors call it by. It checks the recording first (recordingSource.check),
// which sums it, and that the file did not change under its passes
// (recordingSource.unchanged), before any error a changed file would cause:
// a file rewritten under the check pass itself reads short or mixed, and
// that is the change, not the bytes it left.
func (f *answerFlags) stateOf(ctx context.Context, name string, src *recordingSource) (*learnreplay.State, error) {
	cycle, _ := f.cycleNumber()
	q := learnreplay.StateQuery{Namespace: f.window.namespace, ModelID: f.model, Cycle: cycle}
	var ro learnreplay.ReadOptions
	if f.readSeries != nil {
		// The check reads every line: it counts the model's cycles as it
		// goes, and the replay is the only other pass.
		ro = learnreplay.ReadOptions{Models: learnreplay.NewModelCounter(q), Series: f.readSeries}
		src.observe = ro.Models.Observe
	}
	endCheck := whatifapi.StageOf(ctx, whatifapi.StageCheck)
	err := src.check(name, f.recording)
	endCheck()
	src.observe = nil
	if err != nil {
		if cerr := src.unchanged(); cerr != nil {
			return nil, cerr
		}
		return nil, err
	}
	// The check decoded the start line: the replay reads it from there.
	ro.Start = src.start
	endReplay := whatifapi.StageOf(ctx, whatifapi.StageReplay)
	st, err := f.readStates(ctx, src.open, q, ro)
	endReplay()
	if cerr := src.unchanged(); cerr != nil {
		return nil, cerr
	}
	var qe *learnreplay.QueryError
	switch {
	case errors.As(err, &qe) && qe.Models != nil && f.replayFleet:
		return nil, usagef("%s: %s", name, replayModelRefusal(qe.Models, f.model))
	case errors.As(err, &qe):
		return nil, usagef("%s: %v", name, err)
	case err != nil:
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if !f.prometheus() {
		// A --prometheus window carries the config in its capture already.
		m, err := f.answerModelConfig()
		if err != nil {
			return nil, err
		}
		applyModelConfig(st, m, f.warn)
		for _, early := range f.snapshots {
			applyModelConfig(early, m, nil)
		}
	}
	return st, nil
}

// recordingSource is the recording to answer from, and the name errors call
// it by: the --recording file, read in passes, or the window --prometheus
// names, captured and generated in memory. The caller closes it. With
// regularOnly (the server), a --recording that is no regular file is
// refused (openRecording).
func (f *answerFlags) recordingSource(ctx context.Context) (string, *recordingSource, error) {
	if f.prometheus() {
		data, err := f.windowRecording(ctx)
		if err != nil {
			return "", nil, err
		}
		return redactedURL(f.window.prometheus), memoryRecording(data), nil
	}
	src, err := openRecording(f.recording, f.regularOnly)
	if err != nil {
		return "", nil, usageError{err}
	}
	return f.recording, src, nil
}

// windowRecording is the recording `capacity-planner capture` and then `capacity-planner
// generate` would write for the window the flags name, made in memory
// along the same path: whatifsource.Capture writes the capture as capture
// writes its file, gzipped, and generateRecording plays it as generate
// does. The answer is therefore the one --recording gives on the files.
// Errors carry capture's and generate's prefixes and exit codes: 2 for
// the caller's input (a window too large without --force, a role map that
// attributes nothing), 1 for a failed query or a replay that fails inside
// the analyzers. An error names no secret the URL carries (redactedError).
func (f *answerFlags) windowRecording(ctx context.Context) ([]byte, error) {
	data, err := f.captureAndGenerate(ctx)
	return data, redactedError(err, f.window.prometheus)
}

// captureAndGenerate is windowRecording before its errors are redacted.
func (f *answerFlags) captureAndGenerate(ctx context.Context) ([]byte, error) {
	opts, err := f.windowOptions()
	if err != nil {
		return nil, err
	}
	f.captured = &capturedWindow{from: opts.From, to: opts.To, step: opts.Step, kubeStateMetrics: opts.KubeStateMetrics}
	start := time.Now()
	var key string
	if f.held != nil {
		// A window read before with the same options is the recording
		// generated then: a resolve read again for the models its class
		// picks, or a reload of a window that did not move, captures and
		// generates nothing.
		key = generatedKey(f.window.prometheus, opts)
		if rec := f.held.reusable(key); rec != nil {
			st := f.held.heldStats()
			st.took = time.Since(start)
			f.read = &st
			return rec, nil
		}
	}
	rec, err := f.captureAndGenerateFresh(ctx, opts)
	if err != nil {
		return nil, err
	}
	if f.held != nil {
		f.held.keepGenerated(key, rec)
		f.read.took = time.Since(start)
	}
	return rec, nil
}

// generatedKey names a capture of the window opts name from prom: every
// option but the client, which reads the same samples whichever it is.
// "" where the options do not marshal: nothing is reused.
func generatedKey(prom string, opts whatifsource.Options) string {
	opts.Prometheus = nil
	b, err := json.Marshal(struct {
		Prom    string
		Options whatifsource.Options
	}{prom, opts})
	if err != nil {
		return ""
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// captureAndGenerateFresh is captureAndGenerate's capture and generation,
// asking what the server does not hold of the window.
func (f *answerFlags) captureAndGenerateFresh(ctx context.Context, opts whatifsource.Options) ([]byte, error) {
	var reader *rangeReader
	if f.held != nil {
		f.held.load(f.window.prometheus, opts.Namespace, f.warn)
		reader = f.held.reader(opts.Prometheus, f.rangeSlots)
		endFetch := whatifapi.StageOf(ctx, whatifapi.StageFetch)
		reader.prefetch(ctx, opts.From, opts.To, opts.Step)
		endFetch()
		opts.Prometheus = reader
	}
	var capture bytes.Buffer
	endCapture := whatifapi.StageOf(ctx, whatifapi.StageCapture)
	_, err := whatifsource.Capture(ctx, opts, &capture)
	endCapture()
	if err != nil {
		return nil, captureError(err)
	}
	if reader != nil && f.heldReadOnly {
		st := reader.stats()
		f.read = &st
	} else if reader != nil {
		reader.keep(opts.From, opts.To)
		st := reader.stats()
		f.read = &st
		endSave := whatifapi.StageOf(ctx, whatifapi.StageSave)
		f.held.save(f.window.prometheus, opts.Namespace, f.warn)
		endSave()
	}
	raw, err := gunzipped(capture.Bytes())
	if err != nil {
		return nil, fmt.Errorf("capture: %w", err)
	}
	endGenerate := whatifapi.StageOf(ctx, whatifapi.StageGenerate)
	rep, err := generateRecording(ctx, raw)
	endGenerate()
	if err != nil {
		// generateRecording's usage error, if any, keeps its exit code.
		return nil, fmt.Errorf("generate: %w", err)
	}
	// What the capture could not see, as generate prints it, to stderr so
	// that -o json stays one object.
	start, err := startOf(rep.Recording)
	if err != nil {
		return nil, fmt.Errorf("generate: the generated recording: %w", err)
	}
	for _, c := range start.Caveats {
		fmt.Fprintf(f.warn, "capacity-planner: caveat: %s\n", c)
	}
	return rep.Recording, nil
}

// sourceLine is the first line of a human answer in --prometheus mode:
// what it was answered for, and from which window. Empty in recording
// mode, whose footer names the recording. The JSON carries the same in
// source.window, and its note stays the footer, as the files' does.
func (f *answerFlags) sourceLine(st *learnreplay.State) string {
	o := f.captured
	if o == nil {
		return selfCheckText(f.checked)
	}
	return fmt.Sprintf("answered for %s/%s from %s, %s to %s every %s (captured and generated in memory)\n",
		st.Namespace, st.ModelID, redactedURL(f.window.prometheus),
		o.from.Format(time.RFC3339), o.to.Format(time.RFC3339), o.step) + selfCheckText(f.checked)
}

// prometheus reports whether the flags ask to answer from Prometheus
// rather than from a recording.
func (f *answerFlags) prometheus() bool { return f.window.prometheus != "" }

// sourceKind is the kind of the source the flags read: a Prometheus window
// with --prometheus, else a recording.
func (f *answerFlags) sourceKind() string {
	if f.prometheus() {
		return whatifapi.SourcePrometheus
	}
	return whatifapi.SourceRecording
}

// hintSource is the words a calm cycle is named in: the caller's, when set,
// else the CLI's flag for the source it read.
func (f *answerFlags) hintSource() hintSource {
	switch {
	case f.hintSet:
		return f.hint
	case f.prometheus():
		return hintCLIPrometheus
	}
	return hintCLIRecording
}

// pricedVariant is one decode variant as a question prices it: the state
// read from the recording, the Decode built from it, and the flags every
// answer on it carries.
type pricedVariant struct {
	state learnreplay.VariantState
	// perRank is the batch cap per engine rank priced at: --batch-cap, or
	// the analyzer's.
	perRank int64
	cycle   int
	// cycles is how many cycles the recording holds: a cycle before the
	// last has later ones to answer at.
	cycles int
	decode whatif.Decode
	shape  shape.Shape
	// outputDispersion is the output spread D the shape was priced at as
	// read, 0 where none was (shape.Shape holds 1 there): the fit's, or a
	// backtest step's own (saturation.SwitchBacktestStepOutputDispersion).
	outputDispersion float64
	// check is the line against the recording's rows, the zero value with no
	// line.
	check whatif.LineCheck
	// assumedIL and assumedOL say which lengths the flags assumed.
	assumedIL, assumedOL bool
	// ilRead says the assumed prompt was read from the source, not stated
	// (answerFlags.inputTokensRead).
	ilRead bool
	// assumedHit says the prefix-hit rate was stated.
	assumedHit bool
	// hitRead says that hit was read from the source, not stated
	// (answerFlags.prefixHitRead).
	hitRead bool
	// kvSource says where the decode KV per request came from (residentKV).
	kvSource string
	// bandFloor is the ITL band floor the replay adapted to the fleet's fill
	// (learnreplay.State.ITLBandFloor), and bandPolicyFloor the policy's it
	// replaced; 0 where the policy's stood.
	bandFloor, bandPolicyFloor float64
	flags                      []whatif.Flag
	// notes are the engine configurations the decode model does not cover
	// (engineNotes), each also in flags.
	notes []engineNote
	lines whatif.LineResamples
	// bandClass is the fleet's class a TPOT's ITL band is calibrated by
	// (calibrateTPOT), read only with saturation.SwitchITLBandConformal on:
	// nil, no calibration, with it off.
	bandClass whatif.ModelClass
	// model is the model served, and stated the pricing flags set that put
	// every figure outside the envelope (statedOutside).
	model  string
	stated []string
	// itlB is what --assume-itl-b did to the line (assumeIntercept), and api
	// says the question came through the API, whose words a hint uses.
	itlB interceptAssumption
	api  bool
	// loopGain is --decode-loop-gain: each TPOT priced at a rate carries its
	// loop gain (withLoopGain).
	loopGain bool
	// analytic is --tpot-analytic-tail: a TPOT percentile priced on the
	// decode's analytic tail (analyticTail).
	analytic bool
	// fallback is the decode fallback line the variant is priced on
	// (applyFallbackLine), nil where it is priced on its own.
	fallback *itl.FallbackFit
	// fallbackHeld is the held line fallback is, where the window's
	// readings gave none and the last line they gave stands
	// (learnreplay.FallbackHold), nil otherwise.
	fallbackHeld *learnreplay.FallbackHold
	// always is slo.SwitchAlwaysAnswer, as the replay read it
	// (learnreplay.State.AlwaysAnswer): a figure the model refuses is
	// answered at its band's safe edge (always_answer.go).
	always bool
	// prior is the decode class prior the variant is priced on where even
	// the fallback line refused (applyFallbackLine), nil otherwise.
	prior *whatif.DecodePrior
	// priorAnchor is the readings' latest anchor the prior's line runs
	// through.
	priorAnchor itl.Observation
	// priorStacked says the prior stands in for a fallback line that
	// refused on readings stacked at one fill
	// (saturation.SwitchDecodeClassPriorStacked).
	priorStacked bool
	// priorReadings is how many usable readings the window held where they
	// were enough for the fallback line (itl.FallbackMinReadings) and it gave
	// none, or was off; 0 where they were too few.
	priorReadings int
	// priorFallbackOff says the fallback line was off
	// (saturation.SwitchDecodeFallbackLine) where priorReadings is set.
	priorFallbackOff bool
	// priorOnFloor says the prior's line runs through the floor read below
	// the band, the readings giving no anchor.
	priorOnFloor bool
	// priorOnTPOT says the window read no ITL at a fill at all, and the
	// prior's line runs through the floor of the per-request TPOT it
	// measured, put at fill 0 (measuredTPOTFloor); its band is widened by
	// the line's rise over the whole fill.
	priorOnTPOT bool
	// priorTPOTShort is how many cycles the TPOT the prior's line runs
	// through was read from where they were fewer than a floor needs
	// (itl.BelowBandMinReadings): the figure is then their largest, not
	// a floor. 0 where it is a floor.
	priorTPOTShort int
	// decodeBand is the band a figure on the fallback line or the prior
	// carries where it was chosen by class (whatif.Basis.DecodeBand), nil
	// for whatif.DecodeFallbackBand.
	decodeBand *whatif.FallbackBand
	// edgeBand is the band the measured-sequences ceiling is read past the
	// data by (whatif.Decode.Measured, edgeBandFor): the class's edge band,
	// the narrowest of the class prior's rate band, the class's fallback
	// band and the band of the line priced on. Set on the prior and the
	// fallback line, the latter with the band by class on or off.
	edgeBand *whatif.FallbackBand
}

// Where the decode KV per request came from (pricedVariant.residentKV), as
// the inputs carry it.
const (
	// kvMeasured is the KV a running request held on the recording's rows.
	kvMeasured = "measured"
	// kvMeasuredScaled is that reading scaled to the lengths asked.
	kvMeasuredScaled = "measured, scaled to the shape asked"
	// kvContext is no reading: the whole context, IL + D x OL/2.
	kvContext = "context, no resident reading"
	// kvDiscountFloor is a reading below the shape's prefix-hit discount,
	// priced at the discount.
	kvDiscountFloor = "measured below the prefix-hit discount, priced at it"
	// kvAboveContext marks a reading above shape.AboveContextFactor times the
	// whole context, priced as read: an engine's own KV beyond the context (an
	// indexer's keys, a draft model's KV) is real, but a reader should see it.
	kvAboveContext = ", above the context"
	// kvSGLangContext is an SGLang reading above the whole context, priced at
	// the context.
	kvSGLangContext = "measured above the context on SGLang, priced at the context"
)

// residentKV is the KV one running request holds on the decode side, as the
// decode line is priced at, and sets kvSource.
//
// A prefix-cache hit saves compute, but on the decode side the whole context
// is resident: a hit saves KV only where another running request holds the
// same blocks (saturation's prefix_cache_kv.go). So the shape's KVreq, IL x
// (1 - hit) + D x OL/2, is never the price. The price is the measured KV per
// running request (learnreplay.ResidentKV), which also counts what the engine
// holds beyond the context (an indexer's keys, a draft model's KV) and so is
// not capped at it. A shape the flags state scales the reading by the ratio
// of its context to the measured one's, keeping the measured overhead factor.
// With saturation.SwitchKVResidentOwnContext that factor is read from the
// rows the reading was taken on (learnreplay.ResidentKV.Overhead), not from
// the window's shape over every row. With no reading, the whole context, IL + D x OL/2. The reading is priced by
// shape.PriceResident, the rule the controller's analyzer shares
// (saturation.SwitchKVPerRequestAboveContext).
//
// A reading is held above the discount, as the controller's analyzer holds
// it (withResidentKV): below it is requests part way through their prefill,
// or a spread of output lengths D under-states, not more sharing than the hit
// rate allows, and pricing it would raise the knee.
//
// On SGLang a reading is held at the whole context: SGLang publishes the
// busiest rank's usage and running count against the pod's whole capacity
// (prefix_cache_kv.go), so on data-parallel attention it over-reads by about
// the rank count, and the knee would come out that many times low.
//
// Not gated by count as the analyzer's reading is: few requests read a prefix
// they truly share high, each carrying the whole of it, so a window of low
// concurrency on a shared prefix prices the knee low, at most by 1/(1 - hit).
// That errs towards more replicas; a reading above shape.AboveContextFactor
// times the context says so in its source.
func (pv *pricedVariant) residentKV() float64 {
	whole := pv.shape.Context()
	r, m := pv.state.Resident, pv.state.Shape
	// The reading is of the fit's traffic, so its context is at the fit's
	// spread, which a backtest step may price over with its own
	// (saturation.SwitchBacktestStepOutputDispersion).
	measured := shape.New(m.InputTokens, m.OutputTokens, 0).WithOutputDispersion(m.OutputDispersion).KVreq
	var kv float64
	switch {
	case !r.Read() || !(measured > 0):
		pv.kvSource = kvContext
		return whole
	case (pv.assumedIL || pv.assumedOL) && r.Overhead > 0:
		// The factor read from the rows the reading is
		// (saturation.SwitchKVResidentOwnContext): the window's shape is
		// every row's, and the reading the band's alone.
		pv.kvSource, kv = kvMeasuredScaled, r.Overhead*whole
	case pv.assumedIL || pv.assumedOL:
		pv.kvSource, kv = kvMeasuredScaled, r.PerRequest*whole/measured
	default:
		pv.kvSource, kv = kvMeasured, r.PerRequest
	}
	sglang := pv.state.Params != nil && pv.state.Params.Engine == inferenceengine.EngineSGLang
	kv, how := pv.shape.PriceResident(kv, sglang)
	switch how {
	case shape.ResidentAtDiscount:
		pv.kvSource = kvDiscountFloor
	case shape.ResidentHeldAtContext:
		pv.kvSource = kvSGLangContext
	case shape.ResidentAboveContext:
		pv.kvSource += kvAboveContext
	}
	return kv
}

// readingsKV is the KV a request held in the window's own readings, as
// residentKV prices it at the window's shape with nothing assumed: the floors
// by count were read on it (whatif.BelowBand.KVPerRequest). 0 where the flags
// assume no part of the shape, for the figure is then priced at the
// readings' own.
func (pv pricedVariant) readingsKV() float64 {
	if !pv.assumed() {
		return 0
	}
	m := pv.state.Shape
	w := pv
	w.assumedIL, w.assumedOL, w.assumedHit = false, false, false
	w.shape = shape.New(m.InputTokens, m.OutputTokens, m.PrefixHitRate).WithOutputDispersion(m.OutputDispersion)
	return w.residentKV()
}

// assumed reports a shape the flags assumed, in part or whole.
func (pv pricedVariant) assumed() bool { return pv.assumedIL || pv.assumedOL || pv.assumedHit }

// noRoleHint is what to add to "the model has N decode variants" when every
// one of them reads as both roles (an empty role reads as both), which is what
// a capture gives a P/D fleet when it could not tell the roles apart. Naming
// one would then price a prefill variant as decode; the fix is the role map.
func noRoleHint(variants []pricedVariant) string {
	for _, pv := range variants {
		if domain.CanonicalRole(pv.state.Role) != domain.RoleBoth {
			return ""
		}
	}
	return fmt.Sprintf("; all %d were recorded as serving both roles. For a P/D fleet, record again with each Pod's role "+
		"(capture --role-of, or a role label such as llm-d.ai/role)", len(variants))
}

// residenceUnread is a P/D decode figure priced, on
// saturation.SwitchDecodeResidencePull, without the KV pull in its residence:
// the decode engine read no finite TTFT, read it with requests waiting on
// decode capacity, whose wait holds no KV, or read it in a window whose
// decode backlog is unread (always, on an engine without
// num_requests_waiting_by_reason).
const residenceUnread whatif.Flag = "ResidenceUnread"

// decodeVariants is the variants a question prices: every variant that is not
// prefill (decode, and aggregated, whose line prices decode too), or the one
// --variant names.
func (f *answerFlags) decodeVariants(st *learnreplay.State) ([]pricedVariant, error) {
	lo, hi := st.Policy.ITLBand()
	band := whatif.FillBand{Lo: lo, Hi: hi}
	var out []pricedVariant
	for _, vs := range st.Variants {
		if domain.CanonicalRole(vs.Role) == domain.RolePrefill {
			continue
		}
		if f.variant != "" && vs.Variant != f.variant {
			continue
		}
		pv := pricedVariant{state: vs, cycle: st.Cycle, cycles: st.Cycles, model: st.ModelID, stated: f.statedOutside(st.RouterGate),
			api: f.hintSource() == hintAPIRecording || f.hintSource() == hintAPIPrometheus, always: st.AlwaysAnswer}
		f.assumeIntercept(&pv)
		if st.DecodeFallbackLine || st.DecodeClassPrior {
			pv.applyFallbackLine(st.DecodeFallbackLine, st.DecodeFallbackBandByClass, st.DecodeClassPrior, st.DecodeClassPriorStacked, measuredTPOT(st))
		}
		vs = pv.state
		il, ol := vs.Shape.InputTokens, vs.Shape.OutputTokens
		if f.set["assume-input-tokens"] {
			il, pv.assumedIL, pv.ilRead = f.inputTokens, true, f.inputTokensRead
		}
		if f.set["assume-output-tokens"] {
			ol, pv.assumedOL = f.outputTokens, true
		}
		// A spread is a figure of the traffic the histogram counted, whatever
		// length is asked: as the prompt's cv (prefillShape).
		hit := vs.Shape.PrefixHitRate
		if f.prefixHit != nil {
			hit, pv.assumedHit, pv.hitRead = *f.prefixHit, true, f.prefixHitRead
		}
		d := vs.Shape.OutputDispersion
		if st.StepOutputDispersion && f.stepOutputDispersion >= 1 {
			// A backtest step's own spread, as its lengths are its own
			// (saturation.SwitchBacktestStepOutputDispersion): the fit's
			// last minutes may have carried other traffic.
			d = f.stepOutputDispersion
		}
		pv.shape, pv.outputDispersion = shape.New(il, ol, hit).WithOutputDispersion(d), d
		replicas := vs.Replicas
		if f.decode > 0 {
			replicas = f.decode
		}
		pv.perRank = vs.BatchCap
		if c := f.pricedBatchCap(); c > 0 {
			pv.perRank = c
		}
		perRank := pv.perRank
		pv.decode = whatif.Decode{
			Line: pv.stepShareLine(), Band: band, CapacityTokens: busiestRankCapacity(vs), SaturatedKV: busiestRankSaturatedKV(vs),
			Resources:    vs.Resources,
			KVPerRequest: pv.residentKV(), OutputTokens: pv.shape.AvgOutputTokens,
			ReplicaCap: perRank * int64(max(vs.Ranks, 1)), Replicas: replicas, Tier: vs.Tier,
			// A typed B is a guess: the line is not read below the band from
			// it. A B from the floor puts the line through the floor itself.
			BelowBand: whatif.BelowBand{Read: !pv.itlB.Applied || pv.itlB.Source == itlBFromFloor, LeastITL: vs.BelowBandITL,
				LeastSequences: vs.BelowBandLeastSequences, MostSequences: vs.BelowBandMostSequences, ByCount: vs.BelowBandByCount,
				KVPerRequest: pv.readingsKV(), Replicas: vs.Replicas},
			AssumedB: pv.itlB.Applied,
			// The line's own error on its window's readings: a TPOT target
			// within it of the floor is refused (TargetNearFloor), as the
			// controller refuses it on the same reading.
			FloorError: itl.LineError(vs.Readings.All, vs.Line),
			// The eps the analyzer pools over a seed's windows (C38).
			SingleStepShare: vs.StepShare, StepEngines: vs.StepEngines,
		}
		pv.decode.Context = pv.contextFit()
		if st.DecodeResidencePull && domain.CanonicalRole(vs.Role) == domain.RoleDecode && slices.ContainsFunc(st.Variants, func(v learnreplay.VariantState) bool {
			return domain.CanonicalRole(v.Role) == domain.RolePrefill
		}) {
			// A P/D decode holds the KV from the pull: the decode engine's
			// TTFT at the prompt priced (saturation.SwitchDecodeResidencePull).
			// One read with requests waiting on decode capacity is a queue,
			// and a waiting request holds no KV; a window whose decode rows
			// did not say why they waited (BacklogUnread) may be one. Neither
			// is priced, nor is an unread or non-finite TTFT, and the
			// figures say so (residenceUnread). An aggregated variant
			// prefills its own prompt and holds no pull.
			if et := vs.DecodeTTFT.EngineTTFT; et.Waiting == 0 && !vs.DecodeTTFT.BacklogUnread &&
				whatif.Finite(et.At(pv.shape.ILeff)) && et.At(pv.shape.ILeff) > 0 {
				pv.decode.HeldBefore = et.At(pv.shape.ILeff)
			} else {
				pv.flags = append(pv.flags, residenceUnread)
			}
		}
		if st.DecodeBurstFill && f.set["arrival-cv2"] && f.arrivalCV2 > 1 {
			// Clustered arrivals put more sequences beside a request than
			// the time average (saturation.SwitchDecodeBurstFill): its
			// TPOT is read at that fill, from the Ca^2 stated, and says so.
			// The decode admission chain stays Poisson (DecodeAdmission):
			// its wait probability is not raised with the fill.
			pv.decode.ArrivalCV2 = f.arrivalCV2
			pv.flags = append(pv.flags, assumedArrivalCV2)
		}
		if pv.applySequenceAxis(st) {
			vs = pv.state
		} else if top, ok := pv.observedFillMax(); ok {
			// The line is not read past the fill its readings reached
			// (whatif.Decode.FitTop): the knee is held there. A line on
			// the sequence axis is fitted on other readings, and keeps
			// none.
			pv.decode.FitTop = top
		}
		if t := batchTerm(vs, pv.itlB.Applied); !t.IsZero() {
			pv.decode.Batch = t
			pv.flags = append(pv.flags, itlBatchTerm)
		}
		if pv.assumed() {
			pv.flags = append(pv.flags, whatif.AssumedShape)
		}
		if pv.itlB.Applied {
			pv.flags = append(pv.flags, assumedITLB)
		}
		if d == 0 {
			pv.flags = append(pv.flags, whatif.OutputSpreadUnread)
		}
		if vs.BusiestRankFill {
			pv.flags = append(pv.flags, busiestRankFill)
		}
		if pv.fallback != nil {
			pv.flags = append(pv.flags, whatif.DecodeFallbackLine)
		}
		if pv.fallbackHeld != nil {
			pv.flags = append(pv.flags, whatif.DecodeFallbackHeld)
		}
		if pv.prior != nil {
			pv.flags = append(pv.flags, whatif.DecodeClassPrior)
		}
		if pv.fallback != nil || pv.prior != nil {
			// A line not fitted on the variant's own readings is not read
			// past the most sequences a replica was measured to run, times
			// the class's edge band (whatif.Decode.Measured, edgeBandFor):
			// its slope by fill says nothing of a replica running more. The
			// controller holds its mu on the class prior to the same
			// ceiling (whatif.MuAtMeasuredSequences).
			pv.decode.Measured = whatif.MeasuredSequencesOn(vs.MeasuredSequences, pv.edgeBand)
		}
		if st.ITLBandFloor > 0 {
			pv.bandFloor, pv.bandPolicyFloor = st.ITLBandFloor, st.ITLBandPolicyFloor
			pv.flags = append(pv.flags, adaptedBandFloor)
		}
		switch vs.Tier {
		case whatif.TierBorrowed:
			pv.flags = append(pv.flags, whatif.BorrowedLine)
		case whatif.TierHeld:
			pv.flags = append(pv.flags, whatif.HeldLine)
		}
		if !vs.Line.IsZero() {
			pv.check = whatif.CheckLine(pv.decode, vs.LineRows, st.At)
			if pv.check.Mismatch() {
				pv.flags = append(pv.flags, lineMismatch)
			}
		}
		pv.loopGain = f.decodeLoopGain
		pv.analytic = f.tpotAnalyticTail
		pv.notes = pv.engineNotes()
		for _, n := range pv.notes {
			pv.flags = append(pv.flags, n.flag)
		}
		bootstrap := func(readings itl.KeyReadings, tier string, line itl.Model, baseline float64, oneSided itl.Admission) whatif.LineResamples {
			fit := whatif.Refit{Tier: tier, Line: line, Baseline: baseline, MinSettled: vs.MinSettled, OneSided: oneSided,
				BelowBandITL: vs.BelowBandITL, HoldB: pv.itlB.Applied && pv.itlB.Source == itlBStated,
				DrawB: vs.BandIntercept}
			if vs.LineAtFloor {
				// Each resample lifted by the line's rule
				// (saturation.SwitchITLLineAtFloor), whether or not
				// the line itself was.
				fit.Floor = whatif.LineFloor{ITL: vs.BelowBandITL, Fill: vs.BelowBandFill}
			}
			return whatif.BootstrapLines(readings, fit, f.resampling())
		}
		switch hb := vs.HeldBand; {
		case vs.Refitted:
			pv.lines = bootstrap(vs.Readings, vs.Tier, vs.Line, vs.Baseline, vs.OneSided)
		case hb != nil && vs.Tier == whatif.TierHeld && !pv.itlB.Applied:
			// A held line banded at the tier it holds, from the readings
			// of the cycle it was last fitted on
			// (saturation.SwitchITLBandHeldTier): the band holds when
			// the line does. Not under --assume-itl-b, whose intercept
			// is not the one the carried fit read.
			pv.lines = bootstrap(hb.Readings, hb.Tier, hb.Line, hb.Baseline, hb.OneSided)
		}
		if vs.BandConformal {
			// The class the models by class read (classSignalsOf), on the
			// replayed state the line was fitted on: a backtest's fit.
			// A model of several prefill variants none named is refused
			// by the question itself; its band reads no prefill role.
			ps, _ := f.prefillState(st)
			pv.bandClass = whatif.ClassOf(classSignalsOf(st, vs.Variant, ps))
		}
		out = append(out, pv)
	}
	if f.variant != "" && len(out) == 0 {
		return nil, usagef("--variant %q: no decode variant of that name at this cycle", f.variant)
	}
	return out, nil
}

// busiestRankFill is a decode line read at the busiest engine rank of a
// data-parallel MoE engine (learnreplay.VariantState.BusiestRankFill): every
// fill the answer names is that rank's, and the replica holds the sequences
// of its mean fill, that fill over the busiest/mean ratio read.
const busiestRankFill whatif.Flag = "BusiestRankFill"

// busiestRankCapacity is the KV capacity a decode variant is priced at: its
// own, or, for a line read at the busiest rank of a data-parallel MoE engine
// (learnreplay.VariantState.BusiestRankFill), its own over the busiest/mean
// rank fill ratio read. The line and the band are the busiest rank's, and
// the sequences a replica holds at a busiest-rank fill k are those of the
// mean fill k/ratio: the band's top prices the mean at Hi/ratio, where the
// busiest rank reaches Hi (issue llm-d-incubation/llm-d-scaling-manager#312).
// Without a ratio read the rows read the mean (BusiestRankKvUsageForITL), and
// it is the whole capacity: optimistic by the spread no row showed.
//
// The ratio is of the ranks' one-minute peaks, so it is a lower bound on the
// busiest/mean ratio of the moment where the hottest rank changes inside the
// minute: the price stays optimistic by the difference.
func busiestRankCapacity(vs learnreplay.VariantState) float64 {
	if vs.BusiestRankFill && vs.BusiestRankRatio > 1 {
		return vs.CapacityTokens / vs.BusiestRankRatio
	}
	return vs.CapacityTokens
}

// busiestRankSaturatedKV is the measured k2 a decode variant's knee is
// held to (whatif.Decode.SaturatedKV), divided by the same busiest/mean
// rank ratio as its capacity (busiestRankCapacity), so the two stay in one
// unit; 0 with none.
func busiestRankSaturatedKV(vs learnreplay.VariantState) float64 {
	if vs.BusiestRankFill && vs.BusiestRankRatio > 1 {
		return vs.SaturatedKV / vs.BusiestRankRatio
	}
	return vs.SaturatedKV
}

// busiestRankAssumed is what a report and a TTFT answer list as assumed for
// a decode line read at the busiest rank (busiestRankFill): the flag and the
// ratio its capacity was priced at, as the text's flags line gives them; ""
// for a line read on the mean.
func (pv pricedVariant) busiestRankAssumed() string {
	if !pv.state.BusiestRankFill {
		return ""
	}
	return fmt.Sprintf("%s (%s)", busiestRankFill, busiestRankWords(pv.state.BusiestRankRatio))
}

// capacitySource is where a decode variant's priced capacity came from, for
// the inputs the page shows: "" for the variant's own, or the busiest/mean
// rank ratio it was divided by (busiestRankCapacity).
func (pv pricedVariant) capacitySource() string {
	if pv.state.BusiestRankFill && pv.state.BusiestRankRatio > 1 {
		return fmt.Sprintf("the variant's over the busiest/mean rank fill ratio %.2f", pv.state.BusiestRankRatio)
	}
	return ""
}

// itlBatchTerm is a decode priced with the ITL term past the roofline the
// replay fitted (saturation.SwitchITLBatchTerm, whatif.Decode.Batch): the ITL
// at every priced fill is the line's plus that term at the batch it holds.
const itlBatchTerm whatif.Flag = "ITLBatchTerm"

// batchTerm is the batch term past the roofline a decode variant is priced
// with: the one the replay fitted (saturation.SwitchITLBatchTerm), on the
// line it was fitted against, and none on another. A stated intercept
// (statedB) refits the line, and a line lifted to its floor
// (saturation.SwitchITLLineAtFloor) is not the one whose residuals the term
// was read on. Nor is a line read at the busiest engine rank
// (saturation.SwitchMoEBusiestRank): the term's rows are each pod's mean
// fill and running requests per rank, so their residuals against the
// busiest rank's line are not the batch's cost.
func batchTerm(vs learnreplay.VariantState, statedB bool) whatif.BatchTerm {
	if statedB || vs.LineLift > 0 || vs.BusiestRankFill {
		return whatif.BatchTerm{}
	}
	return vs.BatchFit.Term
}

// resampling is the bands' bootstrap: the page's, from --seed.
func (f *answerFlags) resampling() whatif.Resampling {
	r := whatif.DefaultResampling()
	r.Seed = f.seed
	return r
}

// observedFill is the range of fill among the readings the line was fitted
// from (VariantState.LineReadings), ok false with none.
func (pv pricedVariant) observedFill() (lo, hi float64, ok bool) {
	rs := pv.state.LineReadings
	if len(rs) == 0 {
		return 0, 0, false
	}
	lo, hi = rs[0].K, rs[0].K
	for _, o := range rs[1:] {
		lo, hi = min(lo, o.K), max(hi, o.K)
	}
	return lo, hi, true
}

// observedFillMax is the top of observedFill (VariantState.LineFillTop).
func (pv pricedVariant) observedFillMax() (float64, bool) {
	return pv.state.LineFillTop()
}

// qualify adds the variant's own flags to an answer, ExtrapolatedFill when
// its fill lies above every reading, and BatchBeyondFit when the batch at
// that fill is past the most the line's fit rows held; a NoLine refusal on a variant that
// learned no line says so by the cycle.
func (pv pricedVariant) qualify(r whatif.Result) whatif.Result {
	a, ok := r.(whatif.Answer)
	if !ok {
		if u, ok := r.(whatif.Unanswerable); ok && u.Reason == whatif.NoLine && pv.state.Line.IsZero() {
			u.Detail = fmt.Sprintf("no ITL line learned by cycle %d", pv.cycle) + pv.noLineHint()
			return u
		}
		if u, ok := r.(whatif.Unanswerable); ok && u.Reason == whatif.PinnedDefaultB {
			u.Detail += pv.pinnedDefaultBHint()
			return u
		}
		return r
	}
	flags := mergeFlags(slices.Clone(a.Flags), pv.flags)
	// The line is read at the fill a request sees, above Basis.Fill where
	// arrivals cluster (decode-burst-fill), so that is the fill checked.
	if top, ok := pv.observedFillMax(); ok && pv.decode.SeenFill(a.Basis.Fill) > top && !slices.Contains(flags, whatif.ExtrapolatedFill) {
		flags = append(flags, whatif.ExtrapolatedFill)
	}
	// The batch at that fill, against the most the line's fit rows held:
	// the figure is printed as priced, and flagged.
	if b, ok := pv.beyondFit(pv.decode.SeenFill(a.Basis.Fill)); ok {
		flags = mergeFlags(flags, []whatif.Flag{batchBeyondFit})
		a.Basis.Batch = &b
	}
	a.Flags = flags
	if pv.decodeBand != nil && (pv.fallback != nil || pv.prior != nil) {
		b := *pv.decodeBand
		a.Basis.DecodeBand = &b
	}
	return a
}

// bandedKnee is decode's knee as the model priced it, banded over the
// line's resamples (band) and qualified; a refusal as it stands. It is
// the one knee the report judges a fleet against (modelDecodeKnee) and the
// one a fleet with no TPOT asked is held under (holdFor).
func (pv pricedVariant) bandedKnee() whatif.Result {
	return pv.qualify(pv.band(whatif.KneeRate(pv.decode), whatif.KneeRate))
}

// band bands an answer by rerunning value on every resampled line.
func (pv pricedVariant) band(r whatif.Result, value func(whatif.Decode) whatif.Result) whatif.Result {
	a, ok := r.(whatif.Answer)
	if !ok {
		return r
	}
	return whatif.BandAnswer(a, pv.lines, func(line itl.Model) (float64, bool) {
		d := pv.decode
		d.Line = line
		if !d.Batch.UsableWith(line) {
			// A resample too low for the term fitted on the point line is
			// read on the line alone, not dropped: a dropped low-B resample
			// would narrow the band on its optimistic side.
			d.Batch = whatif.BatchTerm{}
		}
		got, ok := value(d).(whatif.Answer)
		return got.Value, ok
	})
}

// scaled is pv with decode's steps s times as long (whatif.Decode.Scaled):
// its line, floors and batch term, and each resample's line the band reads
// (band), so the band stays the point's. Each resample keeps the scale
// (whatif.Decode.StepScale), so its knee is held to its own unscaled knee,
// not the point's. A line Scaled leaves as it stands (on the default
// intercept) keeps its resamples as they stand too.
func (pv pricedVariant) scaled(s float64) pricedVariant {
	d := pv.decode.Scaled(s)
	if d.Line == pv.decode.Line {
		return pv
	}
	pv.decode = d
	lines := slices.Clone(pv.lines.Lines)
	for i := range lines {
		lines[i].Line = itl.Model{A: lines[i].Line.A * s, B: lines[i].Line.B * s}
	}
	pv.lines.Lines = lines
	return pv
}

// headroomFor is the operating point's fraction of the knee: --headroom, else
// the policy's scaleUpThreshold, else the default.
func (f *answerFlags) headroomFor(p *config.ScalingPolicy) float64 {
	switch {
	case f.set["headroom"]:
		return f.headroom
	case p != nil && p.ScaleUpThreshold > 0:
		return p.ScaleUpThreshold
	}
	return config.DefaultScaleUpThreshold
}

// tpotRatioFor resolves R_q for a percentile q: --assume-tpot-ratio, else
// learned from the router's TPOT windows, which are what the client sees; else,
// flagged, from the engine's, where the router's hold no observation or read
// coarse and the engine's do not. With no router to fall back to, a refusal of
// the engine's is the answer (whatif.EngineTPOTRatio): it says more than that
// no histogram exists. Any other refusal of the router's stands: it says that
// data is wrong. A refusal comes back as the Result the percentile answers
// with. A coarse R_q is refused per variant where that variant's decode step
// is host-bound (onHostBound).
func (f *answerFlags) tpotRatioFor(st *learnreplay.State, q float64) (whatif.TPOTRatio, []whatif.Flag, *whatif.Unanswerable) {
	if f.set["assume-tpot-ratio"] {
		return whatif.TPOTRatio{Value: f.tpotRatio, Assumed: true}, nil, nil
	}
	r, flags, refused := f.tpotRatioRead(st, q)
	if refused != nil || !(q < ratioReferenceQ) || !slices.Contains(flags, whatif.CoarseTPOTBucket) {
		return r, flags, refused
	}
	// A percentile below the p90 read off a coarse bucket: where it reads
	// the p90's own R_q, the histogram cannot tell the two apart, and the
	// p90's ratio is not a lower percentile's. On a live window the p50,
	// p90 and p95 all read the router's 10-15 ms bucket's edge, and the
	// planner priced a median 35% over the mean, unflagged. It is answered
	// at its safe edge, the p90's R_q (a percentile under the p90 is never
	// above it), with the figure's band, and flagged
	// P90BoundedTPOTPercentile, so it reads as the bound it is, never as a
	// median: always answer, never no figure.
	engine := f.engineTPOT
	r90, _, refused90 := f.tpotRatioRead(st, ratioReferenceQ)
	f.engineTPOT = engine
	if refused90 != nil || r90.Value != r.Value {
		return r, flags, refused
	}
	return r, append(slices.Clone(flags), whatif.P90BoundedTPOTPercentile), nil
}

// ratioReferenceQ is the percentile a lower one's R_q must be told apart
// from where both are read off a coarse bucket (tpotRatioFor): the p90.
const ratioReferenceQ = 0.9

// hostBoundRefusal refuses a TPOT percentile priced on vs where its R_q was
// read off coarse buckets (whatif.CoarseTPOTBucket) and the variant's decode
// step is host-bound: its line's intercept B measured (whatif.MeasuredIntercept,
// not the least ITL above the band) and, with its floor below the band where
// one was read, under hostBoundITL. The bucket grid then sets R_q, and the
// tail it stands for is host jitter the line does not model: on the 0.6B
// staircase the planner priced p90 TPOT at the mean while the fleet measured
// a p90 1.3x and a p95 1.6x its mean (#291). Nil where it prices: an
// assumed or refused R_q, fine buckets, or a line with no measured
// intercept says nothing about the host. pv's line where --assume-itl-b
// stated its intercept is the operator's, not a reading: onHostBound skips
// it.
func hostBoundRefusal(vs learnreplay.VariantState, r resolvedRatio) *whatif.Unanswerable {
	if r.refused != nil || r.ratio.Assumed || !slices.Contains(r.flags, whatif.CoarseTPOTBucket) {
		return nil
	}
	if vs.Tier == whatif.TierAboveBand || !whatif.MeasuredIntercept(vs.Tier, vs.Line) || !(vs.Line.B > 0) {
		return nil
	}
	b := max(vs.Line.B, vs.BelowBandITL)
	if b >= hostBoundITL {
		return nil
	}
	hist := "router's"
	if slices.Contains(r.flags, whatif.EngineTPOTHistogram) {
		hist = "engine's"
	}
	return &whatif.Unanswerable{Reason: whatif.TPOTBucketTooWide,
		Detail: fmt.Sprintf("the decode step is host-bound (the line's intercept and floor at most %.2f ms, under %.0f ms) and the %s TPOT histogram's "+
			"q bucket is coarse: its tail is host jitter the line does not model, and the bucket grid would set the percentile; "+
			"pass --assume-tpot-ratio for a flagged answer, or ask for the mean", b*1000, hostBoundITL*1000, hist)}
}

// onHostBound is res, a TPOT percentile priced on pv at R_q, refused where
// pv's decode step is host-bound (hostBoundRefusal). Only a figure is
// replaced: a refusal the library gave (Saturated, AboveDecodeOnset and the
// rest) says more about the fleet than the histogram does, and stands. The
// refusal carries no flags of its own; onRatio adds the read's.
func onHostBound(res whatif.Result, pv pricedVariant, r resolvedRatio) whatif.Result {
	if _, ok := res.(whatif.Answer); !ok || pv.itlB.Applied {
		return res
	}
	if u := hostBoundRefusal(pv.state, r); u != nil {
		return *u
	}
	return res
}

// tpotRatioRead is R_q as the histograms read it (tpotRatioFor). Where the
// censored fit reads the router's buckets (saturation.SwitchTPOTRatioCensored),
// it reads inside a coarse bucket rather than at its edge, so a coarse
// engine's edge reading does not replace it: the switch is the remedy for
// the coarse grid. A fine engine reading is a measurement where the fit is a
// model of one, and stands as without the switch, so the switch never
// refuses (hostBoundRefusal) what it priced off. Where the fit does not
// read, the router's edge reading falls back to the engine's as without the
// switch.
func (f *answerFlags) tpotRatioRead(st *learnreplay.State, q float64) (whatif.TPOTRatio, []whatif.Flag, *whatif.Unanswerable) {
	f.engineTPOT = false
	r, flags, refused := whatif.TPOTRatio{}, []whatif.Flag(nil), &whatif.Unanswerable{Reason: whatif.NoTPOTHistogram,
		Detail: "the recording carries no TPOT histogram; pass --assume-tpot-ratio for a flagged answer"}
	switch {
	case len(st.TPOTWindows) > 0 && st.TPOTRatioCensored:
		var fitted bool
		r, flags, refused, fitted = whatif.TPOTRatioCensoredFit(st.TPOTWindows, q)
		if fitted {
			if slices.Contains(flags, whatif.CoarseTPOTBucket) && len(st.EngineTPOTWindows) > 0 {
				if er, eflags, erefused := whatif.EngineTPOTRatio(st.EngineTPOTWindows, q); erefused == nil && !slices.Contains(eflags, whatif.CoarseTPOTBucket) {
					f.engineTPOT = true
					return er, eflags, nil
				}
			}
			return r, flags, refused
		}
	case len(st.TPOTWindows) > 0:
		r, flags, refused = whatif.TPOTRatioFromWindows(st.TPOTWindows, q)
	}
	coarse := refused == nil && slices.Contains(flags, whatif.CoarseTPOTBucket)
	if !coarse && (refused == nil || refused.Reason != whatif.NoTPOTHistogram) || len(st.EngineTPOTWindows) == 0 {
		return r, flags, refused
	}
	er, eflags, erefused := whatif.EngineTPOTRatio(st.EngineTPOTWindows, q)
	switch {
	case erefused == nil && (!coarse || !slices.Contains(eflags, whatif.CoarseTPOTBucket)):
		f.engineTPOT = true
		return er, eflags, nil
	case coarse, erefused == nil, erefused.Reason == whatif.NoTPOTHistogram:
		return r, flags, refused
	}
	erefused.Detail += "; pass --assume-tpot-ratio for a flagged answer"
	return whatif.TPOTRatio{}, nil, erefused
}

// resolvedRatio is R_q as a question resolved it (ratioFor): the ratio, its
// flags, and its refusal, nil with none.
type resolvedRatio struct {
	ratio   whatif.TPOTRatio
	flags   []whatif.Flag
	refused *whatif.Unanswerable
}

// ratioFor is R_q for a percentile question at q: tpotRatioFor inside (0, 1),
// and outside it the assumed ratio, the percentile being the library's to
// refuse.
func (f *answerFlags) ratioFor(st *learnreplay.State, q float64) resolvedRatio {
	if q > 0 && q < 1 {
		var r resolvedRatio
		r.ratio, r.flags, r.refused = f.tpotRatioFor(st, q)
		return r
	}
	return resolvedRatio{ratio: whatif.TPOTRatio{Value: f.tpotRatio, Assumed: true}}
}

// tpotWindowCount is how many windows R_q was read from.
func (f *answerFlags) tpotWindowCount(st *learnreplay.State) int {
	if f.engineTPOT {
		return len(st.EngineTPOTWindows)
	}
	return len(st.TPOTWindows)
}

// placeholderRatio prices a percentile whose R_q was refused, so that the
// library still judges the rest of the question (withRatioRefusal).
var placeholderRatio = whatif.TPOTRatio{Value: 1}

// withRatioRefusal is r, priced with placeholderRatio, once R_q was refused:
// the refusal, unless r is InvalidInput, since a question asked wrongly
// outranks what the data says (whatif.ExitCode).
func withRatioRefusal(r whatif.Result, refused *whatif.Unanswerable) whatif.Result {
	if refused == nil {
		return r
	}
	if u, ok := r.(whatif.Unanswerable); ok && u.Reason == whatif.InvalidInput {
		return r
	}
	return *refused
}

// onRatio is r, a figure or a refusal priced on R_q, saying where R_q came
// from. A refusal is priced on it too: a floor at an assumed ratio is the
// assumption's. InvalidInput is the question's, and rests on nothing.
func onRatio(r whatif.Result, ratio whatif.TPOTRatio, flags []whatif.Flag) whatif.Result {
	switch v := r.(type) {
	case whatif.Answer:
		v.Flags = append(v.Flags, flags...)
		return v
	case whatif.Unanswerable:
		if v.Reason == whatif.InvalidInput {
			return v
		}
		add := slices.Clone(flags)
		if ratio.Assumed {
			add = append(add, whatif.AssumedTPOTRatio)
		}
		v.Flags = mergeFlags(slices.Clone(v.Flags), add)
		return v
	}
	return r
}

// ratioNote says where R_q came from, for the human output.
func (f *answerFlags) ratioNote(st *learnreplay.State, r whatif.TPOTRatio) string {
	switch {
	case r.Analytic != nil:
		t := r.Analytic
		note := fmt.Sprintf("R_q analytic (decode tail at the fill, margin %s)", num(t.Margin))
		if t.Spec.Speculating() {
			note += fmt.Sprintf(", k %d, %s accepted a step", t.Spec.Tokens, num(t.Spec.Accepted))
		}
		return note
	case f.engineTPOT:
		return fmt.Sprintf("R_q %s from %d engine TPOT windows, not the router's", num(r.Value), f.tpotWindowCount(st)) + worstNote(st.EngineTPOTWindows) + byFillNote(r)
	case r.Assumed && len(st.TPOTWindows) == 0:
		return fmt.Sprintf("R_q %s ASSUMED (no TPOT histogram)", num(r.Value))
	case r.Assumed:
		return fmt.Sprintf("R_q %s ASSUMED (the recording's %d TPOT windows not used)", num(r.Value), len(st.TPOTWindows))
	}
	return fmt.Sprintf("R_q %s from %d TPOT windows", num(r.Value), len(st.TPOTWindows)) + worstNote(st.TPOTWindows) + byFillNote(r)
}

// worstNote says R_q is the worst window where so few windows held requests
// that the median's margin reaches the largest (whatif.WorstWindow).
func worstNote(windows []whatif.TPOTWindow) string {
	n := 0
	for _, w := range windows {
		if w.Count > 0 {
			n++
		}
	}
	if !whatif.WorstWindow(n) {
		return ""
	}
	return fmt.Sprintf(" (the worst of %d)", n)
}

// byFillNote is R_q by fill for the human output: each fill bucket's ratio,
// its own reading where the rise over fill raised it, and the global ratio
// standing in where the bucket was thin; "" with one ratio at every fill.
func byFillNote(r whatif.TPOTRatio) string {
	if len(r.ByFill) == 0 {
		return ""
	}
	parts := make([]string, 0, len(r.ByFill))
	for _, fr := range r.ByFill {
		p := fmt.Sprintf("%.1f-%.1f %.3g", fr.Lo, fr.Hi, fr.Value)
		switch {
		case fr.Thin:
			p += fmt.Sprintf(" (global, %d windows)", fr.Windows)
		case fr.Learned != fr.Value:
			p += fmt.Sprintf(" (own %.3g, raised)", fr.Learned)
		case whatif.WorstWindow(fr.Windows):
			p += fmt.Sprintf(" (the worst of %d)", fr.Windows)
		}
		parts = append(parts, p)
	}
	return ", by fill " + strings.Join(parts, ", ")
}

// num prints a ratio or fill with no trailing zeros.
func num(x float64) string { return strconv.FormatFloat(x, 'f', -1, 64) }

// shortNum is a learned figure as a sentence on the page says it: three
// significant figures, never an exponent, no trailing zeros, and a figure
// of 100 or more whole ("1.73", "28.2", "9040"). num keeps every digit,
// which an assumed line read as "f 1.734712603781142"; a flag's value, as
// the user typed it, stays num's.
func shortNum(x float64) string {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return num(x)
	}
	a := math.Abs(x)
	if a >= 100 || a == 0 {
		return num(math.Round(x))
	}
	d := 2 - int(math.Floor(math.Log10(a)))
	s := strconv.FormatFloat(x, 'f', d, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	return s
}

// parsePercent reads a percentile given in percent ("90", "99.9") as a
// fraction. Zero is no percentile at all, and an error; the library refuses
// any other outside (0, 1).
func parsePercent(s string) (float64, error) {
	p, err := strconv.ParseFloat(strings.TrimPrefix(s, "p"), 64)
	if err != nil {
		return 0, err
	}
	if p == 0 {
		return 0, errors.New("a percentile of 0 asks for no percentile; give one above 0, as p90")
	}
	return p / 100, nil
}

// footer is the line every human answer ends with: the readings the answer
// rests on, the cycles they were taken at, and the recording they came
// from, read to which cycle when not to its last.
func footer(st *learnreplay.State, variants []pricedVariant) string {
	n, from, to := 0, 0, 0
	for _, pv := range variants {
		n += len(pv.state.LineReadings)
		if f := pv.state.ReadingsFrom; f > 0 && (from == 0 || f < from) {
			from = f
		}
		to = max(to, pv.state.ReadingsTo)
	}
	readings := fmt.Sprintf("%d readings (cycles %d-%d)", n, from, to)
	if n == 0 {
		readings = "no readings of the line's own"
	}
	of := fmt.Sprintf("a %d-cycle recording", st.Cycles)
	if st.Cycle != st.Cycles {
		of += fmt.Sprintf(" read to cycle %d", st.Cycle)
	}
	return fmt.Sprintf("estimate from %s of %s, not a guarantee; see basis (-o json)", readings, of)
}

// shapeText is the shape a variant was priced at and where each length came
// from, and the spread of its output lengths where one was read.
func (pv pricedVariant) shapeText() string {
	if d := pv.outputDispersion; d > 0 {
		return fmt.Sprintf("%s, output spread D %.3f (measured)", pv.lengthsText(), d)
	}
	return pv.lengthsText()
}

// lengthsText is the lengths a variant was priced at and where each came from:
// the flags, or the cycles it was measured over.
func (pv pricedVariant) lengthsText() string {
	m := pv.state.Shape
	measured := fmt.Sprintf("measured, cycles %d-%d", m.FromCycle, m.ToCycle)
	if m.Cycles == 0 {
		measured = fmt.Sprintf("no traffic by cycle %d", pv.cycle)
	}
	il, ol := num(round(pv.shape.AvgInputTokens)), num(round(pv.shape.AvgOutputTokens))
	switch {
	case pv.assumedIL && pv.assumedOL:
		return fmt.Sprintf("IL %s OL %s (assumed)", il, ol)
	case pv.assumedIL:
		return fmt.Sprintf("IL %s (assumed) OL %s (%s)", il, ol, measured)
	case pv.assumedOL:
		return fmt.Sprintf("IL %s (%s) OL %s (assumed)", il, measured, ol)
	}
	return fmt.Sprintf("IL %s OL %s (%s)", il, ol, measured)
}

// round is x to the nearest token.
func round(x float64) float64 { return math.Round(x) }

// newAnswerFlags is newFlags for an answer command: when args ask for JSON,
// and not for help, a flag error is not printed to out, so that the output
// stays one JSON object (asJSONError writes the error).
func newAnswerFlags(name string, args []string, out io.Writer) *flag.FlagSet {
	fs := newFlags(name, out)
	if wantsJSON(args) && !slices.ContainsFunc(args, func(a string) bool {
		return a == "-h" || a == "-help" || a == "--help" || a == "--h"
	}) {
		fs.SetOutput(io.Discard)
	}
	return fs
}

// wantsJSON reports whether args ask for JSON output, read before the
// command's flags are parsed so that a usage error is written as JSON too.
// The flag package reads -o and --output itself, in every form it accepts
// (-o json, -o=json, --output json, ...): a flag set of those two alone
// parses each argument that looks like a flag with the one after it, and an
// argument it does not know is skipped rather than stopping the scan. The
// last -o wins, as it does for the command.
func wantsJSON(args []string) bool {
	want := false
	for i, a := range args {
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") {
			continue
		}
		fs := flag.NewFlagSet("", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		var o string
		fs.StringVar(&o, "o", "", "")
		fs.StringVar(&o, "output", "", "")
		if fs.Parse(args[i:min(i+2, len(args))]) == nil && o != "" {
			want = o == outputJSON
		}
	}
	return want
}

// asJSONError writes err, a command's error before any answer was written,
// as a JSON error object when args asked for JSON, and ends with its exit
// code. Any other error, an exit status (the output already written), and a
// run stopped by its context (a signal: execute says so) pass through.
func asJSONError(question string, args []string, out io.Writer, err error) error {
	var s exitStatus
	if err == nil || errors.As(err, &s) || errors.Is(err, context.Canceled) || !wantsJSON(args) {
		return err
	}
	code := exitCode(err)
	w := wireOutput{SchemaVersion: schemaVersion, Question: question, ExitCode: code, Roles: []wireRole{},
		Error: &wireError{Message: err.Error()}}
	if werr := writeJSON(out, w); werr != nil {
		return err
	}
	return exitStatus(code)
}

// gunzipped is data, unzipped when it is gzip.
func gunzipped(data []byte) ([]byte, error) {
	if !bytes.HasPrefix(data, []byte{0x1f, 0x8b}) {
		return data, nil
	}
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return io.ReadAll(r)
}
