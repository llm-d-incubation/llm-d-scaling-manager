package main

import (
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The rank mixture's fit flags beyond the model's name, the same on every
// command that fits it (backtest, serve, at-replicas, day-plan): the
// variant's two modes (#450) and the shortest fit window either model
// prices from. Each maps onto whatifapi's request fields
// (BacktestRequest RankMixtureKVHold, RankMixtureRemainderSpread,
// RankMixtureMinFitWindow) or, where the CLI fits the model itself, onto
// whatifapi.TTFTModelOptions.

// rankMixtureMeasuredShapeFlag and the rest are backtest's flags for v2's
// seven tail switches (whatifapi.BacktestRequest RankMixtureMeasuredShape
// to RankMixtureStructuralLevel); each but the last takes its default from
// the planner's switches (learnreplay.PlannerSwitches:
// slo.SwitchV2MeasuredShape to slo.SwitchV2Structural), the last from
// whatif.DefaultPlannerStructuralLevel.
const (
	rankMixtureMeasuredShapeFlag   = "rank-mixture-measured-shape"
	rankMixtureFitP90ClosureFlag   = "rank-mixture-fit-p90-closure"
	rankMixtureKVWaitMeanFlag      = "rank-mixture-kv-wait-mean"
	rankMixturePerRequestSlopeFlag = "rank-mixture-per-request-slope"
	rankMixtureSlowestPodFlag      = "rank-mixture-slowest-pod"
	rankMixtureStructuralFlag      = "rank-mixture-structural"
	rankMixtureStructuralLevelFlag = "rank-mixture-structural-level"
)

// rankMixtureMeasuredShapeUsage and the rest are their help.
const (
	rankMixtureMeasuredShapeUsage = "with --experimental-ttft=v2, draw the non-queue part's shape from its measured parts, as " +
		"v2nl-line draws them, at v2's fitted level: each step's mean is unchanged and only its shape moves; every TTFT is " +
		"flagged RankMixtureMeasuredShape; off by default"
	rankMixtureFitP90ClosureUsage = "with --experimental-ttft=v2, close the fit window's own p90 gap after the spread's bisection, " +
		"a0 floored at the fixed latency the window measures outside the prefill queue (the prefill engine's pre-queue overhead " +
		"plus the router's hop); every TTFT is flagged RankMixtureFitP90Closed; off by default"
	rankMixtureKVWaitMeanUsage = "with --experimental-ttft=v2, fit the KV-deferral wait to the engines' measured queue-time mean " +
		"and the 0.3 s edge in place of the 0.3 s and 1 s edges; every TTFT is flagged RankMixtureKVWaitMean; off by default"
	rankMixturePerRequestSlopeUsage = "with --experimental-ttft=v2, move each request's non-queue part with its own prompt at the " +
		"slope the fit window's steps show within them (the router TTFT's spread against the step's prompt histogram), the " +
		"between-step slope setting the level only, so each step's mean is unchanged; every TTFT is flagged " +
		"RankMixturePerRequestSlope; off by default"
	rankMixtureSlowestPodUsage = "with --experimental-ttft=v2, read the TTFT's p90 and p95 at the slowest pod, by the excess the " +
		"fit window's per-pod TTFT measures over the pool, not over the pooled mixture; the mean is unchanged; every TTFT is " +
		"flagged RankMixtureSlowestPod; off by default"
	rankMixtureStructuralUsage = "with --experimental-ttft=v2, price the TTFT as the fixed latency, the router's hop, the step's " +
		"measured engine queue and each token tier's cost (uncached, device-cached, host-cached), the costs fitted across the " +
		"prefill pods within each step and each fitted only where its n_eff over the fit window is 500 or more, in place of v2's " +
		"a0, prompt slope and KV-deferral wait; not with --rank-mixture-measured-shape, --rank-mixture-kv-wait-mean or " +
		"--rank-mixture-per-request-slope; every TTFT is flagged RankMixtureStructural; off by default"
	rankMixtureStructuralLevelUsage = "with --experimental-ttft=v2, move each step's mean onto the structural TTFT's level (as " +
		"--rank-mixture-structural fits it, on the same window) and each quantile by the same ratio, so every quantile over the " +
		"mean is v2's; every TTFT is flagged RankMixtureStructuralLevel; on by default with --experimental-ttft=v2 (provisional: " +
		"client CV, backtests only), where no other tail switch but --rank-mixture-slowest-pod is given, and v2 alone where the fit window cannot " +
		"fit the structural TTFT; asked for, only alone or with --rank-mixture-slowest-pod; =false turns it off"
)

// rankMixtureTail is v2's tail switches as one command was given them.
// structuralLevel is nil where --rank-mixture-structural-level was not
// given: the API's default then holds (whatifapi.BacktestRequest
// RankMixtureStructuralLevel).
type rankMixtureTail struct {
	measuredShape, fitP90Closure, kvWaitMean bool
	perRequestSlope, slowestPod, structural  bool
	structuralLevel                          *bool
}

// levelAsked says --rank-mixture-structural-level was given true.
func (r rankMixtureTail) levelAsked() bool {
	return r.structuralLevel != nil && *r.structuralLevel
}

// register registers the seven, each at its default in the planner's
// switches.
func (r *rankMixtureTail) register(fs *flag.FlagSet) {
	on := learnreplay.PlannerSwitches()[learnreplay.PackageSLO]
	fs.BoolVar(&r.measuredShape, rankMixtureMeasuredShapeFlag, on[slo.SwitchV2MeasuredShape], rankMixtureMeasuredShapeUsage)
	fs.BoolVar(&r.fitP90Closure, rankMixtureFitP90ClosureFlag, on[slo.SwitchV2FitP90Closure], rankMixtureFitP90ClosureUsage)
	fs.BoolVar(&r.kvWaitMean, rankMixtureKVWaitMeanFlag, on[slo.SwitchV2KVWaitMean], rankMixtureKVWaitMeanUsage)
	fs.BoolVar(&r.perRequestSlope, rankMixturePerRequestSlopeFlag, on[slo.SwitchV2PerRequestSlope], rankMixturePerRequestSlopeUsage)
	fs.BoolVar(&r.slowestPod, rankMixtureSlowestPodFlag, on[slo.SwitchV2SlowestPod], rankMixtureSlowestPodUsage)
	fs.BoolVar(&r.structural, rankMixtureStructuralFlag, on[slo.SwitchV2Structural], rankMixtureStructuralUsage)
	// The level's default is the backtest's (whatif.DefaultPlannerStructuralLevel),
	// not the replay's: the planner's fleet pricing leaves it off.
	fs.Var(optionalBool{&r.structuralLevel, whatif.DefaultPlannerStructuralLevel}, rankMixtureStructuralLevelFlag,
		rankMixtureStructuralLevelUsage)
}

// check refuses any, as a usage error, without the model whose tail it
// changes (v2, not its variant), and the structural TTFT with a switch that
// changes a part it replaces (the measured shape, the KV-wait mean, the
// per-request slope), and the structural TTFT's level, where it was asked
// for, with any but the slowest pod (each other changes or replaces the v2
// shape it reads). The level's default is not refused: it holds only where
// it applies (whatifapi.BacktestRequest.RankMixtureStructuralLevel).
func (r rankMixtureTail) check(rankMixture, nlLine bool) error {
	if (r.measuredShape || r.fitP90Closure || r.kvWaitMean || r.perRequestSlope || r.slowestPod || r.structural ||
		r.levelAsked()) && (!rankMixture || nlLine) {
		return usagef("--%s, --%s, --%s, --%s, --%s, --%s and --%s change v2's tail: give them with --experimental-ttft=v2",
			rankMixtureMeasuredShapeFlag, rankMixtureFitP90ClosureFlag, rankMixtureKVWaitMeanFlag, rankMixturePerRequestSlopeFlag,
			rankMixtureSlowestPodFlag, rankMixtureStructuralFlag, rankMixtureStructuralLevelFlag)
	}
	if r.levelAsked() && (r.measuredShape || r.fitP90Closure || r.kvWaitMean || r.perRequestSlope || r.structural) {
		return usagef("--%s reads v2's own shape, which --%s, --%s, --%s and --%s change and --%s replaces: give it alone, "+
			"or with --%s", rankMixtureStructuralLevelFlag, rankMixtureMeasuredShapeFlag, rankMixtureFitP90ClosureFlag,
			rankMixtureKVWaitMeanFlag, rankMixturePerRequestSlopeFlag, rankMixtureStructuralFlag, rankMixtureSlowestPodFlag)
	}
	if r.structural && (r.measuredShape || r.kvWaitMean || r.perRequestSlope) {
		return usagef("--%s replaces v2's a0, prompt slope and KV-deferral wait, which --%s, --%s and --%s change: give it "+
			"alone, or with --%s or --%s", rankMixtureStructuralFlag, rankMixtureMeasuredShapeFlag, rankMixtureKVWaitMeanFlag,
			rankMixturePerRequestSlopeFlag, rankMixtureFitP90ClosureFlag, rankMixtureSlowestPodFlag)
	}
	return nil
}

// rankMixtureAggChunkedFlag is backtest's flag for the aggregated model's
// chunked-prefill step form
// (whatifapi.BacktestRequest.RankMixtureAggChunked).
const rankMixtureAggChunkedFlag = "rank-mixture-agg-chunked"

// rankMixtureAggChunkedUsage is its help.
const rankMixtureAggChunkedUsage = "with --experimental-ttft=v2agg, price an aggregated pod's TTFT as its chunked-prefill steps: " +
	"the step in progress, the first-come wait and ceil(U / (budget - running decodes)) steps of the step time, U the uncached " +
	"prompt; refused past the aggregated knee; its fit window's minimum in steps and prefill-token spread, not hours " +
	"(default false, v2agg's own forms: the chunked form failed its pre-registered score, issue #636)"

// rankMixtureAggStructuralFlag is backtest's flag for the aggregated
// model's structural level
// (whatifapi.BacktestRequest.RankMixtureAggStructural).
const rankMixtureAggStructuralFlag = "rank-mixture-agg-structural"

// rankMixtureAggStructuralUsage is its help.
const rankMixtureAggStructuralUsage = "with --experimental-ttft=v2agg, price each step's mean at the structural level (on: " +
	"fixed latency + the step's measured router processing and engine queue + seconds a token fitted across the pods within " +
	"each step; load: also a CPU-load cost and a fixed latency that rises with the rate a pod), every quantile moved by the " +
	"same ratio; spread: on's level with the quantiles drawn from the step's own prompt, computed-token, router-processing " +
	"and queue histograms, and its own fit-window checks in place of v2agg's; tail: on's level with the quantiles drawn from " +
	"the step's router-processing and the pods' own engine TTFT histograms, comonotone, and spread's checks; cpu: tail with " +
	"a whole-prompt CPU cost that grows with the pods' request rate in the level; a step is priced at its own pods only; " +
	"off by default"

// aggTPOTLineFlag is backtest's flag for the experimental aggregated TPOT
// line (whatifapi.BacktestRequest.AggTPOTLine).
const aggTPOTLineFlag = "agg-tpot-line"

// aggTPOTLineUsage is its help.
const aggTPOTLineUsage = "price an aggregated fleet's mean TPOT where the planner refuses it " +
	"from the aggregated step cost (fill: ITL = B + A fill + c x, the model's own fit; seq: ITL = B + A n + c x on the running " +
	"sequences; select: the one with the higher R2 on the fit window), each pod at its share of the step's rate over 1 + its " +
	"accepted drafts a step; off: never; unset, the class table's (select on an aggregated fleet, provisional)"

// rankMixtureIdentSpreadFlag is backtest's flag for v2's identifiability
// rule for its spread (whatifapi.BacktestRequest.RankMixtureIdentSpread).
const rankMixtureIdentSpreadFlag = "rank-mixture-ident-spread"

// rankMixtureIdentSpreadUsage is its help.
const rankMixtureIdentSpreadUsage = "with --experimental-ttft=v2, fit the spread on any fit window, floored at 1, in place of the " +
	"12-hour minimum; where the self-check folds do not solve for it, price at 1, flagged RankMixtureSpreadUnidentified, and do " +
	"not abstain for it; a TTFT priced above the fit window's rates is flagged RankMixtureLoadExtrapolated; refused with " +
	"--rank-mixture-min-fit-window, whose minimum it replaces, and with --rank-mixture-structural, which has no spread, or " +
	"--rank-mixture-fit-p90-closure, which solves for the spread again; off by default"

// rankMixtureShareLoadCurveFlag is backtest's flag for v2's share profile
// at the load asked (whatifapi.BacktestRequest.RankMixtureShareLoadCurve).
const rankMixtureShareLoadCurveFlag = "rank-mixture-share-load-curve"

// rankMixtureShareLoadCurveUsage is its help.
const rankMixtureShareLoadCurveUsage = "where v2 prices, asked or chosen by class, read the ranks' share profile at the load asked: " +
	"the busiest rank's share over the mean fitted as 1 + c u^-k against the requests a second a rank on the fit window's steps, " +
	"held inside the loads they read; the mean profile where it is not identified, and the assumed line says why"

// rankMixtureMinFitWindowFlag is the shortest fit window's flag.
const rankMixtureMinFitWindowFlag = "rank-mixture-min-fit-window"

// rankMixtureMinFitWindowUsage is its help.
const rankMixtureMinFitWindowUsage = "with --experimental-ttft=v2 or =v2nl-line, the shortest fit window the model prices from; " +
	"under it the model abstains. Default 12h. A lab recording is shorter: lower it (2h) to fit the model there, and every TTFT " +
	"it prices from a window under 12h is flagged RankMixtureShortFitWindow. On serve it needs no model flag: it is the default of " +
	"every rank mixture that prices, asked by a request or chosen by the class table"

// rankMixtureKVHoldUsage and rankMixtureRemainderSpreadUsage are the
// variant's modes' help, as backtest gives it.
const (
	rankMixtureKVHoldUsage = "with --experimental-ttft=v2nl-line, read the fitted KV-deferral wait no further than the fit window's " +
		"95th percentile rank utilization: held past it, not extrapolated; off by default"
	rankMixtureRemainderSpreadUsage = "with --experimental-ttft=v2nl-line, draw the router's remainder from the router's measured " +
		"request-processing time where the fit window recorded it (its line where not, as off); off by default"
	rankMixtureRemainderServerUsage = "with --experimental-ttft=v2nl-line and --rank-mixture-remainder-spread, draw the router's " +
		"remainder from the prefill pods' API servers (their render and HTTP handlers against vLLM's end-to-end time) and the " +
		"router's own work, on the spread's shape, where the fit window recorded them (the plain spread where not); off by default"
)

// rankMixtureRemainderServerFlag is the remainder server's flag.
const rankMixtureRemainderServerFlag = "rank-mixture-remainder-server"

// rankMixtureCoordinatorPartsFlag is the coordinator parts' flag, on the
// backtest (whatifapi.BacktestRequest.RankMixtureCoordinatorParts).
const (
	rankMixtureCoordinatorPartsFlag  = "rank-mixture-coordinator-parts"
	rankMixtureCoordinatorPartsUsage = "with --experimental-ttft=v2nl-line, fit each step of the TTFT behind an llm-d " +
		"coordinator as its own part: the coordinator's own time, the prefill phase's return, the decode phase's routing, " +
		"the KV transfer and the decode engine's first step; nothing changes on a window not wholly behind a coordinator; " +
		"off by default"
)

// rankMixtureFit is the fit flags one command was given.
type rankMixtureFit struct {
	kvHold, remainderSpread, remainderServer bool
	minFitWindow                             time.Duration
}

// registerModes registers the variant's modes.
func (r *rankMixtureFit) registerModes(fs *flag.FlagSet) {
	fs.BoolVar(&r.kvHold, "rank-mixture-kv-hold", false, rankMixtureKVHoldUsage)
	fs.BoolVar(&r.remainderSpread, "rank-mixture-remainder-spread", false, rankMixtureRemainderSpreadUsage)
	r.registerServer(fs)
}

// registerServer registers the remainder server mode.
func (r *rankMixtureFit) registerServer(fs *flag.FlagSet) {
	fs.BoolVar(&r.remainderServer, rankMixtureRemainderServerFlag, false, rankMixtureRemainderServerUsage)
}

// checkRemainderServer refuses the remainder server without the variant and
// its remainder spread.
func checkRemainderServer(server, spread, nlLine bool) error {
	if server && (!nlLine || !spread) {
		return usagef("--%s draws on the remainder spread of the rank mixture's variant: give it with "+
			"--experimental-ttft=v2nl-line and --rank-mixture-remainder-spread", rankMixtureRemainderServerFlag)
	}
	return nil
}

// registerWindow registers the shortest fit window.
func (r *rankMixtureFit) registerWindow(fs *flag.FlagSet) {
	fs.DurationVar(&r.minFitWindow, rankMixtureMinFitWindowFlag, whatif.MinSpreadFitWindow, rankMixtureMinFitWindowUsage)
}

// check refuses the flags where the model they change is not asked: the
// modes without =v2nl-line, the window without =v2 or =v2nl-line, and a
// negative window (0, as in a zero rankMixtureFit, is the default).
func (r rankMixtureFit) check(v2, nlLine bool) error {
	switch {
	case (r.kvHold || r.remainderSpread) && !nlLine:
		return usagef("--rank-mixture-kv-hold and --rank-mixture-remainder-spread are modes of the rank mixture's variant: " +
			"give them with --experimental-ttft=v2nl-line")
	case r.remainderServer && (!nlLine || !r.remainderSpread):
		return checkRemainderServer(r.remainderServer, r.remainderSpread, nlLine)
	case r.minFitWindow < 0:
		return usagef("--%s %s, want a duration such as 2h", rankMixtureMinFitWindowFlag, r.minFitWindow)
	case r.window() > 0 && !v2:
		return usagef("--%s changes the fit of the experimental TTFT model: give it with --experimental-ttft=v2 or =v2nl-line",
			rankMixtureMinFitWindowFlag)
	}
	return nil
}

// warnKVHoldAlone warns where the KV hold is asked without the
// remainder's spread, on every command that takes the modes: alone it
// prices low past the hold.
func warnKVHoldAlone(warn io.Writer, kvHold, remainderSpread bool) {
	if kvHold && !remainderSpread {
		fmt.Fprintln(warn, "capacity-planner: warning: --rank-mixture-kv-hold without --rank-mixture-remainder-spread: "+
			"held alone it lowers every step priced past the hold, and on a production recording it read one more mean "+
			"under measured; the two together did not, so give both")
	}
}

// window is the shortest fit window asked, 0 at the default.
func (r rankMixtureFit) window() time.Duration {
	if r.minFitWindow == whatif.MinSpreadFitWindow {
		return 0
	}
	return r.minFitWindow
}

// windowField is the window as a request field, "" at the default.
func (r rankMixtureFit) windowField() string {
	if d := r.window(); d > 0 {
		return d.String()
	}
	return ""
}

// options is how the CLI fits model itself (whatifapi.ApplyTTFTModel,
// Resolved.TTFTModel), stratified as given.
func (r rankMixtureFit) options(model string, stratified bool) whatifapi.TTFTModelOptions {
	return whatifapi.TTFTModelOptions{Model: model, Stratified: stratified, KVHold: r.kvHold, RemainderSpread: r.remainderSpread,
		RemainderServer: r.remainderServer, MinFitWindow: r.window()}
}

// tpotDistMinFitStepsFlag is the TPOT distribution's fewest-fit-steps flag,
// the TPOT model's counterpart of --rank-mixture-min-fit-window.
const tpotDistMinFitStepsFlag = "tpot-dist-min-fit-steps"

// tpotDistMinFitStepsUsage is its help.
const tpotDistMinFitStepsUsage = "with --experimental-tpot=v2, the fewest 5-minute fit steps the distribution fits on; under it the " +
	"distribution abstains. Default 24 (two hours). A lab recording reads fewer: lower it (8), at least 4, to fit the distribution " +
	"there, and every percentile it prices from fewer than 24 steps is flagged TPOTDistributionShortFit. On serve it needs no model " +
	"flag: it is the default of every TPOT distribution that prices, asked by a request or chosen by the class table"

// tpotDistFit is the TPOT distribution's fewest fit steps one command was
// given.
type tpotDistFit struct{ minFitSteps int }

// register registers the flag.
func (d *tpotDistFit) register(fs *flag.FlagSet) {
	fs.IntVar(&d.minFitSteps, tpotDistMinFitStepsFlag, whatifapi.MinTPOTDistFitSteps, tpotDistMinFitStepsUsage)
}

// steps is the fewest fit steps asked, 0 at the default (and in a zero
// tpotDistFit, as a test builds one).
func (d tpotDistFit) steps() int {
	if d.minFitSteps == whatifapi.MinTPOTDistFitSteps {
		return 0
	}
	return d.minFitSteps
}

// check refuses the flag without --experimental-tpot=v2, and a count under
// whatifapi.MinTPOTDistFitStepsFloor.
func (d tpotDistFit) check(v2 bool) error {
	switch n := d.steps(); {
	case n == 0:
		return nil
	case n < whatifapi.MinTPOTDistFitStepsFloor:
		return usagef("--%s %d, want %d or more", tpotDistMinFitStepsFlag, n, whatifapi.MinTPOTDistFitStepsFloor)
	case !v2:
		return usagef("--%s changes the fit of the experimental TPOT distribution: give it with --%s=%s",
			tpotDistMinFitStepsFlag, experimentalTPOTFlag, experimentalTPOTV2)
	}
	return nil
}
