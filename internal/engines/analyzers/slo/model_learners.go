package slo

import (
	"fmt"
	"maps"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The v2 latency learners (learn.TTFTMixture, learn.TPOTDistribution): the
// capacity planner's rank-mixture TTFT model and renewal-lognormal TPOT
// distribution, fitted on the controller's own cycles by the planner's own
// fit cores (whatif.FitMixtureWindow, whatif.FitTPOTWindow), so that the two
// give the same figures on the same cycles (the parity test,
// cmd/capacity-planner/v2_parity_test.go).
// They follow the shared learner rules (docs/proposals/analyzer-learner.md):
//
//   - observe and admit: each cycle the engine hands over (ObserveModelInputs)
//     is built into a whatif.FitCycle; a cycle on which no prefill rank and no
//     decode row served is refused (idle). The fits admit steps themselves:
//     the TTFT fit leaves out a step that is not stationary, and both read
//     only steps the router measured.
//   - fit: once per ModelRefitEvery, on the window of the last ModelWindow
//     cut into ModelStep steps, in the background, one model at a time, off
//     the engine's decision path (a TTFT refit of a large P/D model on a full
//     window costs seconds: model_cost_test.go).
//   - price: at most once per ModelPriceEvery, at the cycle's rate and
//     serving prefill pods, the figures held between; the prefill ask is
//     searched outward from the serving pods.
//   - validate: a fit is used only where it passes the planner's checks (the
//     TTFT model's identifiability, the TPOT model's folds) and its
//     held-out self-check folds put at least ModelMinHeldOutShare of their
//     steps inside the planner's tolerance (HeldOutPasses). With
//     SwitchV2EmptyGateAbstains, folds that scored no step do not pass; with
//     SwitchV2HeldOutFoldSpread, the TTFT folds are scored at a spread
//     calibrated inside each fold, not on the steps they score; with
//     SwitchV2ShareLoadCurve, v2's share profile is read at the load.
//   - hold or forget: a refit that does not pass keeps the last fit that
//     did for ModelHoldFor; the window is forgotten when the model's prefill
//     or decode variant, or its engine arguments, change, on the forget
//     annotation (forgetVariant), and when the model goes unseen past the
//     state timeout (evictStale).
//   - report: each cycle a learn.Report per learner, under its name.
//
// Nothing here reaches a sizing decision: the figures are published, and the
// prefill ask is read by the engine for the would-be series of a passive or
// shadow model only.

const (
	// ModelStep is the length of the steps the v2 models fit on: the
	// planner's backtest step (whatifapi.DefaultBacktestStep).
	ModelStep = 5 * time.Minute
	// ModelRefitEvery is how often the v2 models are refitted
	// (WithModelRefits). A window of twelve hours and more moves little in
	// half an hour, and a TTFT refit costs seconds.
	ModelRefitEvery = 30 * time.Minute
	// ModelPriceEvery is how often a model's v2 figures and prefill ask are
	// priced: each pricing draws the rank mixture's 16,000 requests per
	// fleet size.
	ModelPriceEvery = time.Minute
	// ModelWindow is the cycles the v2 models fit on: the TTFT model's
	// spread is calibrated only on a window of whatif.MinSpreadFitWindow,
	// and an hour more keeps one there through a step's trim.
	ModelWindow = whatif.MinSpreadFitWindow + time.Hour
	// ModelCycleSpacing is the least time between two cycles a window keeps:
	// a cycle closer to the last one kept is priced and not kept, so a
	// window holds as much at a 5 s cycle as at the default 15 s one. The
	// fits pool cycles over the router's window and cut them into
	// ModelStep steps, so a cycle in three changes no step's mix; 13 s, not
	// 15, keeps every cycle of a 15 s interval through its jitter.
	ModelCycleSpacing = 13 * time.Second
	// modelMaxCycles bounds a window's cycles: ModelWindow at
	// ModelCycleSpacing.
	modelMaxCycles = int(ModelWindow/ModelCycleSpacing) + 1
	// ModelMaxWindows is the most models whose v2 windows the analyzer keeps
	// at once. A window of a large P/D model at a cycle every
	// ModelCycleSpacing holds about 15 MiB (model_cost_test.go measures 13
	// MiB at 15 s), and the v2 models run for every
	// passive model and, with the utilization share in shadow, for every
	// model, so without a bound a large fleet would hold more than the
	// controller's memory limit (512 MiB in config/base/manager). A model
	// over the bound reads coverage model-limit until a window is freed:
	// its model goes unobserved for ModelReleaseAfter, leaves (evictStale)
	// or is forgotten.
	ModelMaxWindows = 16
	// ModelReleaseAfter is how long a window not observed keeps its place
	// while another model waits for one (ModelMaxWindows): a model that
	// turned active, left the share's shadow or dropped the slo analyzer
	// is no longer observed, and its window is released to the model
	// waiting, not held to the state timeout.
	ModelReleaseAfter = time.Hour
	// ModelHoldFor is how long a fit that passed is held while the refits
	// after it do not.
	ModelHoldFor = time.Hour
	// ModelFitBudget is the time a refit of one model may take, both fits
	// together. A refit over it is reported (the over-budget count of the
	// learners' reports) and the next one waits twice as long. Only the
	// controller's background refits are timed: a replay's, in the
	// foreground, are not (refitModel).
	ModelFitBudget = 5 * time.Second
	// ModelMinHeldOutShare is the least share of held-out steps a fit must
	// put inside modelHeldOutTolerance to be used.
	ModelMinHeldOutShare = 0.5
	// modelHeldOutTolerance is the planner's backtest tolerance
	// (whatifapi.BacktestTolerance), what a held-out step must be within.
	modelHeldOutTolerance = 0.2
)

// Admission and fit outcomes of the v2 learners' reports.
const (
	modelAdmitted   learn.Reason = "admitted"
	modelIdle       learn.Reason = "idle"
	modelRefitted   learn.Reason = "refitted"
	modelHeld       learn.Reason = "held"
	modelOverBudget learn.Reason = "over-budget"
)

// Sources of the v2 learners' reports.
const (
	modelSourceFitted learn.Source = "fitted"
	modelSourceHeld   learn.Source = "held"
	modelSourceNone   learn.Source = "none"
)

// modelWindow is one model's v2 learners: the window of cycles they fit on,
// and each one's last fit. Under the analyzer's mu.
type modelWindow struct {
	// prefill and decode are the variant pair the window reads, and
	// prefillArgs and decodeArgs their engine arguments: a change of either
	// starts the window again.
	prefill, decode         string
	prefillArgs, decodeArgs string
	// cycles is the window's cycles, in time order; with
	// SwitchV2WindowEvidence, only those of its last steps, and steps the
	// steps before them, each cut into one (keepModelCycle).
	cycles []whatif.FitCycle
	steps  []whatif.FitStep
	seen   time.Time
	// observed is the analyzer cycle (beginCycle) the window was last
	// observed on: Analyze publishes the v2 figures of a model observed on
	// its own cycle only.
	observed uint64
	// refitAt is when the next refit is due, fitting says one is running.
	refitAt time.Time
	fitting bool
	ttft    ttftLearner
	tpot    tpotLearner
	// counts is this cycle's admission outcomes, for both learners' reports.
	counts map[learn.Reason]int64
	// now is this cycle's figures, and lastPrefillPods the serving pods of
	// the prefill variant on it: what a refit records its fit at. priced is
	// the last pricing, held for ModelPriceEvery.
	now             modelFigures
	lastPrefillPods int
	priced          modelPricing
	// unreadSince is the first cycle of a run whose variant pair or
	// argument tags did not read (unreadPair), zero while they read.
	unreadSince time.Time
	// pods is each cycle's serving pods of the pair and decodeRole the
	// decode variant's role: what the class reads (SwitchClassTable). Both
	// unread with the switch off.
	pods       []rolePods
	decodeRole string
	// agg says the window is an aggregated model's (no prefill variant,
	// its cycles' pods of the both role) priced by the aggregated chunked
	// TTFT (SwitchV2AggChunked): its TTFT is priced on the decode variant,
	// the aggregated pods. False with the switch off.
	agg bool

	// below is the readings below the band the model's cycles kept, each
	// variant's, for the TPOT mean's floor (SwitchTPOTBelowBand,
	// noteBelowBandLocked); empty with the switch off. A new window starts
	// it again, as it does the cycles: the capacity planner's replay keeps
	// its own across an argument change.
	below itl.BelowBandKeeper
}

// modelPricing is a model's last v2 TTFT pricing and what it was priced at:
// it stands until ModelPriceEvery has passed, or the fit, the serving
// prefill pods or the objective change.
type modelPricing struct {
	at, fitAt time.Time
	pods      int
	q, target float64
	ok        bool
	ttft      map[string]float64
	ask       int
	askOK     bool
}

// ttftLearner is the v2 TTFT learner's fit.
type ttftLearner struct {
	// fit is the fit in use, fittedAt when it was fitted (zero: none), and
	// prefill the serving prefill pods it was fitted at. last is the last
	// refit's outcome, held whether fit is that refit's or an earlier one
	// held.
	fit      whatif.MixtureWindowFit
	fittedAt time.Time
	prefill  int
	last     whatif.MixtureWindowFit
	held     bool
	// sel is the model fit was chosen and priced by (SwitchClassTable), and
	// lastSel last's; zero with the switch off.
	sel, lastSel whatif.ModelSelection
}

// tpotLearner is the v2 TPOT learner's fit, and the default model's R_q read
// from the same window's router histograms.
type tpotLearner struct {
	fit      whatif.TPOTWindowFit
	fittedAt time.Time
	last     whatif.TPOTWindowFit
	held     bool
	// sel and lastSel are as the TTFT learner's.
	sel, lastSel whatif.ModelSelection
	// defaultRatio is the default model's R_q at 0.9 and 0.95
	// (whatif.TPOTRatioFromWindows over the window), 0 where not read.
	defaultRatio [2]float64
}

// modelFigures is one cycle's v2 figures for a model.
type modelFigures struct {
	// ttft is the v2 TTFT at the cycle's rate and prefill pods, by
	// statistic; nil where not priced. ttftReason and tpotReason are each
	// objective's coverage (constants.SLOModelReasons).
	ttft       map[string]float64
	ttftReason string
	tpotReason string
	// ask is the prefill pods the v2 TTFT model asks for at the objective,
	// askOK false with none.
	ask   int
	askOK bool
}

// ModelPrefillAsk is what the v2 TTFT model asks for a model's prefill
// variant this cycle: the least serving pods at which it prices the TTFT
// objective's percentile at the cycle's rate under the target.
type ModelPrefillAsk struct {
	Variant string
	Pods    int
}

// SwitchV2EmptyGateAbstains is the replay switch for the v2 learners' gates
// on a fit whose held-out folds scored no step. Off, as before, such a fit
// passes (HeldOutPasses, tpotFoldsPass) and is used. On, it does not pass:
// a gate with no evidence is no gate, and the refit is treated as one that
// does not pass, so the last fit that did is held for ModelHoldFor. On
// from the constructor (v0.14.1: the v2 figures only report in the
// controller) and in the planner's replay (learnreplay.PlannerSwitches).
const SwitchV2EmptyGateAbstains = "slo-v2-empty-gate-abstains"

// SwitchV2HeldOutFoldSpread is the replay switch for the TTFT learner's
// held-out folds priced at a spread calibrated inside each fold
// (whatif.RankMixtureSwitches.HeldOutFoldSpread). Off, as before, the folds
// are priced at the window's spread, which was calibrated on the p90s of
// the very steps they score. On from the constructor (v0.14.1: the v2
// figures only report in the controller); the planner fits with it on
// (whatif.DefaultRankMixtureHeldOutFoldSpread), and its replay turns it on
// (learnreplay.PlannerSwitches).
const SwitchV2HeldOutFoldSpread = "slo-v2-held-out-fold-spread"

// SwitchV2MeasuredShape and SwitchV2FitP90Closure are the replay switches
// for v2's tail (whatif.RankMixtureSwitches MeasuredShape and
// FitP90Closure, the planner's backtest --rank-mixture-measured-shape and
// --rank-mixture-fit-p90-closure): the non-queue part's shape drawn from its
// measured parts at v2's level, and the fit window's own p90 gap closed
// after the spread's bisection, A0 floored at the window's measured fixed
// latency. Off, as before, the TTFT learner fits v2 as it did. Off from the
// constructor and in the planner's switches (learnreplay.PlannerSwitches):
// neither has passed a scored check yet, and carrying either to the
// controller is tracked under llm-d-incubation/llm-d-scaling-manager#169.
const (
	SwitchV2MeasuredShape = "slo-v2-measured-shape"
	SwitchV2FitP90Closure = "slo-v2-fit-p90-closure"
)

// SwitchV2KVWaitMean is the replay switch for v2's KV-deferral wait fitted
// to the measured queue-time mean (whatif.RankMixtureSwitches.KVWaitMean,
// the planner's backtest --rank-mixture-kv-wait-mean). Off from the
// constructor and in the planner's switches; carrying it to the controller
// is tracked under llm-d-incubation/llm-d-scaling-manager#169.
const SwitchV2KVWaitMean = "slo-v2-kv-wait-mean"

// SwitchV2CoordinatorParts is the replay switch for v2nl-line's TTFT behind
// an llm-d coordinator fitted step by step: the coordinator's own time, the
// prefill phase's return, the decode phase's routing, the KV transfer and
// the decode engine's first step, each its own part of Z on its own series
// (whatif.RankMixtureSwitches.CoordinatorParts, the planner's backtest
// --rank-mixture-coordinator-parts). It changes nothing on a window with
// any step outside a coordinator layout. Off from the constructor and in the
// planner's switches until it passes its pre-registered check on a sealed
// coordinator day; carrying it to the controller is tracked under
// llm-d-incubation/llm-d-scaling-manager#169.
const SwitchV2CoordinatorParts = "slo-v2-coordinator-parts"

// SwitchV2PerRequestSlope is the replay switch for v2's per-request prompt
// slope read within steps (whatif.RankMixtureSwitches.PerRequestSlope, the
// planner's backtest --rank-mixture-per-request-slope), and
// SwitchV2SlowestPod the one for v2's quantiles read at the slowest pod
// (whatif.RankMixtureSwitches.SlowestPod, backtest
// --rank-mixture-slowest-pod). Off from the constructor and in the
// planner's switches; carrying either to the controller is tracked under
// llm-d-incubation/llm-d-scaling-manager#169.
const (
	SwitchV2PerRequestSlope = "slo-v2-per-request-slope"
	SwitchV2SlowestPod      = "slo-v2-slowest-pod"
)

// SwitchV2Structural is the replay switch for v2's structural TTFT
// (whatif.RankMixtureSwitches.Structural, the planner's backtest
// --rank-mixture-structural): the fixed latency, the router's hop, the
// step's measured queue and each token tier's cost fitted within steps.
// Off from the constructor and in the planner's switches; carrying it to the
// controller is tracked under llm-d-incubation/llm-d-scaling-manager#169.
// Off, the window keeps no pod token rows (windowCycle). On, a refit holds
// a cost the window does not identify at the fit in use's
// (whatif.RankMixtureSwitches.StructuralHeld).
const SwitchV2Structural = "slo-v2-structural"

// SwitchV2StructuralLevel is the replay switch for v2 at the structural
// TTFT's level (whatif.RankMixtureSwitches.StructuralLevel, the planner's
// backtest --rank-mixture-structural-level): each figure's mean the
// structural TTFT's, each quantile over the mean v2's. Off from the
// constructor and in the planner's switches; carrying it to the controller
// is tracked under llm-d-incubation/llm-d-scaling-manager#169. The window
// keeps the pod token rows (windowCycle) and a refit holds costs as with
// SwitchV2Structural.
const SwitchV2StructuralLevel = "slo-v2-structural-level"

// SwitchV2ShareLoadCurve is the replay switch for the TTFT learner's v2
// share profile read at the load asked, off the fit window's busiest share
// against the load per rank (whatif.RankMixtureSwitches.ShareLoadCurve,
// issue llm-d-incubation/llm-d-scaling-manager#482). Off, as before, v2
// prices every rate at the fit window's mean profile. Off from the
// constructor; the planner's replay sets it to the planner's default
// (whatif.DefaultRankMixtureShareLoadCurve, learnreplay.PlannerSwitches).
// Carrying it to the controller is tracked under #169.
const SwitchV2ShareLoadCurve = "slo-v2-share-load-curve"

// HeldOutPasses says a TTFT fit's held-out folds put at least
// ModelMinHeldOutShare of their steps within the tolerance; a fit with no
// held-out step passes (the planner's identifiability checks stand alone).
// The learner reads heldOutPassesFor, which with SwitchV2EmptyGateAbstains
// fails such a fit.
func HeldOutPasses(h whatif.HeldOutScore) bool {
	return h.Steps == 0 || float64(h.Within) >= ModelMinHeldOutShare*float64(h.Steps)
}

// heldOutPassesFor is HeldOutPasses, but for a fit with no held-out step
// under SwitchV2EmptyGateAbstains, which does not pass.
func (a *Analyzer) heldOutPassesFor(h whatif.HeldOutScore) bool {
	if a.v2EmptyGateAbstains && h.Steps == 0 {
		return false
	}
	return HeldOutPasses(h)
}

// ModelTPOTFoldRule is the rule the TPOT learner's gate reads a fold's p90
// counts by (tpotFoldsPass): the joint router and engine bracket the gate
// was built on (#448, after #470). The scorer is the planner's, shared; a
// planner change of rule is a new whatif.TPOTBracketRule, and the gate
// takes it only by a change here, with its own evidence.
const ModelTPOTFoldRule = whatif.TPOTBracketJointV1

// tpotFoldsPass says a TPOT fit's self-check folds put the p90 in the
// measured bucket on at least ModelMinHeldOutShare of their steps. A fold
// scored by any rule but ModelTPOTFoldRule fails it: its counts are not the
// ones the gate was validated on. Folds with no step pass unless
// emptyAbstains (SwitchV2EmptyGateAbstains).
func tpotFoldsPass(r whatif.TPOTDistReport, emptyAbstains bool) bool {
	steps, inside := 0, 0
	for _, f := range r.Fold {
		if f.Rule != ModelTPOTFoldRule {
			return false
		}
		steps += f.Steps
		inside += f.P90Inside
	}
	if steps == 0 {
		return !emptyAbstains
	}
	return float64(inside) >= ModelMinHeldOutShare*float64(steps)
}

// modelPair is the prefill and the decode variant the v2 models read for in:
// the one variant of each role; the decode role is the unsplit ("both")
// variant on a fleet with no decode role. "" where the role has none or
// several.
func modelPair(in domain.AnalyzerInput) (prefillVariant, decodeVariant string) {
	var prefills, decodes, both []string
	for _, vs := range in.VariantStates {
		switch domain.CanonicalRole(vs.Role) {
		case domain.RolePrefill:
			prefills = append(prefills, vs.VariantName)
		case domain.RoleDecode:
			decodes = append(decodes, vs.VariantName)
		case domain.RoleBoth:
			both = append(both, vs.VariantName)
		}
	}
	if len(decodes) == 0 {
		decodes = both
	}
	if len(prefills) == 1 {
		prefillVariant = prefills[0]
	}
	if len(decodes) == 1 {
		decodeVariant = decodes[0]
	}
	return prefillVariant, decodeVariant
}

// servingPods is the serving rows of variant in rows.
func servingPods(rows []domain.ReplicaMetrics, variant string) int {
	n := 0
	for i := range rows {
		if rows[i].VariantName == variant && prefill.Serving(rows[i]) {
			n++
		}
	}
	return n
}

// cycleRate is the rate the v2 TTFT model prices a cycle at: the model's
// arrival rate, or, with none, its prefill ranks' requests a second.
func cycleRate(c *whatif.FitCycle) float64 {
	if c.RateKnown && c.Rate > 0 && whatif.Finite(c.Rate) {
		return c.Rate
	}
	r := 0.0
	for _, rk := range c.Mixture.Ranks {
		r += rk.Rate
	}
	return r
}

// observeModelLocked files one cycle into the model's window and prices it
// with the fits in use; it returns the window, the cycle, and whether a
// refit is due (refitModel, run off the lock). The window is nil for a new
// model while the analyzer keeps a.modelMaxWindows windows already
// (ModelMaxWindows). Callers hold a.mu.
func (a *Analyzer) observeModelLocked(in domain.AnalyzerInput, router *domain.RouterLatency, now time.Time) (*modelWindow, whatif.FitCycle, bool) {
	key := reportModel(in.Namespace, in.ModelID)
	pv, dv := modelPair(in)
	pArgs, dArgs := a.engineParams(in.Namespace, in.ModelID, pv).ArgsTag(), a.engineParams(in.Namespace, in.ModelID, dv).ArgsTag()
	w := a.models[key]
	if w == nil && len(a.models) >= a.modelMaxWindows {
		a.releaseUnobservedModelsLocked(now)
	}
	if w == nil && len(a.models) >= a.modelMaxWindows {
		return nil, whatif.FitCycle{}, false
	}
	if w != nil && unreadPair(w, pv, dv, pArgs, dArgs) {
		if w.unreadSince.IsZero() {
			w.unreadSince = now
		}
	} else if w != nil {
		w.unreadSince = time.Time{}
	}
	if w != nil && !w.unreadSince.IsZero() && now.Sub(w.unreadSince) <= ModelReleaseAfter {
		// The variant pair or an engine argument tag did not read this
		// cycle (variant states missing, a capacity record not there yet):
		// the window stands, and the cycle is neither kept nor priced.
		// Unread past ModelReleaseAfter (the model moved to several
		// variants of a role), the window starts again below.
		w.seen, w.observed, w.counts = now, a.cycle, map[learn.Reason]int64{modelIdle: 1}
		w.now = modelFigures{ttftReason: constants.SLOModelSignalMissing, tpotReason: constants.SLOModelSignalMissing}
		a.noteBelowBandLocked(w, in, now)
		return w, whatif.FitCycle{}, false
	}
	if w == nil || w.prefill != pv || w.decode != dv || w.prefillArgs != pArgs || w.decodeArgs != dArgs {
		if w != nil && len(w.cycles) > 0 {
			a.noteModelForgottenLocked(in.Namespace, in.ModelID, w, learn.ByArguments)
		}
		w = &modelWindow{prefill: pv, decode: dv, prefillArgs: pArgs, decodeArgs: dArgs}
		a.models[key] = w
	}
	w.seen, w.observed, w.counts = now, a.cycle, map[learn.Reason]int64{}
	if a.classTable {
		w.notePodsLocked(in, now)
	}
	a.noteBelowBandLocked(w, in, now)
	c := whatif.FitCycleAcceptedAtMost(in, ownedRouter(router, a.keepsProcessing()), now, pv, dv, a.maxAcceptedFor(in.Namespace, in.ModelID))
	w.agg = a.v2AggChunked && pv == "" && dv != "" && c.Mixture.Aggregated
	if len(c.Mixture.Ranks) == 0 && len(c.Decode.Groups) == 0 && len(c.Decode.Output) == 0 {
		w.counts[modelIdle]++
	} else {
		// Admitted is a cycle kept: one closer than ModelCycleSpacing to
		// the last one kept is priced only.
		if n := len(w.cycles); n == 0 || c.At.Sub(w.cycles[n-1].At) >= ModelCycleSpacing {
			w.counts[modelAdmitted]++
			a.keepModelCycle(w, windowCycleKeeping(c, a.v2Structural || a.v2StructuralLevel, w.agg))
		}
	}
	w.trim(now)
	a.priceModelLocked(w, in, &c, now)
	due := !w.fitting && !now.Before(w.refitAt) && (len(w.cycles) > 0 || len(w.steps) > 0)
	return w, c, due
}

// trim drops what the window holds from before now less ModelWindow: a
// cycle, and a step whose anchor is (its last cycle, where the window of
// cycles drops it).
func (w *modelWindow) trim(now time.Time) {
	cut := 0
	for cut < len(w.cycles) && !w.cycles[cut].At.After(now.Add(-ModelWindow)) {
		cut++
	}
	cut = max(cut, len(w.cycles)-modelMaxCycles)
	if cut > 0 {
		w.cycles = slices.Delete(w.cycles, 0, cut)
	}
	cut = 0
	for cut < len(w.steps) && !w.steps[cut].At.After(now.Add(-ModelWindow)) {
		cut++
	}
	cut = max(cut, len(w.steps)-modelMaxSteps)
	if cut > 0 {
		w.steps = slices.Delete(w.steps, 0, cut)
	}
}

// unreadPair says the cycle's variant pair or engine argument tags are
// unread where the window's were read: a role whose variant is "" this
// cycle (none, or several during a migration), or an argument tag "" (the
// capacity record not read). A change between two read values starts the
// window again; a value going unread for a cycle does not.
func unreadPair(w *modelWindow, pv, dv, pArgs, dArgs string) bool {
	return (pv == "" && w.prefill != "") || (dv == "" && w.decode != "") ||
		(pArgs == "" && w.prefillArgs != "") || (dArgs == "" && w.decodeArgs != "")
}

// releaseUnobservedModelsLocked deletes the window of every model not
// observed for ModelReleaseAfter, filed as evicted: another model waits for
// its place. Callers hold a.mu.
func (a *Analyzer) releaseUnobservedModelsLocked(now time.Time) {
	for key, w := range a.models {
		if now.Sub(w.seen) <= ModelReleaseAfter {
			continue
		}
		if ns, model, ok := strings.Cut(key, "|"); ok {
			a.noteModelForgottenLocked(ns, model, w, learn.ByEvicted)
		}
		delete(a.models, key)
	}
}

// ownedRouter is a copy of r the window can keep: the caller's reading, and
// its buckets, stay the caller's, while a background refit reads the copy.
// The request-processing histogram is kept only with processing
// (SwitchV2RemainderSpread, the one fit mode that reads it); without, the
// copy holds none, whatever the caller's reading carried. Nil for nil.
func ownedRouter(r *domain.RouterLatency, processing bool) *domain.RouterLatency {
	if r == nil {
		return nil
	}
	c := *r
	c.TTFTBuckets = slices.Clone(r.TTFTBuckets)
	c.TPOTBuckets = slices.Clone(r.TPOTBuckets)
	c.FlowControlWaitBuckets = slices.Clone(r.FlowControlWaitBuckets)
	// The router-detail histograms are recorded and read by no fit: the
	// window keeps none, so it holds no reference to the caller's.
	c.InputTokenBuckets, c.CachedTokenBuckets, c.OutputTokenBuckets, c.PrefixPredictedBuckets = nil, nil, nil, nil
	c.ProcessingBuckets = nil
	if processing {
		c.ProcessingBuckets = slices.Clone(r.ProcessingBuckets)
	}
	return &c
}

// windowCycle is c as the window keeps it: the router's request-processing
// histogram once, as its router's buckets (ownedRouter), and not again as
// the mixture cycle's map, which costs twice the bytes. A refit's fit reads
// the buckets in its place (whatif.MixtureCyclesIn), one cycle's map at a
// time as it pools a step, so no refit holds the maps of the whole window.
// The cycle priced this cycle keeps its map.
//
// Nor does the window keep an aggregated rank's decode side
// (whatif.MixtureCycle.RankDecodes): only the aggregated model reads it,
// and that model has no slo switch (it is off here, and carrying it to the
// controller is tracked under #169). The cycle still says it is aggregated
// (whatif.MixtureCycle.Aggregated), so v2 refuses the window as before.
// And it keeps the computed-token, prompt and queue-time histograms as
// exact-sized buckets, not maps (whatif.MixtureCycle.Compact), which
// MixtureStepOf pools to the same step.
//
// It keeps the prefill pods' token rows (whatif.MixtureCycle.TokenRows)
// only where tokenRows says the structural TTFT reads them
// (SwitchV2Structural, SwitchV2StructuralLevel): off, the window holds what
// it held before it.
func windowCycle(c whatif.FitCycle, tokenRows bool) whatif.FitCycle {
	return windowCycleKeeping(c, tokenRows, false)
}

// windowCycleKeeping is windowCycle, keeping the aggregated ranks' decode
// side (whatif.MixtureCycle.RankDecodes) where rankDecodes says the
// aggregated chunked TTFT reads them (modelWindow.agg).
func windowCycleKeeping(c whatif.FitCycle, tokenRows, rankDecodes bool) whatif.FitCycle {
	c.Mixture.RouterProcessingHist = nil
	if !rankDecodes {
		c.Mixture.RankDecodes = nil
	}
	if !tokenRows {
		c.Mixture.TokenRows = nil
	}
	c.Mixture = c.Mixture.Compact()
	return c
}

// refitModel refits a model's two learners on a copy of its window, off the
// lock, and installs what passes; a refit that does not pass leaves the fit
// in use held for ModelHoldFor.
//
// Only a background refit, the controller's, is timed against
// ModelFitBudget. A foreground refit (WithModelRefits) is a replay's or a
// test's: its next refit is the cycle's now plus the refit interval, on the
// recording's clock alone, so that the same recording replayed twice refits
// on the same cycles however long each fit took on the host.
func (a *Analyzer) refitModel(namespace, modelID string, w *modelWindow, now time.Time) {
	a.mu.Lock()
	w.fitting = true
	cycles, steps, asSteps := slices.Clone(w.cycles), slices.Clone(w.steps), a.v2WindowEvidence
	pv, dv := w.prefill, w.decode
	prefillPods := w.lastPrefillPods
	agg := w.agg
	held := a.structuralHeld(w.ttft.fit)
	var sel *modelChoice
	if a.classTable {
		sel = choiceOf(whatif.SelectModels(classOf(pv, w.decodeRole, w.pods), "", "", a.modelTable()))
	}
	timed := a.modelRefitBackground
	a.mu.Unlock()

	var start time.Time
	if timed {
		start = time.Now()
	}
	if asSteps {
		steps = append(steps, openSteps(cycles, steps)...)
	}
	var tt whatif.MixtureWindowFit
	var tp whatif.TPOTWindowFit
	var defaultRatio [2]float64
	if agg {
		tt, tp, defaultRatio = a.fitAggModel(namespace, modelID, dv, cycles, steps, asSteps, held, sel)
	} else {
		tt, tp, defaultRatio = a.fitModel(namespace, modelID, pv, dv, cycles, steps, asSteps, held, sel)
	}
	overBudget := timed && time.Since(start) > ModelFitBudget

	a.mu.Lock()
	defer a.mu.Unlock()
	w.fitting = false
	w.refitAt = now.Add(a.modelRefitEvery)
	if overBudget {
		w.refitAt = now.Add(2 * a.modelRefitEvery)
		if w.counts != nil {
			w.counts[modelOverBudget]++
		}
	}
	if w.counts != nil {
		w.counts[modelRefitted]++
	}
	// A class the table holds no model for holds no fit: its figures are the
	// default model's from this refit on.
	var ttSel, tpSel whatif.ModelSelection
	ttNone, tpNone := false, false
	if sel != nil {
		ttSel, tpSel, ttNone, tpNone = sel.ttft, sel.tpot, !sel.ttftChose, !sel.tpotChose
	}
	w.ttft.last, w.ttft.lastSel = tt, ttSel
	switch {
	case sel != nil && sel.fellBack() && w.ttft.holdsChosen(sel.ttftFirst, now):
		// The chosen model abstained and its fallback priced: the chosen
		// model's fit in use is held, as it is without the switch, before
		// any fallback replaces it.
		w.ttft.held = true
	case tt.Abstained() == "" && a.heldOutPassesFor(tt.HeldOut):
		w.ttft.fit, w.ttft.fittedAt, w.ttft.prefill, w.ttft.held, w.ttft.sel = tt, now, prefillPods, false, ttSel
	case ttNone || w.ttft.fittedAt.IsZero() || now.Sub(w.ttft.fittedAt) > ModelHoldFor:
		w.ttft.fit, w.ttft.fittedAt, w.ttft.held, w.ttft.sel = tt, time.Time{}, false, ttSel
	default:
		w.ttft.held = true
	}
	w.tpot.last, w.tpot.lastSel, w.tpot.defaultRatio = tp, tpSel, defaultRatio
	switch {
	case tp.Abstained == "" && tpotFoldsPass(tp.Fitted.Report, a.v2EmptyGateAbstains):
		w.tpot.fit, w.tpot.fittedAt, w.tpot.held, w.tpot.sel = tp, now, false, tpSel
	case tpNone || w.tpot.fittedAt.IsZero() || now.Sub(w.tpot.fittedAt) > ModelHoldFor:
		w.tpot.fit, w.tpot.fittedAt, w.tpot.held, w.tpot.sel = tp, time.Time{}, false, tpSel
	default:
		w.tpot.held = true
	}
}

// SwitchV2NLLine is the replay switch for the TTFT learner fitting the
// variant v2nl-line (whatif.QueueRankMixtureNLLine,
// whatif.RankMixtureSwitches.NLLine) in place of v2, as the capacity
// planner fits its default TTFT (--experimental-ttft=v2nl-line). Off, as
// before, the learner fits v2. SwitchV2KVHold and SwitchV2RemainderSpread
// are the variant's two modes (whatif.RankMixtureSwitches KVHold and
// RemainderSpread; the planner's --rank-mixture-kv-hold and
// --rank-mixture-remainder-spread): the KV-deferral lines held at the fit
// window's rank utilization, and the router's remainder drawn from its
// request-processing histogram (collector.CollectPredictionLatency asks
// for it). The modes are the variant's, and the planner refuses them
// without it (whatifapi.TTFTModelOptions.Check), so a replay turns them on
// with SwitchV2NLLine; on without it they are accepted and inert, since
// only the variant's fit reads them. SwitchV2RemainderSpread also decides
// whether the router's processing histogram is asked for and kept
// (ReadsRouterProcessing, ownedRouter). All three off from the constructor; the planner's
// replay turns them on (learnreplay.PlannerSwitches).
const (
	SwitchV2NLLine          = "slo-v2-nl-line"
	SwitchV2KVHold          = "slo-v2-kv-hold"
	SwitchV2RemainderSpread = "slo-v2-remainder-spread"
)

// modelMixtureSwitches is the TTFT learner's fit switches with every slo
// switch off: v2 with the stratified service moments, as the capacity
// planner fits v2. The learner's switches (mixtureSwitches) set the rest;
// a shorter fit window has no slo switch. The aggregated model (Agg) and
// v2's identifiability rule for the spread (IdentSpread) are planner-only
// and off here: v2 refuses a window of aggregated pods
// (TestModelLearners_TheAggregatedModelIsOff), the rule is never set
// (TestModelLearners_TheIdentSpreadRuleIsOff), and carrying either to the
// controller is tracked under #169.
var modelMixtureSwitches = whatif.RankMixtureSwitches{Stratified: whatif.DefaultRankMixtureStratified}

// SwitchV2AggChunked is the replay switch for the TTFT learner fitting the
// aggregated model in its chunked-prefill step form on a model with no
// prefill role (whatif.RankMixtureSwitches Agg and AggChunked, issue #636):
// the window keeps the aggregated ranks' decode side, the fit prices on
// the aggregated pods, and the prefill ask is their count. The capacity
// planner fits the same model (--experimental-ttft=v2agg with
// --rank-mixture-agg-chunked). Off from the constructor, and off in the
// planner's replay too (learnreplay.PlannerSwitches,
// whatif.DefaultRankMixtureAggChunked): it failed its pre-registered DEV
// score, so it stays an off switch. The class table holds no aggregated TTFT
// model, so with SwitchClassTable on the aggregated cell stays classic.
const SwitchV2AggChunked = "slo-v2-agg-chunked"

// fitAggModel is fitModel for an aggregated window (modelWindow.agg): the
// TTFT learner fits the aggregated chunked form on the cycles, on the
// aggregated variant dv's engine flags, and the TPOT learner as fitModel
// fits it. The class table's aggregated cell (sel) holds no TTFT model, so
// with it the TTFT stays classic; kept steps carry no ranks' decode side,
// so a window of steps abstains.
func (a *Analyzer) fitAggModel(namespace, modelID, dv string, cycles []whatif.FitCycle, steps []whatif.FitStep, asSteps bool,
	held *whatif.StructuralCosts, sel *modelChoice) (tt whatif.MixtureWindowFit, tp whatif.TPOTWindowFit, defaultRatio [2]float64) {
	var chosen whatif.ModelSelection
	if sel != nil {
		chosen = sel.ttft
	}
	_, tp, defaultRatio = a.fitModel(namespace, modelID, "", dv, cycles, steps, asSteps, held, sel)
	if sel != nil {
		// fitModel's TTFT is a P/D fleet's, abstained with no prefill
		// variant: the aggregated fit below answers in its place.
		sel.ttft = chosen
	}
	defer func() {
		if r := recover(); r != nil {
			ctrl.Log.WithName("slo").Error(fmt.Errorf("panic: %v\n%s", r, debug.Stack()),
				"v2 aggregated TTFT: the refit failed; the fit in use is held", "namespace", namespace, "modelID", modelID)
			tt = whatif.MixtureWindowFit{Fitted: whatif.AbstainedRankMixture(fmt.Sprintf("the refit failed: %v", r))}
		}
	}()
	switch {
	case sel != nil && sel.ttft.Model != string(whatif.QueueRankMixtureAgg):
		tt = whatif.MixtureWindowFit{Fitted: whatif.AbstainedRankMixture(sel.ttft.Reason)}
	case asSteps:
		tt = whatif.MixtureWindowFit{Fitted: whatif.AbstainedRankMixture("the aggregated TTFT fits on the window's cycles; its kept steps carry no ranks' decode side")}
	default:
		sw := a.mixtureSwitches()
		sw.Agg, sw.AggChunked = true, true
		p := a.engineParams(namespace, modelID, dv)
		if e := whatif.AggEngineOf(p); e != nil {
			sw.Engine = *e
		}
		tt = a.fitMixtureWindow(cycles, ModelStep, p.PrefillSlots(), modelHeldOutTolerance, sw)
	}
	if sel != nil {
		sel.ttft = sel.ttft.Abstained(tt.Abstained())
	}
	return tt, tp, defaultRatio
}

// mixtureSwitches is the TTFT learner's fit switches: modelMixtureSwitches
// with the analyzer's v2 switches set (SwitchV2HeldOutFoldSpread,
// SwitchV2ShareLoadCurve, SwitchV2NLLine, SwitchV2KVHold,
// SwitchV2RemainderSpread, and v2's tail switches SwitchV2MeasuredShape,
// SwitchV2FitP90Closure and SwitchV2KVWaitMean, SwitchV2PerRequestSlope,
// SwitchV2SlowestPod and SwitchV2Structural and SwitchV2StructuralLevel,
// off from the constructor under #169). The planner
// fits the same struct from its own flags (whatifapi.TTFTModelOptions).
func (a *Analyzer) mixtureSwitches() whatif.RankMixtureSwitches {
	sw := modelMixtureSwitches
	sw.HeldOutFoldSpread, sw.ShareLoadCurve = a.v2HeldOutFoldSpread, a.v2ShareLoadCurve
	sw.NLLine, sw.KVHold, sw.RemainderSpread = a.v2NLLine, a.v2KVHold, a.v2RemainderSpread
	sw.MeasuredShape, sw.FitP90Closure = a.v2MeasuredShape, a.v2FitP90Closure
	sw.KVWaitMean = a.v2KVWaitMean
	sw.CoordinatorParts = a.v2CoordinatorParts
	sw.PerRequestSlope, sw.SlowestPod = a.v2PerRequestSlope, a.v2SlowestPod
	sw.Structural, sw.StructuralLevel = a.v2Structural, a.v2StructuralLevel
	return sw
}

// structuralHeld is the costs of fit, the TTFT learner's fit in use, as the
// structural TTFT holds them where a refit's window does not identify one
// (whatif.RankMixtureSwitches.StructuralHeld), as the model or as its level
// alone; nil where both switches are off or the fit has none.
func (a *Analyzer) structuralHeld(fit whatif.MixtureWindowFit) *whatif.StructuralCosts {
	if fit.Fitted == nil {
		return nil
	}
	s := fit.Fitted.M.Structural
	if !a.v2Structural {
		s = nil
	}
	if s == nil && a.v2StructuralLevel {
		s = fit.Fitted.M.StructuralLevel
	}
	if s == nil {
		return nil
	}
	c := s.Costs
	return &c
}

// fitModel fits a model's two learners on cycles, a copy of the window of
// the prefill variant pv and the decode variant dv, and reads the default
// model's R_q from the same window; with asSteps, on the window's steps
// (FitStepsOf), the default R_q on their anchors' router readings. held is
// the structural TTFT's costs to hold (structuralHeld), nil none. With sel
// (SwitchClassTable), each learner fits the model the class table chose, on
// the cycles or the steps alike, and sel is left saying how each priced
// (fitByClass). A panic in a fit core fails the refit, not the controller:
// it is logged and both fits abstain, so the fits in use are held as after
// any refit that does not pass.
func (a *Analyzer) fitModel(namespace, modelID, pv, dv string, cycles []whatif.FitCycle, steps []whatif.FitStep, asSteps bool,
	held *whatif.StructuralCosts, sel *modelChoice) (
	tt whatif.MixtureWindowFit, tp whatif.TPOTWindowFit, defaultRatio [2]float64) {
	defer func() {
		if r := recover(); r != nil {
			ctrl.Log.WithName("slo").Error(fmt.Errorf("panic: %v\n%s", r, debug.Stack()),
				"v2 latency models: the refit failed; the fits in use are held", "namespace", namespace, "modelID", modelID)
			why := fmt.Sprintf("the refit failed: %v", r)
			tt = whatif.MixtureWindowFit{Fitted: whatif.AbstainedRankMixture(why)}
			tp = whatif.TPOTWindowFit{Abstained: why}
			defaultRatio = [2]float64{}
			if sel != nil {
				sel.ttft, sel.tpot = sel.ttft.Abstained(why), sel.tpot.Abstained(why)
			}
		}
	}()
	sw := a.mixtureSwitches()
	sw.StructuralHeld = held
	switch {
	case pv == "":
		tt = whatif.MixtureWindowFit{Fitted: whatif.AbstainedRankMixture("the model has not one prefill variant")}
		if sel != nil {
			sel.ttft = sel.ttft.Abstained(tt.Abstained())
		}
	case sel != nil:
		tt, sel.ttft = a.fitByClass(a.ttftFitOf(cycles, steps, asSteps, a.engineParams(namespace, modelID, pv).PrefillSlots()), sel.ttft)
	case asSteps:
		tt = whatif.FitMixtureWindowSteps(steps, a.engineParams(namespace, modelID, pv).PrefillSlots(), modelHeldOutTolerance, sw)
	default:
		tt = a.fitMixtureWindow(cycles, ModelStep, a.engineParams(namespace, modelID, pv).PrefillSlots(), modelHeldOutTolerance, sw)
	}
	tpotModel := whatif.TPOTRenewalLognormal
	if sel != nil {
		tpotModel = sel.tpot.Model
	}
	switch {
	case dv == "":
		tp = whatif.TPOTWindowFit{Abstained: "the model has not one decode variant"}
		if sel != nil {
			sel.tpot = sel.tpot.Abstained(tp.Abstained)
		}
	case tpotModel == "":
		// The class table chose the classic model: no distribution is fitted.
		tp = whatif.TPOTWindowFit{Abstained: sel.tpot.Reason}
	default:
		slots, spec := a.engineParams(namespace, modelID, dv).DecodeSlots()
		if asSteps {
			tp = whatif.FitTPOTWindowSteps(steps, slots, spec, tpotModel, 0)
		} else {
			tp = a.fitTPOTWindow(cycles, ModelStep, slots, spec, tpotModel, 0)
		}
		if sel != nil {
			sel.tpot = sel.tpot.Abstained(tp.Abstained)
		}
	}
	var windows []whatif.TPOTWindow
	if asSteps {
		windows = whatif.RouterTPOTWindowsOf(steps)
	} else {
		for i := range cycles {
			if tw, ok := whatif.TPOTWindowOf(cycles[i].Router); ok {
				windows = append(windows, tw)
			}
		}
	}
	for i, q := range []float64{0.9, 0.95} {
		if r, _, u := whatif.TPOTRatioFromWindows(windows, q); u == nil {
			defaultRatio[i] = r.Value
		}
	}
	return tt, tp, defaultRatio
}

// priceModelLocked prices the cycle c with the fits in use: the v2 TTFT at
// the cycle's rate and serving prefill pods (mean, p90, p95, and the
// objective's percentile), the prefill ask at the TTFT target, and each
// objective's coverage. Callers hold a.mu.
func (a *Analyzer) priceModelLocked(w *modelWindow, in domain.AnalyzerInput, c *whatif.FitCycle, now time.Time) {
	w.now = modelFigures{ttftReason: constants.SLOModelPriced, tpotReason: constants.SLOModelPriced}
	pods := servingPods(in.ReplicaMetrics, w.ttftVariant())
	w.lastPrefillPods = pods
	tt := &w.ttft
	span := w.span()
	switch {
	case w.ttftVariant() == "":
		w.now.ttftReason = constants.SLOModelAbstained
	case w.agg && tt.fittedAt.IsZero():
		// The aggregated chunked TTFT's window minimum is in data terms
		// (whatif.MinAggFitSteps), not hours: an unfitted one abstained.
		w.now.ttftReason = constants.SLOModelAbstained
	case tt.fittedAt.IsZero() && span < whatif.MinSpreadFitWindow:
		w.now.ttftReason = constants.SLOModelWindowShort
	case tt.fittedAt.IsZero():
		w.now.ttftReason = constants.SLOModelAbstained
	case pods < 1 || tt.prefill < 1:
		w.now.ttftReason = constants.SLOModelAbstained
	default:
		target, q := ttftObjective(in.Config)
		p := &w.priced
		if p.at.IsZero() || now.Sub(p.at) >= ModelPriceEvery || !p.fitAt.Equal(tt.fittedAt) || p.pods != pods ||
			p.q != q || p.target != target {
			*p = a.priceModel(tt, cycleRate(c), pods, q, target)
			p.at, p.fitAt = now, tt.fittedAt
		}
		if !p.ok {
			w.now.ttftReason = constants.SLOModelAbstained
			break
		}
		w.now.ttft, w.now.ask, w.now.askOK = p.ttft, p.ask, p.askOK
	}
	switch {
	case w.decode == "":
		w.now.tpotReason = constants.SLOModelAbstained
	case w.tpot.fittedAt.IsZero() && span < whatif.MinTPOTDistFitSteps*ModelStep:
		w.now.tpotReason = constants.SLOModelWindowShort
	case w.tpot.fittedAt.IsZero():
		w.now.tpotReason = constants.SLOModelAbstained
	}
}

// ttftVariant is the variant whose pods the v2 TTFT is priced on: the
// prefill variant, or, on an aggregated window priced by the aggregated
// chunked TTFT (agg), the aggregated pods' variant.
func (w *modelWindow) ttftVariant() string {
	if w.agg {
		return w.decode
	}
	return w.prefill
}

// span is the time the window's cycles cover.
func (w *modelWindow) span() time.Duration {
	first, last, ok := w.extent()
	if !ok {
		return 0
	}
	return last.Sub(first)
}

// extent is the window's first and last cycle's times; false with none.
func (w *modelWindow) extent() (first, last time.Time, ok bool) {
	switch {
	case len(w.steps) > 0:
		first, last = w.steps[0].First, w.steps[len(w.steps)-1].At
	case len(w.cycles) > 0:
		first, last = w.cycles[0].At, w.cycles[0].At
	default:
		return time.Time{}, time.Time{}, false
	}
	if n := len(w.cycles); n > 0 && w.cycles[n-1].At.After(last) {
		last = w.cycles[n-1].At
	}
	return first, last, true
}

// cycleCount is the cycles the window holds, those its steps were cut from
// included.
func (w *modelWindow) cycleCount() int {
	if len(w.steps) == 0 {
		return len(w.cycles)
	}
	n := 0
	for i := range w.steps {
		n += w.steps[i].Cycles
	}
	return n + len(cyclesAfter(w.cycles, w.steps[len(w.steps)-1].Start))
}

// percentileStatistic is the statistic label of the percentile q, a share:
// "p" and its percent, as the objective's own reading names it.
func percentileStatistic(q float64) string {
	return "p" + strconv.Itoa(int(q*100+0.5))
}

// ttftObjective is the TTFT target, seconds, and its percentile as a share,
// of the model's policy; 0 and 0 with none.
func ttftObjective(c domain.AnalyzerConfig) (target, q float64) {
	cfg, _ := c.(*config.ScalingPolicy)
	if cfg == nil || cfg.SLO == nil || cfg.SLO.TTFT == nil {
		return 0, 0
	}
	return cfg.SLO.TTFT.Target.Seconds(), float64(cfg.SLO.TTFTPercentile()) / 100
}

// priceModel prices the v2 TTFT at rate on pods serving prefill pods: the
// mean, p90 and p95 and the q percentile from one set of draws, and, with a
// target, the prefill ask (modelPrefillAsk) from the q percentile priced.
func (a *Analyzer) priceModel(tt *ttftLearner, rate float64, pods int, q, target float64) modelPricing {
	p := modelPricing{pods: pods, q: q, target: target}
	qs := []float64{0.9, 0.95}
	if q > 0 {
		qs = append(qs, q)
	}
	mean, quant, ok := tt.fit.Price(rate, float64(tt.prefill)/float64(pods), qs...)
	if !ok {
		return p
	}
	p.ok = true
	p.ttft = map[string]float64{constants.SLOStatisticMean: mean, constants.SLOStatisticP90: quant[0],
		constants.SLOStatisticP95: quant[1]}
	if q > 0 {
		// The objective's percentile, named as the default model's figure
		// at it is.
		p.ttft[percentileStatistic(q)] = quant[2]
	}
	if q > 0 && target > 0 {
		p.ask, p.askOK = a.modelPrefillAsk(tt, rate, pods, q, target, quant[2])
	}
	return p
}

// modelPrefillAsk is the least serving prefill pods, from one to
// maxPrefillAskFactor times the serving ones, at which the v2 TTFT model
// prices the q percentile at rate under target; false where none does.
// atPods is the q percentile at the serving pods, priced already. The TTFT
// falls as pods are added (each takes a smaller share of the rate), so the
// count is searched from the serving pods: by bisection below them where
// they meet the target, one by one above them where they do not (an ask is
// mostly a pod or two over the pods serving), so few fleet sizes are priced.
func (a *Analyzer) modelPrefillAsk(tt *ttftLearner, rate float64, pods int, q, target, atPods float64) (int, bool) {
	meets := func(n int) bool {
		if n == pods {
			return atPods <= target
		}
		_, v, ok := tt.fit.Price(rate, float64(tt.prefill)/float64(n), q)
		return ok && v[0] <= target
	}
	if meets(pods) {
		return sort.Search(pods-1, func(i int) bool { return meets(i + 1) }) + 1, true
	}
	for n := pods + 1; n <= maxPrefillAskFactor*pods; n++ {
		if meets(n) {
			return n, true
		}
	}
	return 0, false
}

// noteModelForgottenLocked files the model's v2 learners as forgotten, by
// by. Callers hold a.mu.
func (a *Analyzer) noteModelForgottenLocked(namespace, modelID string, w *modelWindow, by learn.By) {
	if !a.itlFilesReports {
		return
	}
	key := reportModel(namespace, modelID)
	for _, name := range []string{learn.TTFTMixture, learn.TPOTDistribution} {
		variant := w.prefill
		if name == learn.TPOTDistribution {
			variant = w.decode
		}
		a.forgottenReports = append(a.forgottenReports, learn.Report{Learner: name, Namespace: namespace, ModelID: modelID,
			Variant: variant, Forgotten: []learn.Forgotten{{Key: key, By: by}}})
	}
}

// modelReportsLocked is the v2 learners' reports of one model's cycle.
// Callers hold a.mu.
func (a *Analyzer) modelReportsLocked(namespace, modelID string, w *modelWindow) []learn.Report {
	key := reportModel(namespace, modelID)
	_, last, _ := w.extent()
	report := func(name, variant, role string, fitted time.Time, held bool) learn.Report {
		r := learn.Report{Learner: name, Namespace: namespace, ModelID: modelID, Variant: variant, Role: role,
			Counts: maps.Clone(w.counts), Samples: w.cycleCount(), LastAdmitted: last, Writes: w.counts[modelAdmitted],
			Source: modelSourceNone}
		switch {
		case fitted.IsZero():
		case held:
			r.PricingKey, r.Source = key, modelSourceHeld
			r.Counts[modelHeld]++
		default:
			r.PricingKey, r.Source = key, modelSourceFitted
		}
		return r
	}
	return []learn.Report{
		report(learn.TTFTMixture, w.prefill, domain.RolePrefill, w.ttft.fittedAt, w.ttft.held),
		report(learn.TPOTDistribution, w.decode, domain.RoleDecode, w.tpot.fittedAt, w.tpot.held),
	}
}

// ModelPrefillAsk is the v2 TTFT model's prefill ask for a model this cycle,
// false where the model was not observed this cycle or the model asks for
// none. The engine publishes it as a would-be figure only.
func (a *Analyzer) ModelPrefillAsk(namespace, modelID string) (ModelPrefillAsk, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.models[reportModel(namespace, modelID)]
	if w == nil || w.observed != a.cycle || !w.now.askOK {
		return ModelPrefillAsk{}, false
	}
	return ModelPrefillAsk{Variant: w.ttftVariant(), Pods: w.now.ask}, true
}

// ModelFit is a model's v2 learners' last refit, as RefitModel returns it:
// the variant pair the window reads, the serving prefill pods the TTFT fit
// was taken at, and each fit, passed or not. With SwitchClassTable, TTFTModel
// and TPOTModel are the models the class table chose for each fit, as they
// priced, and Class the class they were chosen for; zero without.
type ModelFit struct {
	Prefill, Decode      string
	PrefillPods          int
	Cycles               int
	TTFT                 whatif.MixtureWindowFit
	TPOT                 whatif.TPOTWindowFit
	TTFTModel, TPOTModel whatif.ModelSelection
	Class                whatif.ModelClass
}

// RefitModel refits a model's v2 learners now, on the window as it stands,
// and returns what the refit fitted; false for a model never observed. The
// engine never calls it (the learners refit every ModelRefitEvery): the
// planner parity test does, to compare the learners' fit at a cycle with the
// capacity planner's on the same cycles.
func (a *Analyzer) RefitModel(namespace, modelID string) (ModelFit, bool) {
	a.mu.Lock()
	w := a.models[reportModel(namespace, modelID)]
	a.mu.Unlock()
	if w == nil {
		return ModelFit{}, false
	}
	a.refitModel(namespace, modelID, w, a.now())
	a.mu.Lock()
	defer a.mu.Unlock()
	fit := ModelFit{Prefill: w.prefill, Decode: w.decode, PrefillPods: w.lastPrefillPods, Cycles: w.cycleCount(),
		TTFT: w.ttft.last, TPOT: w.tpot.last, TTFTModel: w.ttft.lastSel, TPOTModel: w.tpot.lastSel}
	if a.classTable {
		fit.Class = classOf(w.prefill, w.decodeRole, w.pods)
	}
	return fit, true
}

// WithModelRefits sets how often the v2 learners refit, ModelRefitEvery
// from the constructor, and whether a refit runs in the background (the
// constructor's) or inside ObserveModelInputs. Their steps stay ModelStep
// long whatever it is. A replay that refits at the one cycle it reads
// (learnreplay.ModelV2At) sets it past the recording, in the foreground, so
// as not to fit every half hour of a day it never reads; tests run refits in
// the foreground to read their outcome on the same cycle. A foreground
// refit is not timed against ModelFitBudget (refitModel): a replay's refits
// fall on the recording's clock, never on the host's speed.
func (a *Analyzer) WithModelRefits(every time.Duration, background bool) *Analyzer {
	a.modelRefitEvery, a.modelRefitBackground = every, background
	return a
}

// startModelRefit runs a model's due refit: in the background, one model at
// a time (a model due while another refits waits for a later cycle), or in
// the foreground. It reports whether the refit ran in the foreground, so
// that the caller prices the cycle again with what it fitted.
func (a *Analyzer) startModelRefit(namespace, modelID string, w *modelWindow, now time.Time) bool {
	if !a.modelRefitBackground {
		a.refitModel(namespace, modelID, w, now)
		return true
	}
	a.mu.Lock()
	if a.modelRefitting {
		a.mu.Unlock()
		return false
	}
	a.modelRefitting = true
	w.fitting = true
	a.mu.Unlock()
	go func() {
		defer func() {
			a.mu.Lock()
			a.modelRefitting = false
			a.mu.Unlock()
		}()
		a.refitModel(namespace, modelID, w, now)
	}()
	return false
}
