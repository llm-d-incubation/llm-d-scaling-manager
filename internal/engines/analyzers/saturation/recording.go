package saturation

import (
	"context"
	"crypto/sha256"
	"maps"
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// The analyzer's recorder (docs/proposals/analyzer-learner.md, 2.4). Each
// exported method the engine calls records the call and what it returned,
// and does the unexported method of the same name. The analyzer's own calls
// go to the unexported ones, so a nested call is not recorded again: one
// Analyze is one Analyze event, whatever it calls inside. With recording off
// (a nil recorder) each wrapper is one nil test and the call.

// The kinds of event this analyzer records.
const (
	KindAnalyze              = "saturation.Analyze"
	KindNoteVariantsPresent  = "saturation.NoteVariantsPresent"
	KindEvictStaleHistory    = "saturation.EvictStaleHistory"
	KindForgetVariant        = "saturation.ForgetVariant"
	KindForgottenToken       = "saturation.ForgottenToken"
	KindHoldLowerBounds      = "saturation.HoldLowerBounds"
	KindExportLearnedState   = "saturation.ExportLearnedState"
	KindRestoreLearnedState  = "saturation.RestoreLearnedState"
	KindTakeRestoreOutcomes  = "saturation.TakeRestoreOutcomes"
	KindForgetLearnedState   = "saturation.ForgetLearnedState"
	KindStableAcceleratorFor = "saturation.StableAcceleratorFor"
	// KindPublishLine and KindBorrowLine are made inside Analyze when one
	// variant's ITL line is published for, or borrowed by, another: a check
	// on the replay, which reproduces them by replaying Analyze, never
	// applies them.
	KindPublishLine = "saturation.publishLine"
	KindBorrowLine  = "saturation.borrowLine"
)

// AnalyzeEvent is one Analyze: its input, each variant's capacity record as
// Analyze found it, and what it returned. Written whether or not it erred.
type AnalyzeEvent struct {
	// Input is a learnrec.Input: the rows raw, as Analyze received them.
	Input learnrec.Raw
	// Records is each variant's capacity.Record before Analyze read it,
	// keyed by variant name, null where the store had none: a
	// map[string]*capacity.Record. Every variant in the input's states and
	// rows is named.
	Records learnrec.Raw
	// Result is the result without AnalyzedAt; Error is the error, if any.
	Result *domain.AnalyzerResult
	Error  string
}

// PresentEvent is NoteVariantsPresent's arguments.
type PresentEvent struct {
	Namespace, ModelID string
	Variants           []string
}

// ForgetVariantEvent is ForgetVariant's arguments and how many entries it
// dropped.
type ForgetVariantEvent struct {
	Namespace, ModelID, Variant, Token string
	Dropped                            int
}

// ForgottenTokenEvent is ForgottenToken's arguments and its answer. Recorded
// because reading the token refreshes the mark's liveness stamp.
type ForgottenTokenEvent struct {
	Namespace, Variant string
	Token              string
}

// HoldEvent is HoldLowerBounds' flag.
type HoldEvent struct {
	Held bool
}

// RestoreEvent is the document RestoreLearnedState received and its report.
type RestoreEvent struct {
	State  learnrec.Raw // the LearnedState as received
	Report RestoreReport
}

// AcceleratorEvent is StableAcceleratorFor's arguments and its answer.
type AcceleratorEvent struct {
	Namespace, Variant, Accelerator string
	Answer                          string
}

// LineEvent is one ITL line published for an engine configuration, or
// borrowed by a variant from the variant named in From.
type LineEvent struct {
	PhysicsKey, Variant, From string
	A, B                      float64
}

// WithRecorder records the analyzer's calls to rec; nil turns recording off.
// Call it before the analyzer is used.
func (a *SaturationAnalyzer) WithRecorder(rec *learnrec.Recorder) *SaturationAnalyzer {
	a.rec, a.lastExport = rec, [32]byte{}
	return a
}

// SetSwitchesForReplay sets the package's replay switches by name: the test
// seam a replay drives one named change through (analyzer-learner.md, 2.5).
// The switches are SwitchK2ReadsSettle, SwitchK2WaitsAfterRestart,
// SwitchMuRepeatIsUse, SwitchMuUnknownAgeSafe, SwitchMuLatchRestoresSafe,
// SwitchMuWeighsFleet, SwitchMuYieldCappedAtMeasurement, SwitchMuUnreadAtTarget,
// SwitchMuWeighingBand, SwitchMuLatchReadsSmoothedRatio,
// SwitchMuRereadTakesLatest,
// SwitchIdleBand, SwitchK2KeyBucketHeld,
// SwitchBatchCapDeclared,
// SwitchBatchCapLearned, SwitchMuKeyBucketHeld, SwitchMuSwapFreeze,
// SwitchMuMarginClamp, SwitchK2FirstReadingWaits, SwitchJoinedFromFirstServed,
// SwitchBatchCapITLAdmission,
// SwitchBatchCapDecodeView, SwitchBatchCapDerivedMu, SwitchITLPerToken,
// SwitchKVPerRequestOutputDispersion, SwitchBatchCapZeroReplica,
// SwitchITLReadsSettle, SwitchITLWaitsAfterRestart,
// SwitchITLKeepsSettleThroughMissingRow, SwitchITLReadsFinitePodMean,
// SwitchITLRestartUnderName, SwitchITLIdleOnEvidence,
// SwitchKVPerRequestHitsResident, SwitchKVPerRequestAboveContext,
// SwitchZeroReplicaDataParallel,
// SwitchITLFitsAggregated, SwitchITLAggregatedShapeTerm,
// SwitchITLAggregatedSizes, SwitchPrefillCapacityObserve,
// SwitchStartConfirmsByDistinctPod, SwitchPrefillBusyMinutes,
// SwitchPrefillAQuadratic, SwitchPrefillALowLoadPerRank,
// SwitchPrefillAEngineTiming, SwitchPrefillQueueByCapacity,
// SwitchPrefillFBusyMinutes, SwitchPrefillFPooledMinutes, SwitchPrefillVPFloorServed,
// SwitchPrefillVPServedUnqueued, SwitchPrefillVPWindowBest,
// SwitchPrefillVPAtServedWork, SwitchPrefillVPOccupancyPlateau,
// SwitchPrefillVPPromptCoverage,
// SwitchPrefillVPLoneRate, SwitchPrefillVPServiceLine, SwitchPrefillHitAtCount,
// SwitchPrefillFLoadCurve,
// SwitchPrefillALowLoadByRate, SwitchPrefillAMedianOverhead,
// SwitchITLAdaptiveBandFloor,
// SwitchITLHoldSteadySlope, SwitchITLLineAtFloor, SwitchITLBandIntercept, SwitchITLBandConformal, SwitchITLBandHeldTier, SwitchMoEBusiestRank,
// SwitchITLLineRowWeighted, SwitchITLLineMeanFillSEGate,
// SwitchITLBatchTerm, SwitchTPOTRatioCensored,
// SwitchDecodeResidencePull, SwitchDecodeBurstFill,
// SwitchBacktestStepOutputDispersion, SwitchKVResidentOwnContext, SwitchITLSequenceAxis, SwitchITLAggregatedPrefillShare,
// SwitchK2DecodeBudgetAtComputedPrompt, SwitchDecodeLandedNeedsABound,
// SwitchK2BatchAtITLTarget,
// SwitchITLBaselineFromFloor, SwitchITLFloorBaselineHeld,
// SwitchITLFloorCapsLearnedB,
// SwitchITLOneSidedAtCap,
// SwitchPrefillBoundHeldConfidence, SwitchThroughputFloorRaisesVariants,
// SwitchQueuePricedAsDrain, SwitchQueueDrainFluidAfterStart,
// SwitchFloorTrustReadsCompletions, SwitchPrefillKeepsRouterPrompts, SwitchPrefillBusyShareBound,
// SwitchFloorTrustOnShrinkingQueue,
// SwitchShareSplitCappedBacklog,
// SwitchLowerBoundCapsRouterShare, SwitchDecodeOwesRouterBacklog,
// SwitchMuAtStepBudget, SwitchPlannerCapAtStepBudget,
// SwitchPlannerKVAtSaturation, SwitchCapAtMemory, SwitchCapAtCPU, SwitchCapAtKVTransfer, SwitchPlannerKVTransfer, SwitchStepBudgetPromptReading,
// SwitchStepBudgetDecodeReading, SwitchStartKeepsAdmittedStarts,
// SwitchRoleWiseScaleDown, SwitchDecodeAtPlannerFill,
// SwitchK2DerivedWindowMedian, SwitchK2DerivedMedianAlone,
// SwitchDecodeFillMeanKV and SwitchDecodeDemandAtRunning; a name
// it does not know is an error, and sets nothing. Never called on a
// production path; a test holds that.
func (a *SaturationAnalyzer) SetSwitchesForReplay(switches map[string]bool) error {
	rest := maps.Clone(switches)
	fields := a.switchFields()
	for name := range fields {
		delete(rest, name)
	}
	if err := learnrec.UnknownSwitches("saturation", rest); err != nil {
		return err
	}
	for name, on := range switches {
		*fields[name] = on
	}
	return nil
}

// SwitchValues is each replay switch by name, and whether it is on.
// Read only; the engine's tests read what LLMSM_ANALYZER_SWITCHES set.
func (a *SaturationAnalyzer) SwitchValues() map[string]bool {
	fields := a.switchFields()
	on := make(map[string]bool, len(fields))
	for name, f := range fields {
		on[name] = *f
	}
	return on
}

// switchFields is each replay switch by name, and the field it sets.
func (a *SaturationAnalyzer) switchFields() map[string]*bool {
	return map[string]*bool{
		SwitchK2ReadsSettle:              &a.k2ReadsSettle,
		SwitchK2WaitsAfterRestart:        &a.k2WaitsAfterRestart,
		SwitchK2WaitsAfterRollout:        &a.k2WaitsAfterRollout,
		SwitchMuRepeatIsUse:              &a.muRepeatIsUse,
		SwitchMuUnknownAgeSafe:           &a.muUnknownAgeSafe,
		SwitchMuLatchRestoresSafe:        &a.muLatchRestoresSafe,
		SwitchMuWeighsFleet:              &a.muWeighsFleet,
		SwitchMuYieldCappedAtMeasurement: &a.muYieldCapped,
		SwitchMuUnreadAtTarget:           &a.muUnreadAtTarget,
		SwitchMuWeighingBand:             &a.muWeighingBand,
		SwitchMuLatchReadsSmoothedRatio:  &a.muLatchSmoothed,
		SwitchMuRereadTakesLatest:        &a.muRereadLatest,
		SwitchIdleBand:                   &a.idleBand,
		SwitchK2KeyBucketHeld:            &a.k2KeyBucketHeld,
		SwitchBatchCapDeclared:           &a.batchCapDeclared,
		SwitchBatchCapLearned:            &a.batchCapLearned,
		SwitchMuKeyBucketHeld:            &a.muKeyBucketHeld,
		SwitchMuSwapFreeze:               &a.muSwapFreeze,
		SwitchMuMarginClamp:              &a.muMarginClamp,
		SwitchK2FirstReadingWaits:        &a.k2FirstReadingWaits,
		SwitchJoinedFromFirstServed:      &a.joinedFromFirstServed,
		SwitchBatchCapITLAdmission:       &a.batchCapITLAdmission,
		SwitchBatchCapDecodeView:         &a.batchCapDecodeView,
		SwitchBatchCapDerivedMu:          &a.batchCapDerivedMu,
		SwitchITLPerToken:                &a.itlPerToken,

		// ev-shindin/llm-scaling-manager#495: mu on learn's list of learners (mu_learner.go).
		SwitchMuForgetReported: &a.muForgetReported,

		// ev-shindin/llm-scaling-manager#495: the ITL baseline's last-admitted stamp in the snapshot
		// (learned_snapshot.go).
		SwitchITLBaselineStamped: &a.itlBaselineStamped,

		// Learner PR 5b: the start guard opens on distinct Pods
		// (start_est.go).
		SwitchStartConfirmsByDistinctPod: &a.startConfirmsByPod,

		// Learner PR 5c: the seed is the prior, and the first samples blend
		// with it (start_est.go).
		SwitchStartReadsSeed:          &a.startReadsSeed,
		SwitchStartBlendsFirstSamples: &a.startBlends,
		// Issue llm-d-incubation/llm-d-scaling-manager#556: every admitted start kept, for the day plan's
		// lead (start_lead.go). Planner-only, off from the constructor.
		SwitchStartKeepsAdmittedStarts: &a.startKeepsAdmitted,

		// Learner PR 5d: counted Pods survive a restart (start_est.go).
		SwitchStartCountedPodsRestored: &a.startCountsRestored,

		// llm-d-incubation/llm-d-scaling-manager#220: a start that overlapped
		// a rollout is not folded (start_est.go).
		SwitchStartHeldThroughRollout: &a.startHoldsRollout,

		// ev-shindin/llm-scaling-manager#276: the spread of output lengths in the KV per request.
		SwitchKVPerRequestOutputDispersion: &a.kvOutputDispersion,

		// ev-shindin/llm-scaling-manager#427: the zero-replica estimate reads the declared batch cap
		// where the flags state none.
		SwitchBatchCapZeroReplica: &a.batchCapZeroReplica,

		// Learner PR 4a: the ITL line on the settle tracker (itl_settle.go).
		SwitchITLReadsSettle:                  &a.itlReadsSettle,
		SwitchITLWaitsAfterRestart:            &a.itlWaitsAfterRestart,
		SwitchITLKeepsSettleThroughMissingRow: &a.itlKeepsSettle,
		SwitchITLReadsFinitePodMean:           &a.itlFiniteOnly,
		SwitchITLRestartUnderName:             &a.itlRestartUnderName,
		SwitchITLIdleOnEvidence:               &a.itlIdleOnEvidence,

		// ev-shindin/llm-scaling-manager#277: a prefix-cache hit stays resident.
		SwitchKVPerRequestHitsResident: &a.kvHitsResident,

		// llm-d-incubation/llm-d-scaling-manager#188: a resident reading
		// above the whole context is priced as read. On from the
		// constructor since v0.12.3.
		SwitchKVPerRequestAboveContext: &a.kvAboveContext,

		// ev-shindin/llm-scaling-manager#438: a data-parallel variant at zero replicas is priced at
		// every engine rank its pod runs.
		SwitchZeroReplicaDataParallel: &a.zeroReplicaDP,

		// ev-shindin/llm-scaling-manager#432: an aggregated variant fits an ITL line.
		SwitchITLFitsAggregated: &a.itlFitsAggregated,

		// ev-shindin/llm-scaling-manager#275: an aggregated line priced by request shape, and sizing
		// from it.
		SwitchITLAggregatedShapeTerm: &a.itlAggShapeTerm,
		SwitchITLAggregatedSizes:     &a.itlAggSizes,

		// P1: prefill capacity observed and logged (prefill_observe.go).
		SwitchPrefillCapacityObserve: &a.prefillObserve,

		// P1's busy minutes: the rows' queue minimum read into the
		// observation (prefill_observe.go).
		SwitchPrefillBusyMinutes: &a.prefillBusyMinutes,

		// a's curved fit: the quadratic where the prompt clusters carry it
		// (prefill/fixed.go).
		SwitchPrefillAQuadratic: &a.prefillAQuadratic,
		// The planner's a on a busy fleet: the low-load test per engine
		// rank, and a from the engine's prefill timing (prefill/timing.go).
		// Off from the constructor.
		SwitchPrefillALowLoadPerRank: &a.prefillALowLoadPerRank,
		SwitchPrefillAEngineTiming:   &a.prefillAEngineTiming,
		// The planner's V_P queue: the capacity part of the waiting count
		// only, where vLLM publishes it (prefill.queuedForCapacity). Off
		// from the constructor.
		SwitchPrefillQueueByCapacity: &a.prefillQueueByCapacity,
		// The planner's f: the median of the busiest minutes
		// (prefill.Cycle.FBusyMinutes). Off from the constructor.
		SwitchPrefillFBusyMinutes: &a.prefillFBusyMinutes,
		// The planner's f from pooled minutes on a fleet of long prompts
		// (prefill.Cycle.FPooledMinutes). Off from the constructor.
		SwitchPrefillFPooledMinutes: &a.prefillFPooledMinutes,
		// The planner's floor under a lower-bound V_P: the highest rate a
		// pod was seen to compute (prefill.Cycle.VPFloorServed). Off from
		// the constructor.
		SwitchPrefillVPFloorServed: &a.prefillVPFloorServed,
		// The planner's V_P on a fleet that never queued: the served peak
		// as a lower bound (prefill.Cycle.VPServedUnqueued). Off from the
		// constructor.
		SwitchPrefillVPServedUnqueued: &a.prefillVPServedUnqueued,
		// The planner's peak under a queue over the whole window
		// (prefill.Cycle.VPWindowBest). Off from the constructor.
		SwitchPrefillVPWindowBest: &a.prefillVPWindowBest,
		// The planner's V_P for a TTFT where the knee is floored at the
		// served work: raised with it (cmd/capacity-planner). Off from the
		// constructor.
		SwitchPrefillVPAtServedWork: &a.prefillVPAtServedWork,
		// Issue llm-d-incubation/llm-d-scaling-manager#368: the planner's
		// V_P from the plateau of the served rate against the prefill
		// occupancy (prefill.Cycle.VPOccupancyPlateau). Off from the
		// constructor.
		SwitchPrefillVPOccupancyPlateau: &a.prefillVPOccupancyPlateau,
		// Issue llm-d-incubation/llm-d-scaling-manager#405: the prompts the
		// planner's V_P speaks for (prefill.Cycle.VPPromptCoverage). Off
		// from the constructor.
		SwitchPrefillVPPromptCoverage: &a.prefillVPPromptCoverage,
		// Issue llm-d-incubation/llm-d-scaling-manager#406: the planner's
		// V_P from light load, the lone rate (prefill.Cycle.VPLoneRate).
		// Off from the constructor.
		SwitchPrefillVPLoneRate: &a.prefillVPLoneRate,
		// Issues llm-d-incubation/llm-d-scaling-manager#368, #416: the
		// planner's V_P from the prefill service line
		// (prefill.Cycle.VPServiceLine). Off from the constructor.
		SwitchPrefillVPServiceLine: &a.prefillVPServiceLine,
		// The TTFT fallback's law from fewer timed minutes
		// (prefill.Cycle.LawShortGate). Off from the constructor.
		SwitchPrefillLawShortGate: &a.prefillLawShortGate,
		// Issue llm-d-incubation/llm-d-scaling-manager#482: the planner's
		// f against the load per pod (prefill.Cycle.FLoadCurve). Off from
		// the constructor.
		SwitchPrefillFLoadCurve: &a.prefillFLoadCurve,
		// Issue llm-d-incubation/llm-d-scaling-manager#384: the planner's
		// prefix hit at another prefill count (prefill.HitAtCountOf). Off
		// from the constructor.
		SwitchPrefillHitAtCount: &a.prefillHitAtCount,
		// The planner's a: low load read by rate against the prompt
		// cluster's service time, and the median overhead
		// (prefill.Cycle.ALowLoadByRate, AMedianOverhead). Off from the
		// constructor.
		SwitchPrefillALowLoadByRate:  &a.prefillALowLoadByRate,
		SwitchPrefillAMedianOverhead: &a.prefillAMedianOverhead,
		// The planner's ITL band floor on a low-fill fleet
		// (itl_band_floor.go). Off from the constructor.
		SwitchITLAdaptiveBandFloor: &a.itlAdaptiveFloor,
		// The planner's held ITL slope: an A fitted on steady readings is
		// held, not refitted on every reading (itl.Admission.HoldsSteadySlope).
		// Off from the constructor.
		SwitchITLHoldSteadySlope: &a.itlHoldSteadySlope,
		// The planner's ITL line weighted by what each point is a mean over
		// (itl_line_row_weighted.go). Off from the constructor.
		SwitchITLLineRowWeighted: &a.itlLineRowWeighted,
		// The planner's decode line read per group at its minute-mean
		// fill, its full fit gated on the slope's error
		// (itl_line_mean_fill.go). Off from the constructor.
		SwitchITLLineMeanFillSEGate: &a.itlMeanFillSEGate,
		// Issue llm-d-incubation/llm-d-scaling-manager#312: a data-parallel
		// MoE engine's line read at its busiest rank (moe_busiest_rank.go).
		// Off from the constructor.
		SwitchMoEBusiestRank: &a.moeBusiestRank,
		// Issue llm-d-incubation/llm-d-scaling-manager#309: the planner's
		// ITL batch term past the roofline (itl_batch_term.go). Off from the
		// constructor; no analyzer reads it.
		SwitchITLBatchTerm: &a.itlBatchTerm,
		// The planner's decode line lifted to the floor read below the band
		// (itl_line_at_floor.go). Off from the constructor; the analyzer
		// does not read it.
		SwitchITLLineAtFloor: &a.itlLineAtFloor,
		// The planner's bands carry the pinned line's intercept error
		// (itl_band_intercept.go). Off from the constructor; the analyzer
		// does not read it.
		SwitchITLBandIntercept: &a.itlBandIntercept,
		SwitchITLBandConformal: &a.itlBandConformal,
		SwitchITLBandHeldTier:  &a.itlBandHeldTier,
		// The planner's R_q by interval-censored maximum likelihood
		// (tpot_ratio_censored.go). Off from the constructor; the analyzer
		// does not read it.
		SwitchTPOTRatioCensored: &a.tpotRatioCensored,
		// The planner's decode residence from the KV pull
		// (decode_residence_pull.go). Off from the constructor; the
		// analyzer does not read it.
		SwitchDecodeResidencePull: &a.decodeResidencePull,
		// The planner's decode fill under clustered arrivals
		// (decode_burst_fill.go). Off from the constructor; the analyzer
		// does not read it.
		SwitchDecodeBurstFill: &a.decodeBurstFill,
		// The planner's decode fallback line (decode_fallback_line.go). Off
		// from the constructor; the analyzer does not read it.
		SwitchDecodeFallbackLine: &a.decodeFallbackLine,
		// The planner's fallback band by class, and the decode class prior
		// a cold start prices on (decode_class_prior.go). Off from the
		// constructor; the analyzer reads only the prior.
		SwitchDecodeFallbackBandByClass: &a.decodeFallbackBandByClass,
		SwitchDecodeClassPrior:          &a.decodeClassPrior,
		// The planner's class prior where the fallback line's readings
		// stack at one fill. Off from the constructor; the analyzer does
		// not read it.
		SwitchDecodeClassPriorStacked: &a.decodeClassPriorStacked,
		// The planner's backtest prices each step at its own output spread
		// (backtest_step_dispersion.go). Off from the constructor; the
		// analyzer does not read it.
		SwitchBacktestStepOutputDispersion: &a.backtestStepOutputDispersion,
		// The planner's sequence axis and the prefill share of an
		// aggregated variant priced on it (itl_sequence_axis.go). Off from
		// the constructor; the analyzer does not read them.
		SwitchITLSequenceAxis:           &a.itlSequenceAxis,
		SwitchITLAggregatedPrefillShare: &a.itlAggregatedPrefillShare,
		// The planner scales its resident KV reading by the context of the
		// rows it was read on (kv_resident_own_context.go). Off from the
		// constructor; the analyzer does not read it.
		SwitchKVResidentOwnContext: &a.kvResidentOwnContext,
		// Issue llm-d-incubation/llm-d-scaling-manager#201: a decode's
		// derived k2 charges its budget the prompt it computes
		// (decode_budget.go), and a landed request is a decode's backlog
		// only where the replica can be at a bound (pd_decode_queue.go).
		// Both on from the constructor since v0.12.2.
		SwitchK2DecodeBudgetAtComputedPrompt: &a.k2DecodeBudget,
		SwitchDecodeLandedNeedsABound:        &a.decodeLandedNeedsBound,
		// Issue llm-d-incubation/llm-d-scaling-manager#258: the derived k2's
		// batch held where the variant's ITL line reaches the policy's TPOT
		// objective (k2_itl_bound.go). On from the constructor.
		SwitchK2BatchAtITLTarget: &a.k2AtITLTarget,
		// The ITL line's B pinned at the floor read below the band while
		// unlearned (itl_baseline_floor.go). On from the constructor.
		SwitchITLBaselineFromFloor: &a.itlBaselineFromFloor,
		// Issue llm-d-incubation/llm-d-scaling-manager#333: the B a key
		// last read from its floor held on the cycles that read none
		// (itl_baseline_floor.go). On from the constructor.
		SwitchITLFloorBaselineHeld: &a.itlFloorBaselineHeld,
		// A learned B above the floor below the band dropped
		// (itl_baseline_floor.go). Off from the constructor and in the
		// capacity planner.
		SwitchITLFloorCapsLearnedB: &a.itlFloorCapsLearnedB,
		// Issue ev-shindin/llm-scaling-manager#467: the ITL line priced one-sided at the sequence cap
		// while B is unlearned (itl_one_sided.go).
		SwitchITLOneSidedAtCap: &a.itlOneSidedAtCap,

		// The ITL line's tier latch (issue ev-shindin/llm-scaling-manager#495).
		SwitchITLTierHysteresis: &a.itlTierHysteresis,
		// The window across a rollout (itl_tier_hysteresis.go).
		SwitchITLClearsOnNewRevision: &a.itlClearsOnRevision,
		// Issue ev-shindin/llm-scaling-manager#495: the variants follow a role the throughput floor
		// raises (throughput_floor.go).
		SwitchThroughputFloorRaisesVariants: &a.floorRaisesVariants,
		// Issue ev-shindin/llm-scaling-manager#397: the prefill bound held at a lower confidence bound
		// (prefill_bound_held.go).
		SwitchPrefillBoundHeldConfidence: &a.prefillBoundConfident,
		// Issue ev-shindin/llm-scaling-manager#520: queued work priced by drain time before mu, and
		// while the backlog grows (queue_drain.go).
		SwitchQueuePricedAsDrain: &a.queuePricedAsDrain,
		// Queueing review F7: the drain price counted from when the capacity
		// it orders lands (queue_drain.go). Planner-only, off from the
		// constructor.
		SwitchQueueDrainFluidAfterStart: &a.queueDrainFluid,
		// llm-d-incubation/llm-d-scaling-manager#54: the floor's trust reads
		// the arrival rate against what the role completes, not against its
		// resident KV over mu (throughput_floor.go).
		SwitchFloorTrustReadsCompletions: &a.floorTrustCompleted,
		// The floor's trust in full on a role whose backlog is shrinking
		// (throughput_floor.go). Off from the constructor, on in the planner.
		SwitchFloorTrustOnShrinkingQueue: &a.floorTrustOnShrinking,
		// A growing engine queue capped at what its replica drains in the
		// claim a share split reads (RoleSplitDemand, throughput_floor.go).
		// Off from the constructor and in the planner.
		SwitchShareSplitCappedBacklog: &a.shareSplitCappedBacklog,
		// llm-d-incubation/llm-d-scaling-manager#51: prefill with no mu keeps
		// the router queue's prompts as demand (throughput_floor.go).
		SwitchPrefillKeepsRouterPrompts: &a.prefillKeepsPrompts,
		// llm-d-incubation/llm-d-scaling-manager#97: prefill with no window of
		// its own is priced at its busy-share bound below the knee
		// (prefill_busy_share.go).
		SwitchPrefillBusyShareBound: &a.prefillBusyShare,
		// llm-d-incubation/llm-d-scaling-manager#97: a prefill priced on a
		// lower bound keeps its router-queue share only up to one doubling of
		// its ready supply (throughput_floor.go).
		SwitchLowerBoundCapsRouterShare: &a.lowerBoundCapsShare,
		// llm-d-incubation/llm-d-scaling-manager#51: on P/D, decode is
		// charged the router's backlog prefill can hand on
		// (decode_router_backlog.go). Off from the constructor.
		SwitchDecodeOwesRouterBacklog: &a.decodeOwesRouterBacklog,
		// llm-d-incubation/llm-d-scaling-manager#302: the derived mu, and
		// the planner's batch cap, held to the batch the step budget runs
		// (step_budget_cap.go). Both off from the constructor.
		SwitchMuAtStepBudget:         &a.muAtStepBudget,
		SwitchPlannerCapAtStepBudget: &a.plannerCapAtStepBudget,
		// Shared knee, step 3: the planner's decode slots held to the
		// measured k2 the controller prices on (kv_at_saturation.go).
		// Planner-only, off from the constructor.
		SwitchPlannerKVAtSaturation: &a.plannerKVAtSaturation,
		// Shared knee, step 6: the resource rows' knee caps a replica's
		// rate per resource (resource_knees.go): memory on from the
		// constructor, CPU and the KV transfer off; all on in the planner.
		SwitchCapAtMemory:     &a.capAtMemory,
		SwitchCapAtCPU:        &a.capAtCPU,
		SwitchCapAtKVTransfer: &a.capAtKVTransfer,
		// Shared knee, step 5: the KV transfer bandwidth read per variant
		// (kv_transfer.go). Planner-only, off from the constructor.
		SwitchPlannerKVTransfer: &a.plannerKVTransfer,
		// llm-d-incubation/llm-d-scaling-manager#533: the step-budget class
		// read from the prompts too (step_budget_cap.go). Off from the
		// constructor.
		SwitchStepBudgetPromptReading: &a.stepBudgetPromptReading,
		// llm-d-incubation/llm-d-scaling-manager#533 item 2: a decode pool's
		// class read by the tokens its steps scheduled (step_budget_cap.go).
		// Off from the constructor.
		SwitchStepBudgetDecodeReading: &a.stepBudgetDecodeReading,
		// Audit row 3 (#169): each P/D role's scale-down decided on its own
		// once the paired scale-up is placed (rolewise_scale_down.go). Off
		// from the constructor, on in the planner; the optimizer reads it.
		SwitchRoleWiseScaleDown: &a.roleWiseScaleDown,
		// Audit row 4 (#169): a decode replica priced at the fill the
		// planner's reader answers, at the TPOT objective or the knee
		// (decode_planner_fill.go). Off from the constructor, on in the planner.
		SwitchDecodeAtPlannerFill: &a.decodeAtPlannerFill,
		// A TPOT percentile objective sized at the mean that meets it on
		// the analytic decode tail (tpot_analytic_tail.go). Off from the
		// constructor, on in the planner.
		SwitchTPOTAnalyticTail: &a.tpotAnalyticTail,
		// The derived k2 (P3) priced at its windowed median
		// (k2_derived_window.go): on from the constructor (provisional),
		// off in the planner. Decode charged its mean KV where the planner's
		// fill prices it (decode_planner_fill.go): off from the constructor
		// and in the planner.
		SwitchK2DerivedWindowMedian: &a.k2DerivedWindowMedian,
		SwitchDecodeFillMeanKV:      &a.decodeFillMeanKV,
		// The windowed derived k2 at the window's robust median alone, a
		// fall followed once the window holds it (k2_derived_window.go).
		// Off from the constructor and in the planner.
		SwitchK2DerivedMedianAlone: &a.k2DerivedMedianAlone,
		// A decode replica charged its running sequences at their mean
		// context where that is less than its busiest rank's peak scaled
		// (decode_running_demand.go). Off from the constructor and in the
		// planner.
		SwitchDecodeDemandAtRunning: &a.decodeDemandAtRunning,
	}
}

// ReplaySwitchNames is every name SetSwitchesForReplay accepts, sorted: the
// switch runs hold each to a row (analyzer-learner.md, 2.5). A test seam,
// like SetSwitchesForReplay; nothing on a production path calls it, and a
// test holds that.
func ReplaySwitchNames() []string {
	return slices.Sorted(maps.Keys((&SaturationAnalyzer{}).switchFields()))
}

// Analyze computes capacity signals for a model across all its variants
// (analyze), and records the call.
func (a *SaturationAnalyzer) Analyze(ctx context.Context, input domain.AnalyzerInput) (*domain.AnalyzerResult, error) {
	if !a.rec.Active() {
		return a.analyze(ctx, input)
	}
	now := a.now()
	in := a.rec.Fragment(learnrec.InputOf(input))
	records := a.rec.Fragment(capacity.RecordsOf(a.capacityStore, input.Namespace, input.ModelID, learnrec.VariantNames(input)))
	res, err := a.analyze(ctx, input)
	a.rec.Record(KindAnalyze, now, AnalyzeEvent{Input: in, Records: records,
		Result: learnrec.ResultOf(res), Error: learnrec.ErrorOf(err)})
	return res, err
}

// NoteVariantsPresent refreshes the liveness stamp of every variant named
// (noteVariantsPresent), and records the call.
func (a *SaturationAnalyzer) NoteVariantsPresent(namespace, modelID string, variantNames []string) {
	if a.rec.Active() {
		a.rec.Record(KindNoteVariantsPresent, a.now(), PresentEvent{Namespace: namespace, ModelID: modelID, Variants: variantNames})
	}
	a.noteVariantsPresent(namespace, modelID, variantNames)
}

// EvictStaleHistory removes learned state past its horizon
// (evictStaleHistory), and records the call with what it removed.
func (a *SaturationAnalyzer) EvictStaleHistory() Evicted {
	if !a.rec.Active() {
		return a.evictStaleHistory()
	}
	now := a.now()
	ev := a.evictStaleHistory()
	a.rec.Record(KindEvictStaleHistory, now, ev)
	return ev
}

// ForgetVariant drops everything learned for one variant (forgetVariant),
// and records the call.
func (a *SaturationAnalyzer) ForgetVariant(namespace, modelID, variant, token string) int {
	if !a.rec.Active() {
		return a.forgetVariant(namespace, modelID, variant, token)
	}
	now := a.now()
	n := a.forgetVariant(namespace, modelID, variant, token)
	a.rec.Record(KindForgetVariant, now, ForgetVariantEvent{Namespace: namespace, ModelID: modelID,
		Variant: variant, Token: token, Dropped: n})
	return n
}

// ForgottenToken is the last forget token acted on for a variant
// (forgottenToken), and records the call: reading it refreshes the mark.
func (a *SaturationAnalyzer) ForgottenToken(namespace, variant string) string {
	if !a.rec.Active() {
		return a.forgottenToken(namespace, variant)
	}
	now := a.now()
	tok := a.forgottenToken(namespace, variant)
	a.rec.Record(KindForgottenToken, now, ForgottenTokenEvent{Namespace: namespace, Variant: variant, Token: tok})
	return tok
}

// HoldLowerBounds holds every lower bound as it stands while held is true
// (holdLowerBounds), and records the call.
func (a *SaturationAnalyzer) HoldLowerBounds(held bool) {
	if a.rec.Active() {
		a.rec.Record(KindHoldLowerBounds, a.now(), HoldEvent{Held: held})
	}
	a.holdLowerBounds(held)
}

// ExportLearnedState copies what the analyzer has learned
// (exportLearnedState), and records the document when it differs from the
// last one recorded. The engine exports every cycle and the document is the
// largest event there is; an export changes nothing, so an unchanged one is
// left out and a replay, which skips it the same way, loses nothing.
func (a *SaturationAnalyzer) ExportLearnedState() LearnedState {
	if !a.rec.Active() {
		return a.exportLearnedState()
	}
	now := a.now()
	s := a.exportLearnedState()
	doc := a.rec.Fragment(s)
	digest := sha256.Sum256(doc)
	a.mu.Lock()
	changed := doc != nil && digest != a.lastExport
	if changed {
		a.lastExport = digest
	}
	a.mu.Unlock()
	if changed {
		a.rec.Record(KindExportLearnedState, now, doc)
	}
	return s
}

// RestoreLearnedState takes a stored state in (restoreLearnedState), and
// records the document as it was received, with the report.
func (a *SaturationAnalyzer) RestoreLearnedState(s LearnedState) RestoreReport {
	if !a.rec.Active() {
		return a.restoreLearnedState(s)
	}
	now := a.now()
	doc := a.rec.Fragment(s)
	rep := a.restoreLearnedState(s)
	a.rec.Record(KindRestoreLearnedState, now, RestoreEvent{State: doc, Report: rep})
	return rep
}

// TakeRestoreOutcomes returns and resets the restore outcome counts
// (takeRestoreOutcomes), and records the call.
func (a *SaturationAnalyzer) TakeRestoreOutcomes() map[string]int {
	if !a.rec.Active() {
		return a.takeRestoreOutcomes()
	}
	now := a.now()
	out := a.takeRestoreOutcomes()
	a.rec.Record(KindTakeRestoreOutcomes, now, out)
	return out
}

// ForgetLearnedState drops everything learned and everything pending
// (forgetLearnedState), and records the call.
func (a *SaturationAnalyzer) ForgetLearnedState() {
	if a.rec.Active() {
		a.rec.Record(KindForgetLearnedState, a.now(), struct{}{})
	}
	a.forgetLearnedState()
}

// StableAcceleratorFor reports the accelerator a variant's learned state is
// keyed under (stableAcceleratorFor), and records the call with its answer.
func (a *SaturationAnalyzer) StableAcceleratorFor(namespace, variantName, accelerator string) string {
	if !a.rec.Active() {
		return a.stableAcceleratorFor(namespace, variantName, accelerator)
	}
	now := a.now()
	ans := a.stableAcceleratorFor(namespace, variantName, accelerator)
	a.rec.Record(KindStableAcceleratorFor, now, AcceleratorEvent{Namespace: namespace, Variant: variantName,
		Accelerator: accelerator, Answer: ans})
	return ans
}
