package slo

import (
	"context"
	"maps"
	"slices"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/metrics"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// The analyzer's recorder (docs/proposals/analyzer-learner.md, 2.4): each
// exported method the engine calls records the call and what it returned, and
// does the unexported method of the same name. With recording off (a nil
// recorder) each wrapper is one nil test and the call.

// The kinds of event this analyzer records.
const (
	KindAnalyze             = "slo.Analyze"
	KindEvictStale          = "slo.EvictStale"
	KindBeginCycle          = "slo.BeginCycle"
	KindNoteVariantsPresent = "slo.NoteVariantsPresent"
	KindForgetVariant       = "slo.ForgetVariant"
)

// judged is what one Analyze read from the router and published, beside its
// result.
type judged struct {
	// Latency is what the router returned; RouterCalled is whether it was
	// asked at all (a policy with no objective does not ask).
	Latency      *domain.RouterLatency
	RouterCalled bool
	// Published is the snapshot handed to metrics.PublishSLO: the judged
	// objectives and each variant's pricing, an output like the result.
	Published metrics.SLOModelSnapshot
}

// AnalyzeEvent is one Analyze: its input, the capacity records it read, the
// router latency it was served, and what it returned and published. Written
// whether or not it erred.
type AnalyzeEvent struct {
	// Input is a learnrec.Input, the rows raw.
	Input learnrec.Raw
	// Records is each variant's capacity.Record before Analyze read it, by
	// variant name (a map[string]*capacity.Record). The analyzer reads only
	// their EngineParams.
	Records learnrec.Raw
	// RouterCalled is whether Analyze asked the router; RouterLatency is
	// what it answered, which a replay serves back instead of a query.
	RouterCalled  bool
	RouterLatency *domain.RouterLatency
	// Result is the result without AnalyzedAt; Published the SLO snapshot it
	// published; Error the error, if any.
	Result    *domain.AnalyzerResult
	Published *metrics.SLOModelSnapshot
	Error     string
}

// EvictStaleEvent is EvictStale's argument and what it evicted.
type EvictStaleEvent struct {
	Now     time.Time
	Evicted Evicted
}

// PresentEvent is NoteVariantsPresent's arguments.
type PresentEvent struct {
	Namespace, ModelID string
	Variants           []string
}

// ForgetVariantEvent is ForgetVariant's arguments and how many entries it
// dropped.
type ForgetVariantEvent struct {
	Namespace, ModelID, Variant string
	Dropped                     int
}

// WithRecorder records the analyzer's calls to rec; nil turns recording off.
// Call it before the analyzer is used.
func (a *Analyzer) WithRecorder(rec *learnrec.Recorder) *Analyzer {
	a.rec = rec
	return a
}

// SlopeHoldFor reports how long a line's slope may be held (WithSlopeHoldFor).
func (a *Analyzer) SlopeHoldFor() time.Duration { return a.slopeHoldFor }

// SetSwitchesForReplay sets the package's replay switches by name: the test
// seam a replay drives one named change through (analyzer-learner.md, 2.5).
// The switches are SwitchBatchCapAdmission, SwitchBatchCapPerRank,
// SwitchCapAtStepBudget, SwitchPlannerKVTier,
// SwitchITLReadsSettle, SwitchITLWaitsAfterRestart,
// SwitchITLKeepsSettleThroughMissingRow, SwitchITLReadsFinitePodMean,
// SwitchITLRestartUnderName, SwitchITLIdleOnEvidence and
// SwitchITLForgetReachesTheLine, SwitchITLOneSidedAtCap, SwitchTTFTPrice,
// SwitchTTFTMeasuredSpread, SwitchTTFTMeasuredTransfer, SwitchTTFTPullWork,
// SwitchTTFTPrefixAttention, SwitchTTFTComputedHit, SwitchTTFTTierLoad,
// SwitchTTFTFallbackBand, SwitchTTFTFallbackBelowFloor, SwitchAlwaysAnswer,
// SwitchTTFTTierKVWait, SwitchTTFTPSByEngine, SwitchTTFTCachedTokenCost,
// SwitchTTFTProcessorSharing,
// SwitchTTFTRouterWait, SwitchTTFTRouterWaitInPrefill, SwitchTTFTPSOnsets,
// SwitchTTFTDecodeGateCharge, SwitchGateFormA, SwitchGateFormAPrime,
// SwitchGateFormAConcurrency, SwitchGateFormB1, SwitchGateFormB3,
// SwitchTTFTImbalanceAcrossCounts,
// SwitchTTFTLowLoadDecodeTTFT, SwitchTTFTHopUnqueued, SwitchTTFTHopWindowMeans,
// SwitchTTFTStreamSplit, SwitchTTFTSizesDecode,
// SwitchTTFTDecodeSpeculatingHeld, SwitchTTFTJointInputs,
// SwitchTTFTPromptSupport, SwitchTTFTChunkedTailPS, SwitchTTFTPrefillQueueTail,
// SwitchTTFTPrefillV3,
// SwitchSpecAcceptedAtMostK, SwitchTPOTAnalyticTail,
// SwitchKVPerRequestOutputDispersion, SwitchV2Inputs,
// SwitchV2EmptyGateAbstains, SwitchV2HeldOutFoldSpread, SwitchV2ShareLoadCurve,
// SwitchLatencyEstimates,
// SwitchV2NLLine, SwitchV2KVHold, SwitchV2RemainderSpread,
// SwitchClassTable, SwitchV2WindowEvidence, SwitchTPOTBelowBand,
// SwitchOnlineLatency, SwitchV2MeasuredShape, SwitchV2FitP90Closure, SwitchV2KVWaitMean,
// SwitchV2PerRequestSlope, SwitchV2SlowestPod, SwitchV2Structural and
// SwitchV2StructuralLevel and SwitchV2AggChunked; a name it
// does not know is an error, and sets nothing. Never called on a production
// path; a test holds that.
func (a *Analyzer) SetSwitchesForReplay(switches map[string]bool) error {
	rest := maps.Clone(switches)
	fields := a.switchFields()
	for name := range fields {
		delete(rest, name)
	}
	if err := learnrec.UnknownSwitches("slo", rest); err != nil {
		return err
	}
	for name, on := range switches {
		*fields[name] = on
	}
	return nil
}

// SwitchValues is each replay switch by name, and whether it is on.
// Read only; the engine's tests read what LLMSM_ANALYZER_SWITCHES set.
func (a *Analyzer) SwitchValues() map[string]bool {
	fields := a.switchFields()
	on := make(map[string]bool, len(fields))
	for name, f := range fields {
		on[name] = *f
	}
	return on
}

// switchFields is each replay switch by name, and the field it sets.
func (a *Analyzer) switchFields() map[string]*bool {
	return map[string]*bool{
		SwitchBatchCapAdmission: &a.batchCapAdmission,
		SwitchBatchCapPerRank:   &a.batchCapPerRank,
		// Issue llm-d-incubation/llm-d-scaling-manager#302: the price's cap
		// held to the step budget's batch. Off from the constructor.
		SwitchCapAtStepBudget: &a.capAtStepBudget,
		// Shared knee, step 4: the CPU KV tier's hit at the rate priced
		// lowers the prefill knee (kv_tier.go). Off from the constructor.
		SwitchPlannerKVTier: &a.plannerKVTier,

		// Learner PR 4a: the line on the settle tracker (settle.go).
		SwitchITLReadsSettle:                  &a.itlReadsSettle,
		SwitchITLWaitsAfterRestart:            &a.itlWaitsAfterRestart,
		SwitchITLKeepsSettleThroughMissingRow: &a.itlKeepsSettle,
		SwitchITLReadsFinitePodMean:           &a.itlFiniteOnly,
		SwitchITLRestartUnderName:             &a.itlRestartUnderName,
		SwitchITLIdleOnEvidence:               &a.itlIdleOnEvidence,

		// Issue ev-shindin/llm-scaling-manager#459: a long gap on the analyzer's own tracker is
		// first-seen, whenever EvictStale ran (settle.go).
		SwitchITLLongGapFirstSeen: &a.itlLongGapFirstSeen,

		// Issue ev-shindin/llm-scaling-manager#511: the own tracker's first sighting is one observation,
		// backdated (settle.go).
		SwitchITLOwnSettleBackdates: &a.itlOwnBackdate,

		// Issue ev-shindin/llm-scaling-manager#495: the line's reports and learner-write (learner.go).
		SwitchITLFilesReports: &a.itlFilesReports,

		// Issue ev-shindin/llm-scaling-manager#481: no rows for the line in a rollout (rollout.go).
		SwitchITLRolloutGuard: &a.itlRolloutGuard,

		// Issue ev-shindin/llm-scaling-manager#431: the forget-learned-state annotation reaches the line
		// (forget.go).
		SwitchITLForgetReachesTheLine: &a.itlForgetReachesLine,

		// Issue ev-shindin/llm-scaling-manager#467: the line priced one-sided at the sequence cap while B
		// is unlearned (one_sided.go).
		SwitchITLOneSidedAtCap: &a.itlOneSidedAtCap,

		// The ITL line's tier latch (issue ev-shindin/llm-scaling-manager#495).
		SwitchITLTierHysteresis: &a.itlTierHysteresis,

		// S1: each prefill variant priced against the TTFT target, in shadow
		// (ttft.go).
		SwitchTTFTPrice:            &a.ttftPrice,
		SwitchTTFTMeasuredSpread:   &a.ttftMeasuredSpread,
		SwitchTTFTPromptSupport:    &a.ttftPromptSupport,
		SwitchTTFTChunkedTailPS:    &a.ttftChunkedTailPS,
		SwitchTTFTPrefillQueueTail: &a.ttftPrefillQueueTail,
		SwitchTTFTPrefillV3:        &a.ttftPrefillV3,
		SwitchTTFTMeasuredTransfer: &a.ttftMeasuredTransfer,
		SwitchTTFTQuietTransfer:    &a.ttftQuietTransfer,
		// The KV pull's work, not its stretched time, from each decode row
		// (ttft.go; issue llm-d-incubation/llm-d-scaling-manager#301).
		SwitchTTFTPullWork: &a.ttftPullWork,
		// A prefix hit's cost in the planner, planner-only (ttft.go).
		SwitchTTFTPrefixAttention: &a.ttftPrefixAttention,
		// A stated prompt netted by the computed-token hit, planner-only
		// (ttft.go).
		SwitchTTFTComputedHit: &a.ttftComputedHit,
		// A cached token's load from a tier outside the GPU, and the
		// attention over every tier's cached context, planner-only
		// (ttft.go).
		SwitchTTFTTierLoad: &a.ttftTierLoad,
		// The TTFT fallback with a band where the model refuses for want of
		// V_P or a (ttft.go).
		SwitchTTFTFallbackBand: &a.ttftFallbackBand,
		// The TTFT fallback in place of TargetBelowFloor on a lower bound of
		// V_P (ttft.go).
		SwitchTTFTFallbackBelowFloor: &a.ttftFallbackBelowFloor,
		// A refused rate answered at its band's safe edge, planner-only
		// (ttft.go).
		SwitchAlwaysAnswer: &a.alwaysAnswer,
		// The engine's measured wait for a cached KV in place of the
		// transfer's seconds, planner-only (ttft.go).
		SwitchTTFTTierKVWait: &a.ttftTierKVWait,
		// The prefill queue priced as processor sharing where the engine
		// shares its steps, planner-only (ttft.go).
		SwitchTTFTPSByEngine: &a.ttftPSByEngine,
		// A cached prompt token's fitted cost, planner-only (ttft.go).
		SwitchTTFTCachedTokenCost: &a.ttftCachedTokenCost,
		// The decode term of a TTFT on a decode line (ttft.go).
		SwitchTTFTDecodeTerm: &a.ttftDecodeTerm,
		// The prefill pod and the KV pull as processor-sharing stages
		// (ttft.go).
		SwitchTTFTProcessorSharing: &a.ttftProcessorSharing,
		// The router's flow-control wait in the processor-sharing prefill
		// stage, experimental and off by default (ttft.go).
		SwitchTTFTRouterWait: &a.ttftRouterWait,
		// The router's wait taken as inside the prefill price, the
		// planner's default --router-wait-in-prefill; off from the
		// constructor (ttft.go, issue
		// llm-d-incubation/llm-d-scaling-manager#367).
		SwitchTTFTRouterWaitInPrefill: &a.ttftRouterWaitInPrefill,
		// The prefill onset on the processor-sharing stage, and the decode
		// gate's closed share charged to the published rate, both off by
		// default (ttft.go).
		SwitchTTFTPSOnsets:         &a.ttftPSOnsets,
		SwitchTTFTDecodeGateCharge: &a.ttftDecodeGateCharge,
		// The decode stage's gate priced by the form the router's gate
		// picks, one switch a form, off by default (ttft_gate_form.go).
		SwitchGateFormA:            &a.gateForms.a,
		SwitchGateFormAPrime:       &a.gateForms.aPrime,
		SwitchGateFormAConcurrency: &a.gateForms.aConcurrency,
		SwitchGateFormB1:           &a.gateForms.b1,
		SwitchGateFormB3:           &a.gateForms.b3,
		// f at an unlearned prefill pod count read across counts, off by
		// default (ttft_fleet.go, llm-d-incubation/llm-d-scaling-manager#169).
		SwitchTTFTImbalanceAcrossCounts: &a.ttftImbalanceAcrossCounts,
		// The decode engine's TTFT read off its calm cycles, off by default
		// (ttft_fleet.go, llm-d-incubation/llm-d-scaling-manager#169).
		SwitchTTFTLowLoadDecodeTTFT: &a.ttftLowLoadDecodeTTFT,
		// The router hop read off windows whose prefill pods held no queue,
		// off by default (ttft.go, llm-d-incubation/llm-d-scaling-manager#281).
		SwitchTTFTHopUnqueued: &a.ttftHopUnqueued,
		// A speculating decode row held for D, planner-only, off by default
		// (ttft.go).
		SwitchTTFTDecodeSpeculatingHeld: &a.ttftDecodeSpeculatingHeld,
		// A decode row's accepted drafts per step read against k where the
		// v2 TPOT model reads it, a row over k withheld, off by default
		// (spec_accepted.go).
		SwitchSpecAcceptedAtMostK: &a.specAcceptedAtMostK,
		// A TPOT percentile objective priced on the analytic decode tail
		// (tpot_analytic_tail.go). Off from the constructor.
		SwitchTPOTAnalyticTail: &a.tpotAnalyticTail,
		// The router hop read on its windows' means, planner-only, off by
		// default (ttft.go).
		SwitchTTFTHopWindowMeans: &a.ttftHopWindowMeans,
		// The non-streamed requests priced apart from the TTFT, planner-only,
		// off by default (ttft.go).
		SwitchTTFTStreamSplit: &a.ttftStreamSplit,
		// A prefill variant sized on TTFT, the joint a₀ where P1 refused a,
		// off by default (ttft_prefill_ask.go,
		// llm-d-incubation/llm-d-scaling-manager#131).
		SwitchTTFTSizesPrefill: &a.ttftSizesPrefill,
		// The analyzer sizes beside saturation, on from the constructor
		// (sizes.go).
		SwitchSLOSizes: &a.sloSizes,
		// Each role sized from its own side of the TTFT target, the split
		// by GPU cost, off by default (ttft_role_sizing.go).
		SwitchTTFTSizesDecode: &a.ttftSizesDecode,
		// J1: the joint prefill and decode model's inputs, in shadow
		// (ttft_joint.go).
		SwitchTTFTJointInputs: &a.ttftJointInputs,
		// Issue llm-d-incubation/llm-d-scaling-manager#440: the v2 latency
		// models' inputs and coverage (model_inputs.go). Off from the
		// constructor.
		SwitchV2Inputs: &a.v2Inputs,
		// The v2 learners' gates: a gate that scored no step abstains, and
		// the TTFT folds' spread is calibrated inside each fold
		// (model_learners.go). Off from the constructor.
		SwitchV2EmptyGateAbstains: &a.v2EmptyGateAbstains,
		SwitchV2HeldOutFoldSpread: &a.v2HeldOutFoldSpread,
		// v2's tail: the measured shape and the fit window's p90 closure
		// (model_learners.go). Off from the constructor.
		SwitchV2MeasuredShape: &a.v2MeasuredShape,
		SwitchV2FitP90Closure: &a.v2FitP90Closure,
		SwitchV2KVWaitMean:    &a.v2KVWaitMean,
		// v2nl-line's TTFT behind a coordinator, step by step
		// (model_learners.go). Off from the constructor.
		SwitchV2CoordinatorParts: &a.v2CoordinatorParts,
		// v2's per-request slope and slowest pod (model_learners.go). Off
		// from the constructor.
		SwitchV2PerRequestSlope: &a.v2PerRequestSlope,
		SwitchV2SlowestPod:      &a.v2SlowestPod,
		// v2's structural TTFT (model_learners.go). Off from the
		// constructor.
		SwitchV2Structural: &a.v2Structural,
		// v2 at the structural TTFT's level (model_learners.go). Off from
		// the constructor.
		SwitchV2StructuralLevel: &a.v2StructuralLevel,
		// The aggregated chunked TTFT (model_learners.go). Off from the
		// constructor.
		SwitchV2AggChunked: &a.v2AggChunked,
		// v2's share profile at the load asked (model_learners.go). Off
		// from the constructor.
		SwitchV2ShareLoadCurve: &a.v2ShareLoadCurve,
		// The capacity planner's latency estimates beside a refused figure
		// (latency_estimates.go). Off from the constructor.
		SwitchLatencyEstimates: &a.latencyEstimates,
		// The planner's default TTFT recipe in the v2 TTFT learner: the
		// variant v2nl-line and its two modes (model_learners.go). Off from
		// the constructor.
		SwitchV2NLLine:          &a.v2NLLine,
		SwitchV2KVHold:          &a.v2KVHold,
		SwitchV2RemainderSpread: &a.v2RemainderSpread,
		// The planner's class table in the v2 learners: the models each
		// class earns, and the chain (model_class_table.go). Off from the
		// constructor.
		SwitchClassTable: &a.classTable,
		// The v2 windows kept as steps, and across a restart
		// (model_window_evidence.go). Off from the constructor.
		SwitchV2WindowEvidence: &a.v2WindowEvidence,
		// The TPOT mean read as the capacity planner reads it, through the
		// floor below the band (tpot_mean.go, #169 item 3). Off from the
		// constructor.
		SwitchTPOTBelowBand: &a.tpotBelowBand,
		// The online latency learner: a figure at the running fleet every
		// cycle, and an ask where the analyzer's own model left a variant
		// no-data (latency_online.go). Off from the constructor.
		SwitchOnlineLatency: &a.onlineLatency,

		// Issue ev-shindin/llm-scaling-manager#276: the spread of output lengths in the KV per request
		// (output_dispersion.go).
		SwitchKVPerRequestOutputDispersion: &a.kvOutputDispersion,
	}
}

// ReplaySwitchNames is every name SetSwitchesForReplay accepts, sorted: the
// switch runs hold each to a row (analyzer-learner.md, 2.5). A test seam,
// like SetSwitchesForReplay; nothing on a production path calls it, and a
// test holds that.
func ReplaySwitchNames() []string {
	return slices.Sorted(maps.Keys((&Analyzer{}).switchFields()))
}

// Analyze implements domain.Analyzer (analyze), and records the call.
func (a *Analyzer) Analyze(ctx context.Context, input domain.AnalyzerInput) (*domain.AnalyzerResult, error) {
	if !a.rec.Active() {
		res, _, err := a.analyze(ctx, input)
		return res, err
	}
	now := a.now()
	in := a.rec.Fragment(learnrec.InputOf(input))
	records := a.rec.Fragment(capacity.RecordsOf(a.store, input.Namespace, input.ModelID, learnrec.VariantNames(input)))
	res, j, err := a.analyze(ctx, input)
	ev := AnalyzeEvent{Input: in, Records: records, RouterCalled: j.RouterCalled, RouterLatency: j.Latency,
		Result: learnrec.ResultOf(res), Error: learnrec.ErrorOf(err)}
	if err == nil {
		ev.Published = &j.Published
	}
	a.rec.Record(KindAnalyze, now, ev)
	return res, err
}

// EvictStale forgets the learned state not analyzed or reported present for
// the state timeout (evictStale), and records the call.
func (a *Analyzer) EvictStale(now time.Time) Evicted {
	if !a.rec.Active() {
		return a.evictStale(now)
	}
	at := a.now()
	ev := a.evictStale(now)
	a.rec.Record(KindEvictStale, at, EvictStaleEvent{Now: now, Evicted: ev})
	return ev
}

// BeginCycle marks the start of an engine cycle (beginCycle), and records
// the call.
func (a *Analyzer) BeginCycle() {
	if a.rec.Active() {
		a.rec.Record(KindBeginCycle, a.now(), struct{}{})
	}
	a.beginCycle()
}

// NoteVariantsPresent stamps the learned state of a model's variants that
// were discovered this cycle (noteVariantsPresent), and records the call.
func (a *Analyzer) NoteVariantsPresent(namespace, modelID string, variantNames []string) {
	if a.rec.Active() {
		a.rec.Record(KindNoteVariantsPresent, a.now(), PresentEvent{Namespace: namespace, ModelID: modelID, Variants: variantNames})
	}
	a.noteVariantsPresent(namespace, modelID, variantNames)
}

// ForgetVariant forgets one variant's ITL line on an operator's request
// (forgetVariant), logs each key it forgot on ctx's logger, and records the
// call. The engine calls it when the saturation analyzer acts on a forget
// token, after that analyzer's own ForgetVariant. It returns how many
// entries it dropped. One path for recording on and off, which differ only
// in the event: a forget is rare, so the clock is read either way.
func (a *Analyzer) ForgetVariant(ctx context.Context, namespace, modelID, variant string) int {
	now := a.now()
	n, forgotten := a.forgetVariant(namespace, modelID, variant)
	logging.ForgottenKeys(ctrl.LoggerFrom(ctx), domain.SLOAnalyzerName, learn.ITL, namespace, modelID, variant, learn.Keys(forgotten))
	if a.rec.Active() {
		a.rec.Record(KindForgetVariant, now, ForgetVariantEvent{Namespace: namespace, ModelID: modelID,
			Variant: variant, Dropped: n})
	}
	return n
}
