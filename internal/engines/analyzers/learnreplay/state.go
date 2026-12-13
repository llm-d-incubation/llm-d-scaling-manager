package learnreplay

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/balance"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/fleet"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The what-if planner's replay (docs/proposals/slo-capacity-planner.md,
// "Data per mode", Recording): replay a recording through the real
// analyzers, stop after the cycle asked for, and read what they had learned
// then. The answer is what the controller knew at that cycle.

// StateQuery names the point of a recording a what-if question is asked at.
type StateQuery struct {
	// Namespace and ModelID name the model. An empty ModelID takes the
	// recording's only model; an empty Namespace matches any, and a model
	// found in two namespaces is an error.
	Namespace, ModelID string
	// Cycle is the model's cycle to stop after, counting its saturation
	// Analyze calls from 1; 0 is its last.
	Cycle int
}

// QueryError is a StateQuery the recording cannot answer: a model it does
// not hold or names ambiguously, or a cycle past its last. It is the
// caller's question that is wrong, not the replay: every other error of
// StateAt is a recording that did not replay.
type QueryError struct {
	msg string
	// Models is each namespace/model the query matches, where it matches
	// more than one: no model named, or one model in two namespaces. Nil
	// for every other refusal.
	Models []string
}

func (e *QueryError) Error() string { return "learnreplay: " + e.msg }

func queryErrorf(format string, args ...any) error {
	return &QueryError{msg: fmt.Sprintf(format, args...)}
}

// State is what the analyzers had learned of one model when the replay
// stopped.
type State struct {
	Namespace, ModelID string
	// Cycle is the model's cycle the replay stopped after, and Cycles how
	// many the recording holds.
	Cycle, Cycles int
	// FirstAt is the clock of the model's first cycle and At that of Cycle.
	FirstAt, At time.Time
	// Policy is the scaling policy the cycle was analyzed under; nil when
	// the recorded config was no policy.
	Policy *config.ScalingPolicy
	// ITLBandFloor is the ITL band floor the saturation analyzer adapted for
	// the cycle (saturation.SwitchITLAdaptiveBandFloor), and
	// ITLBandPolicyFloor the policy's floor it replaced; both 0 where the
	// policy's stood. Policy then carries the adapted floor, as the cycle was
	// analyzed under it.
	ITLBandFloor, ITLBandPolicyFloor float64
	// Variants is each variant the cycle priced, by name.
	Variants []VariantState
	// TPOTWindows is the router's per-request TPOT histogram of every cycle
	// up to Cycle that recorded one, oldest first, as bucket rates: the
	// input to whatif.TPOTRatioFromWindows. Empty in a recording made before
	// the recorder carried it. Each window carries the cycle's decode fill
	// (decodeFill), for R_q by fill.
	TPOTWindows []whatif.TPOTWindow
	// EngineTPOTWindows is the decode engines' per-request TPOT histogram of
	// every cycle up to Cycle that recorded one, pooled over the rows, oldest
	// first (engineTPOTWindow): the fall-back for TPOTWindows.
	EngineTPOTWindows []whatif.TPOTWindow
	// EngineITLMeans is the decode engines' mean inter-token latency of
	// every cycle up to Cycle that read one, oldest first: the
	// CycleLatency.EngineITLMean a backtest scores against (latencyOf),
	// weighted by the pods' request rates. It is the fall-back of both TPOT
	// windows where the engines publish no per-request TPOT histogram (an
	// aggregated fleet's): the per-token mean a TPOT is. Read, not fed back.
	EngineITLMeans []float64
	// TPOTRatioCensored says R_q is read from TPOTWindows by
	// interval-censored maximum likelihood (saturation.SwitchTPOTRatioCensored,
	// whatif.TPOTRatioCensored), not at the q bucket's upper edge.
	TPOTRatioCensored bool
	// DecodeResidencePull says a P/D decode's residence holds the decode
	// engine's TTFT before its OL steps (saturation.SwitchDecodeResidencePull,
	// whatif.Decode.HeldBefore).
	DecodeResidencePull bool
	// DecodeBurstFill says a decode figure priced at a stated arrival Ca^2
	// above 1 reads its TPOT at the fill a request sees beside the
	// clustered arrivals (saturation.SwitchDecodeBurstFill,
	// whatif.Decode.ArrivalCV2).
	DecodeBurstFill bool
	// DecodeFallbackLine says a decode variant whose tracker fitted no line
	// of its own, or one on the default intercept, is priced on the line
	// through the floor below the band and its readings' slope about it
	// (saturation.SwitchDecodeFallbackLine, itl.FallbackLine), flagged
	// whatif.DecodeFallbackLine.
	DecodeFallbackLine bool
	// DecodeFallbackBandByClass says a figure on the decode fallback line
	// carries its class's calibrated band (whatif.DecodeFallbackBandFor,
	// saturation.SwitchDecodeFallbackBandByClass), not
	// whatif.DecodeFallbackBand.
	DecodeFallbackBandByClass bool
	// DecodeClassPrior says a decode variant that even the fallback line
	// cannot price is priced on its class's prior
	// (saturation.SwitchDecodeClassPrior, whatif.DecodeClassPriorLine),
	// flagged whatif.DecodeClassPrior.
	DecodeClassPrior bool
	// DecodeClassPriorStacked says the words of a decode on the class prior
	// name readings stacked at one fill as the reason the fallback line
	// refused; it changes no figure
	// (saturation.SwitchDecodeClassPriorStacked).
	DecodeClassPriorStacked bool
	// AlwaysAnswer says a rate the model refuses is answered at its band's
	// safe edge, flagged (slo.SwitchAlwaysAnswer, whatif.AnswerRefused).
	AlwaysAnswer bool
	// StepOutputDispersion says a decode figure priced at a stated output
	// spread (a backtest step's own, whatifapi.Knobs.OutputDispersion) reads
	// its KV per request at that spread, not the fit's
	// (saturation.SwitchBacktestStepOutputDispersion).
	StepOutputDispersion bool
	// SequenceAxis says a decode variant whose fill cannot carry its line
	// is priced from its line by running sequences where that is the axis
	// (VariantState.SequenceLine, whatif.ChooseSequenceAxis,
	// saturation.SwitchITLSequenceAxis), and AggregatedPrefillShare that an
	// aggregated variant so priced reads its line with the prefill share
	// taken out and stretched at the rate priced
	// (saturation.SwitchITLAggregatedPrefillShare, whatif.PrefillShare).
	SequenceAxis, AggregatedPrefillShare bool
	// Prefill is each prefill variant at the cycle, by name, as a TTFT
	// question reads it (state_ttft.go).
	Prefill []PrefillState
	// RouterPolicy is what the router scores, the prefix cache, the load,
	// both or neither, read from its series over every cycle up to Cycle by
	// the reader the controller reads its own cycles with
	// (balance.RouterCycleOf, balance.Tracker.ObserveRouter).
	RouterPolicy balance.RouterPolicy
	// RouterGate is the router's gate the last cycle up to Cycle that
	// recorded one read (domain.AnalyzerInput.RouterGate), without
	// defaults; nil where none did (learnrec.SchemaRouterGate).
	RouterGate *domain.RouterGate
	// FlowControlSeries says the router's flow-control queue series exists for
	// the model at the cycle, by S1's rule (domain.AnalyzerInput.FlowControlSeries).
	// False is no queue series, which a scrape gap reads as too.
	FlowControlSeries bool
	// Joint is the joint TTFT model's inputs at the cycle: a
	// prefill.JointWindow fed every cycle up to it, the model's prefill rows
	// and decode rows, with no settle tracker. JointPrefillPods and
	// JointDecodePods are the serving pods of each role at the cycle, and
	// JointRate its arrival rate: the fleet and the load that ran.
	Joint                             prefill.JointEstimate
	JointPrefillPods, JointDecodePods int
	JointRate                         float64
	// ArrivalRates is the model's request arrival rate, in requests per
	// second, at every cycle up to Cycle, oldest first, as the collector read
	// it (QueryModelArrivalRate): 0 where it read none, which a failed query
	// and an idle cycle both read as.
	ArrivalRates []float64
	// ServingReplicas is each variant's serving replicas at every cycle up
	// to Cycle, by variant, aligned with ArrivalRates: the cycle's
	// CurrentReplicas less its PendingReplicas, -1 at a cycle whose input
	// did not name the variant. It is the fleet that carried each rate.
	ServingReplicas map[string][]int
	// CycleTimes is the clock of every cycle up to Cycle, oldest first, one
	// per ArrivalRates entry: where the recording has holes
	// (whatifapi.WindowGapsOf).
	CycleTimes []time.Time
	// RoleStartSeconds is, for each role with a measured variant, how long a
	// new replica of its slowest measured variant took to become Ready, as
	// the saturation analyzer reported it at the cycle
	// (domain.AnalyzerResult.RoleStartSeconds); nil where it reported none.
	// RoleStartSeeded names each role whose start is a ScaledObject's
	// replicaStartSeconds seed, no replica of it measured.
	RoleStartSeconds map[string]float64
	RoleStartSeeded  map[string]bool
	// StartLead is the terms of a role's scale-up lead the replay read at
	// the cycle (saturation.SwitchStartKeepsAdmittedStarts); nil with the
	// switch off.
	StartLead *StartLead
}

// StartLead is what a scale-up waits on besides the mean start (issue
// llm-d-incubation/llm-d-scaling-manager#556): the controller's detection delay, a high quantile of the
// starts, and the settle a new replica waits before its reading counts.
type StartLead struct {
	// DetectionSeconds is the controller's optimize interval, as its
	// recorded observations last carried it (the settle replay's): an order
	// due at an instant is placed on the next cycle.
	DetectionSeconds float64
	// RoleStartQuantileSeconds is, per role with an admitted start, the
	// saturation.StartLeadQuantile quantile of each variant's last 13
	// admitted starts, the largest over the role's variants
	// (saturation.StartQuantileSecondsByRole).
	RoleStartQuantileSeconds map[string]float64
	// WarmUpSeconds is how long a replica must have been Ready before its
	// reading counts, saturation.JoinedReplicaWindow.
	WarmUpSeconds float64
}

// VariantState is one variant's learned state at the cycle: everything the
// decode planner prices from.
type VariantState struct {
	Variant, Role string
	// Replicas is the variant's replica count as the cycle priced it.
	Replicas int
	// Accelerator is the variant's accelerator as the cycle's input named
	// it, "" where it named none.
	Accelerator string
	// StepShare is the eps the analyzer prices the variant's decode at
	// (saturation.SaturationAnalyzer.StepShare, whatif.Decode.SingleStepShare):
	// 0 with no seed's windows on its hardware.
	StepShare float64
	// StepEngines is the engines the analyzer reads StepShare over
	// (saturation.SaturationAnalyzer.StepShareEngines,
	// whatif.Decode.StepEngines): a replica's engines where its group is
	// read engine by engine, 1 otherwise.
	StepEngines int
	// Hardware, PriorWindows and PriorRun are what the analyzer pools the
	// class prior over (whatif.PooledDecodePrior): the variant's hardware,
	// the windows a seed carried and the run they are priced for
	// (saturation.SaturationAnalyzer.SeededWindows).
	Hardware     whatif.HardwareKey
	PriorWindows []whatif.PriorWindow
	PriorRun     string
	// GPUsPerReplica is the GPUs a replica requests, and TensorParallel the
	// engine's tensor parallelism as its arguments set it; 0 where the cycle
	// named none.
	GPUsPerReplica, TensorParallel int
	// Line is the ITL line the variant was priced on, zero with none; Tier
	// is where it came from (whatif.TierOLS and the rest, "" with no line)
	// and BorrowedFrom the donor of a borrowed one (namespace/variant).
	Line         itl.Model
	Tier         string
	BorrowedFrom string
	// PricingKey is the ITL key the line was fitted under, "" for a line
	// the variant did not fit, and Readings that key's windows.
	PricingKey string
	Readings   itl.KeyReadings
	// LineReadings is the readings the line was fitted from, found by
	// making the tracker's choice of fit again on Readings (itl.Refit, or
	// itl.RefitAboveBand for an above-band line); Refitted says the refit
	// gave the line back. A line it does not give back (one priced per
	// token or by shape, say) has none, and is not banded.
	LineReadings []itl.Observation
	Refitted     bool
	// StepMoments is what the refit read where it gave a full fit (TierOLS)
	// back (itl.Refitted.StepMoments): the line is priced fitted again at
	// StepShare (itl.StepMoments.LineAt). Zero for any other line.
	StepMoments itl.StepMoments
	// Baseline is the intercept the tracker's pinned fit pins for the key,
	// and MinSettled the steady gate's MinSettledSamples: what a refit takes.
	Baseline   float64
	MinSettled int
	// OneSided is how the line was priced one-sided
	// (itl.Admission.OneSidedAboveKSat, issue ev-shindin/llm-scaling-manager#467), the zero Admission for
	// a line that was not: priced at the prior on B, B unlearned and
	// Baseline itl.DefaultBaselineSec. A refit takes it (whatif.Refit.OneSided)
	// to price the line the controller priced. analyzerOneSided is the
	// admission the analyzer last priced the key with, and analyzerRaised
	// whether that line was priced at the prior: refit takes the admission on
	// a raised line only.
	OneSided         itl.Admission
	analyzerOneSided itl.Admission
	analyzerRaised   bool
	// CapacityTokens is C, the replica's whole KV capacity
	// (whatif.CapacityTokens).
	CapacityTokens float64
	// SaturatedKV is the KV tokens a replica held where a queue stood, the
	// k2 the controller priced the variant on at the cycle where that k2 was
	// measured (saturation.SaturationAnalyzer.MeasuredK2), 0 with none or
	// with saturation.SwitchPlannerKVAtSaturation off
	// (whatif.Decode.SaturatedKV).
	SaturatedKV float64
	// Resources is the variant's pod resource rows' models, its engine pods'
	// and the model's request-path pods' CPU and memory, as the analyzer read
	// them up to the cycle (saturation.SaturationAnalyzer.ResourceModels);
	// nil with no container series (and no KV transfer read) in
	// the recording (whatif.Decode.Resources).
	Resources []whatif.ResourceModel
	// BatchCap is the cap per engine rank the analyzer prices the variant
	// at, BatchCapSource where it came from (flags, declared, learned,
	// default, or step-budget with saturation.SwitchPlannerCapAtStepBudget
	// on; "" with none), and Ranks the engine ranks per replica.
	BatchCap       int64
	BatchCapSource string
	Ranks          int
	// MaxModelLen is the engine's context window in tokens, as its recorded
	// arguments set it (--max-model-len, SGLang's --context-length); 0 where
	// they set none (the model's own, which the recording does not hold) or
	// were not recorded. MaxModelLenUnresolved says the arguments set one the
	// parser could not read: the window is then unknown, not unset.
	MaxModelLen           int64
	MaxModelLenUnresolved bool
	// Params is the engine parameters the capacity store holds for the
	// variant, as the analyzers priced it: the vLLM release and where it was
	// read from, and the step budget, memory share and block size that
	// release's defaults resolve to where the arguments set none. Nil where
	// the store holds none.
	Params *capacity.EngineParams
	// SpecAccepted is the accepted draft tokens a step the variant's rows
	// read live this cycle, their mean; 0 where none read it (a
	// non-speculating engine). The analytic TPOT tail reads it
	// (slo.SwitchTPOTAnalyticTail).
	SpecAccepted float64
	// StepTokens is the variant's tokens-per-iteration histogram, pooled over
	// its rows of every cycle up to the one asked
	// (capacity.StepTokens.Add of domain.ReplicaMetrics.IterationTokensBuckets):
	// whether its step budget binds (StepBudgetBinding). Empty (no Samples)
	// where no row carried the series. With
	// saturation.SwitchStepBudgetPromptReading on it also pools the computed
	// prompts (noteStepTokens), and stepBudgetPrompts says so.
	StepTokens        capacity.StepTokens
	stepBudgetPrompts bool
	// stepBudgetScheduled says StepTokens pooled what the steps scheduled
	// (saturation.SwitchStepBudgetDecodeReading, StepTokens.AddScheduled).
	stepBudgetScheduled bool
	// Shape is the traffic the variant served (shapeOf).
	Shape MeasuredShape
	// Resident is the KV a running request held, measured over the same
	// window (residentOf); not read for a prefill variant.
	Resident ResidentKV
	// SaturationEvents is the variant's rows that were saturation events, in
	// every cycle up to the one asked, counted by the resource each names
	// (noteSaturation); nil for none. Reported only: no figure reads it.
	SaturationEvents []whatif.SaturationCount
	// ShapeRange is the range of the per-cycle mean lengths over every cycle
	// with traffic up to the one asked: what the recording saw, and what a
	// stated shape is extrapolated past.
	ShapeRange ShapeRange
	// ShapeSeries is the variant's shape at every cycle with traffic up to
	// the one asked, oldest first: what a load read at some cycles is priced
	// at the shape of (the planner's load shape).
	ShapeSeries []CycleShape
	// ReadingsFrom and ReadingsTo are the first and the last cycle of the
	// LineReadings, 0 with none.
	ReadingsFrom, ReadingsTo int
	// DecodeTTFT is what the variant's rows say of a TTFT's decode side; the
	// zero value on a variant that is not decode (state_ttft.go).
	DecodeTTFT DecodeTTFTState
	// LineRows is the variant's rows of its latest cycles that have one, off
	// a ramp and on one, for the line check (state_line.go).
	LineRows []whatif.LineRow
	// FitRows is the variant's rows the line was fitted on, steady and in
	// the band (above it for an above-band line): a refitted line's over the
	// cycles its readings span, a held
	// line's over the window of its last own fit (lineSamples.fitRows). The
	// planner reads the most sequences a rank they held, and flags a figure
	// priced past it (BatchBeyondFit). Nil where they are not known: the
	// planner then reads LineRows.
	FitRows []whatif.LineRow
	// BelowBandITL is the floor below the band, in seconds: the 10th
	// percentile of the variant's latest mean ITLs read off a ramp at a fill
	// under the band's bottom (whatif.BelowBand.LeastITL). 0 with fewer than
	// itl.BelowBandMinReadings, where the line is not read below the band.
	// BelowBandFill is the fill that reading was taken at, 0 with none.
	BelowBandITL, BelowBandFill float64
	// BelowBandLeastSequences is the fewest sequences a replica ran in the
	// readings the floor was read from (whatif.BelowBand.LeastSequences): a
	// floor read at 20 sequences a replica does not stand for one (issue
	// llm-d-incubation/llm-d-scaling-manager#286). 0 with no floor, or where
	// a reading's count was not read. BelowBandByCount is the floor kept by
	// those sequences (whatif.BelowBand.ByCount), the zero Model where it was
	// not read. BelowBandMostSequences is the most sequences a replica ran
	// in those readings (whatif.BelowBand.MostSequences), 0 where
	// BelowBandLeastSequences is.
	BelowBandLeastSequences float64
	BelowBandMostSequences  float64
	BelowBandByCount        itl.Model
	// MeasuredSequences is the most sequences the variant's replicas ran
	// on average in any one cycle of the replay (itl.BelowBandKeeper.MostSequences,
	// whatif.MeasuredSequences.Most): every serving row, below the band or
	// in it, and never pruned. 0 where no row read one.
	MeasuredSequences float64
	// BusiestRankFill says the line, its readings, its band and its rows are
	// read at the variant's busiest engine rank, not the mean over its ranks:
	// a data-parallel MoE engine under saturation.SwitchMoEBusiestRank, whose
	// ranks step in lockstep with the busiest (issue
	// llm-d-incubation/llm-d-scaling-manager#312). BusiestRankRatio is the
	// median busiest/mean rank fill ratio of its latest rows whose busiest
	// rank filled the band's bottom or more
	// (domain.ReplicaMetrics.BusiestRankFillRatio): the planner prices the
	// mean fill at a busiest-rank fill k at k over it. 0 where none was read,
	// and always with BusiestRankFill false.
	BusiestRankFill  bool
	BusiestRankRatio float64
	// BatchFit is the ITL batch term fitted on the variant's rows up to the
	// cycle, on the residuals of Line (whatif.FitBatchTerm,
	// saturation.SwitchITLBatchTerm); its Term is what the planner prices on
	// top of Line, zero where a gate refused it. The zero value while the
	// switch is off.
	BatchFit whatif.BatchFit
	// LineAtFloor says the replay lifts a decode line to that floor
	// (saturation.SwitchITLLineAtFloor, whatif.LiftToFloor), and LineLift
	// how far, in seconds, Line's intercept was raised to pass through it; 0
	// where it was not. Baseline and LineReadings are the fit's, before the
	// lift. A resample of the line is lifted by the same rule wherever
	// LineAtFloor is set, whether or not the line itself was.
	LineAtFloor bool
	LineLift    float64
	// BandIntercept says the bands carry the pinned line's intercept error
	// (saturation.SwitchITLBandIntercept, whatif.Refit.DrawB).
	BandIntercept bool
	// BandConformal says a TPOT's ITL band is widened by its class's
	// calibrated row (saturation.SwitchITLBandConformal,
	// whatif.Envelope.CalibrateITLBand).
	BandConformal bool
	// HeldBand is, for a held line (Tier TierHeld), the readings and the fit
	// of the last cycle the replay fitted that same line (the same A and B)
	// at the full or the pinned tier: what its band is bootstrapped from, at
	// the tier it holds (saturation.SwitchITLBandHeldTier, issue
	// llm-d-incubation/llm-d-scaling-manager#565). nil with the switch off,
	// for a line at any other tier, and for a held line that is not the line
	// last fitted.
	HeldBand *HeldBand
	// FallbackHold is the last decode fallback line the variant's readings
	// gave by this cycle (FallbackHold), zero with none: the planner prices
	// it, flagged whatif.DecodeFallbackHeld, where the readings left give
	// none.
	FallbackHold FallbackHold
	// MaxFill is the highest KV fill a steady reading of the variant's
	// replicas read up to the cycle (the fill its line reads, fillForITL), 0
	// with none: under the line's least fill (itl.DefaultMinObservableK), no
	// line by fill is fitted (issue llm-d-incubation/llm-d-scaling-manager#512).
	MaxFill float64
	// SequenceLine is the variant's line by its running sequences
	// (state_sequence_line.go), read with saturation.SwitchITLSequenceAxis
	// on; the zero value otherwise, and for a prefill variant.
	SequenceLine itl.SequenceLine
}

// MeasuredShape is the shape a variant served over the cycles it had
// traffic in.
type MeasuredShape struct {
	// InputTokens, OutputTokens and PrefixHitRate are the means.
	InputTokens, OutputTokens, PrefixHitRate float64
	// OutputDispersion is the spread of the output lengths, D =
	// E[O^2]/E[O]^2, at least 1, over the cycles whose every row read the
	// bound on E[O^2] (domain.SquaredMeanLowerBound); 0 with no such cycle:
	// no reading, which is not D = 1.
	OutputDispersion float64
	// FromCycle and ToCycle are the first and the last cycle they were
	// taken over, and Cycles how many of the cycles between had traffic;
	// all 0 when no cycle up to the one asked had any.
	FromCycle, ToCycle, Cycles int
}

// LineFillTop is the highest fill among the readings the line was fitted from
// (LineReadings), ok false with none: the fill past which the line is not
// read (whatif.Decode.FitTop).
func (v VariantState) LineFillTop() (top float64, ok bool) {
	for i, o := range v.LineReadings {
		if i == 0 || o.K > top {
			top = o.K
		}
	}
	return top, len(v.LineReadings) > 0
}

// shapeCycles is how many of a variant's latest cycles with traffic its
// shape is taken over: five minutes at the default 15 s cycle.
const shapeCycles = whatif.PromptWindowCycles

// shapeSample is one cycle's shape of a variant, and its request rate.
// squared is the rows' mean bound on E[O^2], 0 unless every row read one, so
// that it and ol are one reading of the same rows.
type shapeSample struct {
	cycle                     int
	il, ol, squared, hit, req float64
}

// PlannerSwitches is the replay switches the capacity planner's replay turns
// on (StateAt), by package: the planner-only changes, off from every
// analyzer's constructor, so the controller never runs them and no golden of
// its replays moves. Each is a change to how the planner reads a fleet that
// the controller's learners do not make:
//
//   - saturation.SwitchPrefillALowLoadPerRank: the low-load test of a per
//     engine rank, for a row of an LWS group.
//   - saturation.SwitchPrefillAEngineTiming: a from the engine's prefill
//     timing where there are too few low-load minutes.
//   - saturation.SwitchPrefillQueueByCapacity: a prefill queue for V_P
//     counted by its capacity part only, so deferred waits are not a queue.
//   - saturation.SwitchPrefillFBusyMinutes: f, the prefill imbalance, the
//     median of the busiest minutes, not of every minute.
//   - saturation.SwitchITLBandIntercept: a bootstrap band carries the
//     pinned ITL line's intercept error, holds its figure and is widened
//     for few blocks of cycles; no point figure moves, only bands.
//   - saturation.SwitchITLBandConformal: a TPOT's ITL band is widened by
//     the conformal quantile calibrated for the fleet's class cell on
//     held-out recordings (issue llm-d-incubation/llm-d-scaling-manager#558);
//     no point figure moves, only bands.
//   - saturation.SwitchITLBandHeldTier: a held ITL line is banded at the
//     tier it holds, from the readings of the cycle it was last fitted on
//     (issue llm-d-incubation/llm-d-scaling-manager#565); no point figure
//     moves, only bands.
//   - saturation.SwitchPrefillFPooledMinutes: f from consecutive minutes
//     pooled to prefill.MinRequestsPerPodMinute requests a pod, where a
//     minute alone carries fewer (a fleet of long prompts), in place of no
//     f and whatif.ImbalanceFloor at every count above one.
//   - saturation.SwitchPrefillALowLoadByRate: a's low-load minutes read by
//     their rate against their prompt cluster's service time, not their own.
//   - saturation.SwitchPrefillAMedianOverhead: a's overhead the median of
//     the low-load minutes', not the least. Both raise a; on the staircase
//     backtests and the Qwen3-32B validation table no figure moves under
//     what was measured (issue llm-d-incubation/llm-d-scaling-manager#306).
//   - saturation.SwitchITLAdaptiveBandFloor: the ITL band's floor lowered to
//     the fill a low-fill fleet has.
//   - saturation.SwitchPrefillVPFloorServed: a lower-bound V_P raised to the
//     highest computed-token rate a pod was seen to sustain.
//   - saturation.SwitchPrefillVPServedUnqueued: where no source has a
//     reading, that served rate as a lower-bound V_P (prefill.NeverQueued),
//     not NoPrefillCapacity. The planner prices only the prefill knee from
//     it, as at least its rate, raised to the computed-token work the
//     fleet's prefill pods sustained (servedKneeFloor), and refuses every
//     TTFT priced from it: no figure is priced where none was, so none can
//     read under what was measured (issue
//     llm-d-incubation/llm-d-scaling-manager#369).
//   - saturation.SwitchPlannerCapAtStepBudget: the batch cap per rank held
//     to the batch the step token budget runs, ceil(budget / (1 + k)) with k
//     speculative tokens (issue llm-d-incubation/llm-d-scaling-manager#302).
//     It only ever lowers the cap: the knee and the sequences a replica is
//     priced at fall, and the line is read at the knee's lower fill, so the
//     ITL and TPOT at the knee fall with it. No committed recording runs a
//     budget under its cap times 1 + k, so no golden moves with it on.
//   - saturation.SwitchStepBudgetPromptReading: the step-budget class
//     (VariantState.StepBudgetBinding) read from the computed prompts longer
//     than the budget beside the iterations (capacity.BindingOptions; issue
//     llm-d-incubation/llm-d-scaling-manager#533). Report only: no figure
//     reads the class. No committed recording carries the tokens-per-iteration
//     series, so no golden moves with it on.
//   - saturation.SwitchStepBudgetDecodeReading: the same class read on a
//     decode pool by the tokens its steps scheduled on the mean
//     (capacity.BindingOptions.Scheduled; #533 item 2), binds at 90% of the
//     budget, does not bind under it, where a decode pool read unknown.
//     Report only, and no committed recording carries the series.
//   - slo.SwitchTTFTHopUnqueued: the router hop of the decode term read off
//     windows whose prefill pods held no queue. The planner reads its own
//     decode term windows (state_ttft.go), so it reads the switch from here
//     even where the recording has no slo analyzer to set it on.
//   - slo.SwitchTTFTDecodeSpeculatingHeld: on a decode fleet that
//     speculates (MTP), whose every row D's fit refuses, the decode
//     engine's measured TTFT of a quiet speculating row is held for D, its
//     ITL read per accepted token, in place of T_xfer + ITL. It only adds a
//     held D where the term was omitted, so every TTFT figure it moves
//     rises. No committed recording has a decode row that speculates: on the
//     cross-validation's 66 public runs no figure moved. On a P/D recording
//     with MTP on every decode pod, the held figure, fitted on the first half,
//     read the decode engine's measured TTFT of the second within 20% on
//     most five-minute steps, where the old sum read a few percent of it.
//   - slo.SwitchSpecAcceptedAtMostK: a decode row's accepted drafts per
//     step read against k, the draft tokens a step proposes at most, where
//     the planner reads them: the TPOT model's token time and accepted
//     drafts (DecodeSeriesFrom) and a line row's sequences (itl.RowSequences).
//     Over k by more than the rounding allowance (domain.AcceptedOverMax),
//     the row gives no token time and its sequences are the running gauge,
//     as the ITL line withholds the row; within it, as read. Only a row that
//     reads over k moves; no committed recording speculates.
//   - saturation.SwitchKVResidentOwnContext: the resident KV reading scaled
//     to an asked shape by the context of the rows it was read on
//     (ResidentKV.Overhead), not the window's shape over every row. The
//     reading is taken in the ITL band only; on a P/D recording with MTP k 3
//     on the decode whose shapes alternate, only the long-prompt rows reached
//     it, and their reading over the window's context priced a factor of 2.97
//     into every step, so a short-prompt step's fill read 0.35 where its rows
//     read 0.02. It acts on a speculating decode only (ownContextFor), the
//     class of llm-d-incubation/llm-d-scaling-manager#555; no committed
//     recording speculates, so no golden moves. The unscaled price is
//     unchanged.
//   - saturation.SwitchBacktestStepOutputDispersion: a backtest step priced
//     at its own output spread, not the fit's (issue
//     llm-d-incubation/llm-d-scaling-manager#274). Only a backtest states
//     one (whatifapi.Knobs.OutputDispersion), so no other answer moves. On
//     the 0.6B staircase's 1000/1000 A phases, fitted on warm-ups that end
//     on short outputs (D 1.26), the predicted decode fill falls from 1.87
//     to 1.59 times what the pods held, and the Qwen3-32B A-off phase's
//     from 1.19 to 1.05. On
//     the 8000/200 B and C phases, where the prompt holds most of the KV,
//     the first B-off phase's rises from 1.24 to 1.37, as two steps it
//     refused are now priced. No backtest figure newly reads more than 20%
//     under what was measured, in TTFT or TPOT. With the hold and the lift
//     (both off, below) it deepens two Qwen3-32B A-off TTFT steps already
//     under (mean 0.69 to 0.46 of measured): look at those again before
//     the hold and the lift go on.
//   - saturation.SwitchQueueDrainFluidAfterStart: the drain price of a
//     queued role counted from when the capacity it orders lands, the queue
//     carried there by the replicas already serving (queueing review F7).
//     Off, a queue is priced to clear within max(60 s, start) of now, which
//     leaves capacity ordered now no time to work once the start is 60 s or
//     more. Off from the controller's constructor.
//   - saturation.SwitchFloorTrustOnShrinkingQueue: the throughput floor
//     trusts lambda in full on a role whose backlog is shrinking, so a load
//     step down with a queue still draining prices the queue as drain, not
//     as resident KV (throughput_floor.go). It moves the floor's demand,
//     which the planner's state does not read; it is on here so the
//     planner's replay runs the model the controller is to run once the
//     switch is validated live.
//   - saturation.SwitchStartKeepsAdmittedStarts: every admitted start kept,
//     so the day plan's learned lead is the controller's interval, plus the
//     p90 of the role's starts (never under the start it sizes on), plus
//     the settle a new replica waits (State.StartLead, issue llm-d-incubation/llm-d-scaling-manager#556).
//     Off, the lead is the start alone. Only the day plan reads it.
//   - slo.SwitchTTFTRouterWaitInPrefill: the router's wait past the prefill
//     onset priced inside the processor-sharing prefill price, at
//     whatif.DefaultRouterWaitInPrefill (issue
//     llm-d-incubation/llm-d-scaling-manager#287, measured on router v1.0.0
//     only). The planner's --router-wait-in-prefill takes its default from
//     here and overrides it.
//   - slo.SwitchTTFTImbalanceAcrossCounts: f at a prefill count P1 did not
//     learn read off the curve across the counts it did, at
//     whatif.DefaultPlannerImbalanceAcrossCounts (issue
//     llm-d-incubation/llm-d-scaling-manager#300). The planner's
//     --imbalance-across-counts takes its default from here and overrides
//     it.
//   - slo.SwitchV2EmptyGateAbstains: a v2 latency fit whose held-out folds
//     scored no step is not used; it does not pass with no evidence.
//   - slo.SwitchV2HeldOutFoldSpread: each v2 TTFT fold fitted, spread
//     included, as the learner would fit its steps alone, as the planner's
//     own main view scores them (whatif.DefaultRankMixtureHeldOutFoldSpread).
//   - slo.SwitchV2ShareLoadCurve: v2's share profile read at the load
//     asked, off the fit window's busiest share against the load per rank,
//     as the planner's own fit reads it (whatif.DefaultRankMixtureShareLoadCurve,
//     provisional: client CV; issue llm-d-incubation/llm-d-scaling-manager#482).
//   - slo.SwitchLatencyEstimates: every TTFT and TPOT figure the planner is
//     asked for carries an estimate beside it, with a source, a reason and
//     a calibrated band: the model's figure, else the source's measured
//     trend against load per pod, else that trend as a bound past the load
//     measured. No figure moves. Off from the controller's constructor:
//     the controller still refuses and holds; on there, its report-only v2
//     figures carry the same band for a priced figure
//     (llmsm_slo_predicted_band_seconds).
//   - slo.SwitchOnlineLatency: the slo analyzer's online latency learner,
//     the same code the controller runs on its live series, run over the
//     recording's cycles: a TTFT and TPOT at the running fleet every cycle a
//     router reading stands, and an ask where the analyzer's own model left
//     a variant no-data (only on the band's upper bound; never a hold or a
//     scale-down on an anchored or prior-only figure). Off from the
//     controller's constructor. Nothing the planner answers reads the slo
//     analyzer's results, so it moves no planner answer.
//   - slo.SwitchV2NLLine, slo.SwitchV2KVHold and slo.SwitchV2RemainderSpread:
//     the v2 TTFT learner fits the planner's default TTFT, v2nl-line with
//     the KV-deferral hold and the remainder spread
//     (--experimental-ttft=v2nl-line --rank-mixture-kv-hold
//     --rank-mixture-remainder-spread).
//     Today the planner's replay runs no v2 learner (slo.SwitchV2Inputs is
//     off and its goldens observe none), so none of the five v2 switches
//     above moves a golden; they are listed so that one list says what is on for the
//     planner.
//   - slo.SwitchTPOTBelowBand: the TPOT mean the slo analyzer publishes is
//     read as the planner reads its own (whatif.Decode.MeanTPOT), through
//     the floor below the band its observed cycles keep by the planner's
//     admission (itl.BelowBandKeeper). Only an observed model keeps or
//     publishes it, and no golden replay observes one, so no golden moves.
//
// slo.SwitchV2WindowEvidence, the v2 learners' window kept as steps and
// across a restart, is controller-only and not listed: the planner fits a
// recording's whole window, which no restart cuts and no trailing window
// trims.
//
// slo.SwitchTTFTHopWindowMeans, planner-only, reads the router hop on its
// windows' means: the median of at least prefill.MinHopMeanWindows windows,
// held at their median prompt (prefill.DecodeTermCycle.HopWindowMeans). It is
// not listed: on the public cross-validation it moved four TTFT figures of
// the Qwen3-32B staircase's C phases from at or above 0.80 of measured to
// just under it (0.798 to 0.799). It goes on once no public figure newly reads under what was measured.
//
// saturation.SwitchITLHoldSteadySlope is planner-only too but not listed:
// the line it holds is right at a given fill, and the planner then reads
// TTFT and TPOT under what was measured, because it predicts less decode KV
// fill than the pods held. Nor is saturation.SwitchITLLineAtFloor, which
// fixes that fill (issue llm-d-incubation/llm-d-scaling-manager#274) and
// only helps with the hold: alone it lifts the steeper line the hold
// replaces, and reads TPOT higher still. With both, the planner's mean TTFT
// and TPOT on the public staircase's B phases (8000/200, Poisson) come
// within 13% of measured (TPOT 0.80 on the second warm-up's B-onset phase),
// but its p90 TTFT on the B-off and B-on phases still reads 15% to 23% under
// and its p90 TPOT up to 22% under there (32% on the first warm-up's
// B-onset, 39% on the bursty C phases), so both stay off.
//
// saturation.SwitchDecodeResidencePull, planner-only, holds a P/D decode's
// KV from the pull (issue llm-d-incubation/llm-d-scaling-manager#301): alone
// it adds no step read under measured, but it raises the over-reads; with
// the hold and the lift it brings most of the bursty phases' under-reads
// back. It goes on with those two or not at all, so it stays off with them.
// saturation.SwitchTPOTRatioCensored, planner-only, reads R_q from the
// bucket counts, not the bucket's upper edge (issue
// llm-d-incubation/llm-d-scaling-manager#279): it reads a p90 TPOT lower
// than the edge does, and on the Qwen3-32B recordings lower than the
// measured p90 interpolated in its bucket, so it is off until a backtest
// shows it at or above what was measured.
//
// saturation.SwitchDecodeBurstFill, planner-only, reads a decode's TPOT at
// the fill a request sees beside clustered arrivals, from a stated
// --arrival-cv2 (issue llm-d-incubation/llm-d-scaling-manager#291 (b)): at
// Poisson, and with no Ca^2 stated, it moves no figure. It brings the
// bursty phases' mean TPOT back to what was measured, but it is off: with
// it, the hold, the lift and the residence all on, other figures still read
// under what was measured.
//
// slo.SwitchTTFTPromptSupport is planner-only too but not listed (issue
// llm-d-incubation/llm-d-scaling-manager#304): it holds the prompt at the
// longest its computed-token histogram allows, keeping the measured mean,
// and a bound at whatif.MaxPSPromptSupport or under prices processor sharing
// alone at Poisson arrivals. On the Qwen3-32B and 0.6B staircase backtests,
// each step priced at its own histogram's cv and bound, 14 TTFT figures that
// read at or above measured read under it, the lowest at 0.92 of measured.
// The hold moves them, not processor sharing (the same 14 go under with the
// bound kept from clearing it), and each lands in the same router histogram
// bucket as its measured figure: the bucket-wide cv was standing in for a
// spread of the service time that no term prices. It stays off until one
// does (docs/proposals/slo-capacity-planner-ttft.md).
//
// slo.SwitchTTFTPrefillQueueTail is planner-only and not listed: it prices
// the prefill side from the measured computed-prompt sizes, the long
// prompts' slots and the slot wait as a mixture. It is scored under a
// pre-registration on recorded client folds before it goes on; off from
// the controller's constructor until then and after (issue
// llm-d-incubation/llm-d-scaling-manager#169 tracks the backport).
//
// slo.SwitchTTFTChunkedTailPS is planner-only and not listed: it splits the
// computed-prompt histogram at the prefill engines' step budget, prices the
// first-come prefill wait from the body up to it and the longer prompts as
// processor sharing. It is scored under a pre-registration on recorded
// client folds before it goes on; off from the controller's constructor
// until then and after (issue llm-d-incubation/llm-d-scaling-manager#169
// tracks the backport).
//
// saturation.SwitchPrefillVPOccupancyPlateau is planner-only and not listed
// (issue llm-d-incubation/llm-d-scaling-manager#368): it reads V_P without a
// queue, from the plateau of the served computed tokens against the prefill
// occupancy. On the public recordings its level reads 0.96 to 1.08 of the
// V_P learned from a queue, and with it on no backtest figure moves under
// what was measured. But where V_P was refused it mostly gives a lower bound
// whose fleets still lack a (NoFixedLatency), and the only TTFT figures it
// newly prices, on the 0.6B staircase warm-ups at a 75% split, read 1.5 to
// 1500 times what was measured: they sit just under a knee priced from the
// lower bound. One warm-up's self-check falls from weak to inconsistent with
// it. It stays off until TTFT under a lower-bound knee is priced.
//
// saturation.SwitchPrefillVPPromptCoverage is planner-only and not listed
// (issue llm-d-incubation/llm-d-scaling-manager#405): it keeps the prompts
// the minutes V_P rests on read, and prices no TTFT from a V_P at a mean
// prompt more than whatif.MaxVPShapeRatio outside them
// (whatif.VPPromptNotCovered). It goes on once the public cross-validation
// shows no figure newly under what was measured and no worse self-check.
//
// saturation.SwitchPrefillVPLoneRate is planner-only and not listed (issue
// llm-d-incubation/llm-d-scaling-manager#406): it reads V_P from light load,
// one request's computed tokens over its prefill time at the prompt priced,
// where no queue gives one and the served peak agrees with it. It goes on
// once the public cross-validation shows no figure newly under what was
// measured, no worse self-check, and the prefill knee within 15% of the
// measured one on the staircases whose knee was measured.
//
// saturation.SwitchPrefillVPServiceLine is planner-only and not listed
// (issues llm-d-incubation/llm-d-scaling-manager#368, #416): it reads V_P
// from the prefill service line, the engines' prefill time against their
// computed tokens a request, s0 kept in the capacity, where no queue gives
// one. On the public recordings whose line is read beside a V_P from a
// queue it reads 0.85 to 1.05 of it (0.6B and Qwen3-32B warm-ups), but on
// the 0.6B warm-up's 50% split, fitted on the light half, it reads under
// the busy V_P, three TTFT figures it newly prices read 0.67 to 0.79 of
// what was measured, and at-replicas' self-check falls from not run to
// inconsistent on two warm-ups (the fleet called overloaded where it
// served). It goes on once the public cross-validation shows no figure
// newly under what was measured and no worse self-check.
//
// saturation.SwitchPrefillHitAtCount is planner-only and not listed (issue
// llm-d-incubation/llm-d-scaling-manager#384): it prices the prefix hit at a
// prefill count other than the fit's, the floor hit x N'/N at fewer pods and
// the fit's hit held at more. It goes on once the public cross-validation
// shows no figure newly under what was measured.
//
// saturation.SwitchPrefillFLoadCurve is planner-only and not listed (issue
// llm-d-incubation/llm-d-scaling-manager#482): it fits f against the load
// per pod at each prefill count, f(u) = f_inf + delta/u, and the planner
// prices f at a rate as the higher of its f and the curve's. It passed one
// pre-registered offline test on the lab's Qwen3-32B recordings (a later
// run at the same count, held out); it goes on once the public
// cross-validation shows no figure newly under what was measured.
//
// saturation.SwitchPrefillVPWindowBest is planner-only and not listed: it
// keeps the peak under a queue read anywhere in the recording, not only in
// the last 6 hours, flagged with its age (VPFromEarlierInWindow). No public
// figure moves with it, but on a production P/D fleet whose prefill pods
// queued only at its busiest hours it prices the rest of the day's TTFT from
// that lower bound, and the TTFT read many times what was measured. It is
// on only with --experimental-ttft.
//
// slo.SwitchTTFTTierLoad and slo.SwitchTTFTTierKVWait are planner-only and
// not listed (issue llm-d-incubation/llm-d-scaling-manager#386). Their
// first real test is a private production P/D recording whose prefill pods
// serve a material share of the prompt from a host tier and a little from a
// peer tier, both priced from the recorded offload load with no flag. Its
// default TTFT is refused (no V_P learned), so it was scored with
// --experimental-ttft, the two switches alone changed. No figure newly reads
// under 0.8 of measured with either, on a time split, a load split or the
// busiest hour of the test, and with the KV wait the median mean TTFT of
// the 75% time split comes closer to measured. But at the 50%
// split, whose figures rest on a lower-bound V_P and read high, both raise
// the median error of the mean and p90 TTFT and take figures from within
// 20% of measured to more than 20% over, which the issue's rule forbids;
// the load split's mean does the same. The engine's KV wait is several times
// the transfer's own seconds there, so the tier load alone moves little.
// They go on once a recording with a tier and a V_P learned under a queue
// passes that rule.
//
// saturation.SwitchMoEBusiestRank is not listed either: it reads a
// data-parallel MoE engine's line at its busiest rank (issue
// llm-d-incubation/llm-d-scaling-manager#312), and its only evidence is
// synthetic. No recording in the goldens is of such an engine, so nothing
// shows it does not read a figure under what was measured; a replay turns it
// on by name.
//
// saturation.SwitchITLBatchTerm is not listed either: the ITL term past the
// roofline (issue llm-d-incubation/llm-d-scaling-manager#309) is fitted on
// the residuals of a variant's own line, and no committed recording
// identifies it. On the Qwen3-32B warm-up alone the fitted slope is 0.003 ms
// per sequence and removes 0.4% of the residuals' error, which the gates
// refuse; it takes the warm-up and the 1k-prompt A-off phase together (n_roof
// 120 per rank, 0.034 ms per sequence) to read it, so a recording of one
// shape cannot. A replay turns it on by name.
//
// saturation.SwitchITLLineMeanFillSEGate is planner-only and on here,
// provisional: the decode line read per group at its minute-mean fill, its
// full fit gated on the slope's standard error. On its pre-registered DEV
// score it formed a line in every 30-minute window of five production
// days, where the spread gate formed one in 0-89%, predicted each held-out
// day's decode ITL to |ln| q50 0.026-0.031 and q90 0.066-0.080, and asked
// no fewer decode replicas than before in any day-plan bucket. The
// controller's constructor keeps it off (issue #169 tracks the backport).
//
// Three planner-only switches are listed off, so that one list names them
// (issue llm-d-incubation/llm-d-scaling-manager#561):
//
//   - saturation.SwitchITLSequenceAxis: a decode line by the running
//     sequences where the fill cannot carry it (the batch cap binds before
//     the KV). On the 2026-11-28 DEV score the aggregated MoE day it was
//     built for moved but missed its pre-registered bar, and six Qwen3-32B
//     knee jobs changed their at-replicas self-check, so it is held off.
//   - saturation.SwitchITLAggregatedPrefillShare: the prefill share of an
//     aggregated step priced on that line. It acts only through the
//     sequence axis, so it does nothing while the axis is off.
//   - saturation.SwitchITLLineRowWeighted: the full ITL line weighted, each
//     reading by its replica's generation token rate over its window, where
//     every reading carries one (itl.Admission.RowWeighted). The pinned
//     fit is not changed. The line by sequences weights each group's mean
//     by its readings (itl.SequenceReadings.Fit). On the same score
//     no class passed (every lab and client cell is anecdotal under rule
//     A1), and pooled over every job the fill line's TTFT and TPOT tails
//     (p90, p95) read worse beyond the noise floor.
//
// saturation.SwitchShareSplitCappedBacklog is not listed: it publishes the
// claim the utilization-share split reads for a growing engine queue
// (AnalyzerResult.RoleSplitDemand), and the capacity planner runs no share
// split, so on it would change nothing the planner computes. It stays off
// here as in the controller's constructor.
//
// saturation.SwitchITLFloorCapsLearnedB is not listed: a learned B above the
// floor below the band dropped. Scored once on recorded folds under a
// pre-registration, it failed its rule (it newly refused folds where the
// dropped B left the floor intercept unread), so it is off here as in the
// controller's constructor.
//
// Two controller switches, on from their constructor, are turned off here:
//
//   - saturation.SwitchITLBaselineFromFloor: a decode line with no full fit
//     pinned through the floor read below the band in the last 30 minutes,
//     not the 6 ms default B (issue
//     llm-d-incubation/llm-d-scaling-manager#169 item 1, on from the
//     constructor since #318, after a GPU check of the controller's decode
//     asks). The planner keeps such a line on the default and refuses it
//     (PinnedDefaultB), as v0.12.2 did; --assume-itl-b floor prices it
//     through the floor's B and flags every figure on it AssumedITLB. On,
//     the planner priced 14 backtest TPOT steps it had refused, on seven
//     recordings, more than 20% under what was measured (ttft-three-pods at
//     0.33 to 0.46 of measured), with no flag saying B was not measured, and
//     judged pd-restart's decode under-provisioned where it had not judged
//     it (issue llm-d-incubation/llm-d-scaling-manager#318).
//   - saturation.SwitchITLFloorBaselineHeld: a decode line with no full fit
//     keeps the B it last read from its floor below the band after the
//     floor's readings are 30 minutes old (issue
//     llm-d-incubation/llm-d-scaling-manager#333). On from the controller's
//     constructor, for a fleet held in the band. It holds nothing with the
//     floor off; it is off here in its own right too: held, it priced
//     decode on hours of the staircase and three-pods recordings the planner
//     refused, and no check yet says those figures do not read under what
//     was measured.
//
// Two controller switches take the planner's rules, on here and off from the
// controller's constructor (issue llm-d-incubation/llm-d-scaling-manager#169,
// audit rows 3 and 4):
//
//   - saturation.SwitchRoleWiseScaleDown: each P/D role's scale-down decided
//     on its own, as SmallestFleet sizes each role, at most half the spare a
//     cycle (analyzerTuning.plannerRules.shedFraction). No replay runs the
//     optimizer, this one or a controller replay, so nothing here reads it
//     and no replay validates it; only an engine-level run does.
//   - saturation.SwitchDecodeAtPlannerFill: a decode replica priced at the fill
//     the planner's reader answers on the controller's inputs
//     (whatif.RateForTPOT with a TPOT objective, whatif.KneeRate without),
//     not at a learned k2 under it, once decode has read no saturation for
//     analyzerTuning.plannerRules.recentSaturation (30 minutes by default);
//     until then at the k2. On here, so the replay holds the fill on the
//     same reading.
//
// saturation.SwitchDecodeFallbackLine is planner-only and on here,
// provisional: a decode variant with no line of its own, or one on the
// default intercept, is priced on the line through the floor below the band
// and its readings' slope about it, every figure flagged
// whatif.DecodeFallbackLine with the band whatif.DecodeFallbackBand
// calibrates on recordings where the full line is known. The planner always
// answers; the band says how far off. The analyzer does not read it.
//
// The controller's two step-budget switches are on here and, since their
// held-out lab arm, on from their constructors too (docs/proposals/shared-knee.md, step 2, "Batch and step
// budget"): saturation.SwitchMuAtStepBudget holds the derived mu's batch, and
// slo.SwitchCapAtStepBudget the slo analyzer's, to ceil(budget / (1 + k)),
// the batch the planner's knee is already held to
// (saturation.SwitchPlannerCapAtStepBudget). All three read
// whatif.StepBudgetCap on the same engine flags, so the planner's replay of
// the controller prices the batch its knee prices. They only lower a cap,
// and no committed recording runs a budget under its cap times 1 + k, so no
// golden moves. Both now read the corrected cap with the live acceptance
// (whatif.StepBudgetCapMix).
//
// saturation.SwitchPlannerKVAtSaturation is planner-only and off here too
// in v0.14.1 (docs/proposals/shared-knee.md, step 3): the decode knee's
// slots held to the measured k2 the controller prices on, floor(k2 /
// KVreq), where one was measured. It moves planner decode counts on any
// fleet that saturated before and has no scored check yet, so it waits for
// one (the v0.14.1 switch audit).
//
// The resource rows (shared knee, step 6: each engine pod's and
// request-path pod's CPU and memory against its limits,
// VariantState.Resources) are read in both. Of their cap switches only
// saturation.SwitchCapAtMemory is on, here and in the controller (the limit
// is stated and exact). saturation.SwitchCapAtCPU and
// saturation.SwitchCapAtKVTransfer are off in both: the rows report, flagged
// OnsetUnvalidated where they show an onset, and cap nothing. The onset
// detector (whatif.OnsetOf) was refuted on the lab curves (it missed the
// transfer's saturation and read a CPU onset that was not there), so no cap
// rests on it yet.
//
// slo.SwitchPlannerKVTier is planner-only and off here too in v0.14.1
// (docs/proposals/shared-knee.md, step 4): the prefill knee lowered by the
// CPU KV tier's hit at the rate priced, where the prompt window read the
// computed share rising with the tier's store rate; elsewhere a lower bound
// that moves no knee. The production days' tiers never saturated, so their
// knees hold; a fleet priced at another prefill count with the hit at count
// on prices the tier's stated size too. Its scored check could not run
// (the lab's tier pair is aggregated and exported no residency
// histograms), so it waits for one.
// saturation.SwitchPlannerKVTransfer is planner-only and off here too in
// v0.14.1, unscored like the tier
// (docs/proposals/shared-knee.md, step 5): each decode pod of a variant whose
// arguments name a KV connector or an offload is read for its transfer, and
// the transfer's row (saturation.SaturationAnalyzer.KVTransferRow) is read
// from those points and the transfer-capacity window. Its knee is a lower
// bound wherever the link never reached its onset, so it never sets knee_r
// there (whatif.KneeOfResources).
// saturation.SwitchDecodeFallbackBandByClass and SwitchDecodeClassPrior are
// on here, provisional (issue llm-d-incubation/llm-d-scaling-manager#638):
// the fallback's band is its class's, and a decode the fallback cannot
// price is priced on its class's prior, both with calibrated bands. The
// analyzer reads the prior, off from its constructor (issue #169).
func PlannerSwitches() map[string]map[string]bool {
	return map[string]map[string]bool{PackageSaturation: {
		saturation.SwitchPrefillALowLoadPerRank:       true,
		saturation.SwitchPrefillAEngineTiming:         true,
		saturation.SwitchPrefillQueueByCapacity:       true,
		saturation.SwitchPrefillFBusyMinutes:          true,
		saturation.SwitchPrefillFPooledMinutes:        true,
		saturation.SwitchPrefillALowLoadByRate:        true,
		saturation.SwitchPrefillAMedianOverhead:       true,
		saturation.SwitchITLAdaptiveBandFloor:         true,
		saturation.SwitchPrefillVPFloorServed:         true,
		saturation.SwitchPrefillVPServedUnqueued:      true,
		saturation.SwitchPlannerCapAtStepBudget:       true,
		saturation.SwitchMuAtStepBudget:               true,
		saturation.SwitchPlannerKVAtSaturation:        false,
		saturation.SwitchCapAtMemory:                  true,
		saturation.SwitchCapAtCPU:                     false,
		saturation.SwitchCapAtKVTransfer:              false,
		saturation.SwitchPlannerKVTransfer:            false,
		saturation.SwitchStepBudgetPromptReading:      true,
		saturation.SwitchStepBudgetDecodeReading:      true,
		saturation.SwitchBacktestStepOutputDispersion: true,
		saturation.SwitchKVResidentOwnContext:         true,
		saturation.SwitchQueueDrainFluidAfterStart:    true,
		saturation.SwitchITLBandIntercept:             true,
		saturation.SwitchITLBandConformal:             true,
		saturation.SwitchITLBandHeldTier:              true,
		saturation.SwitchITLSequenceAxis:              false,
		saturation.SwitchITLAggregatedPrefillShare:    false,
		saturation.SwitchITLLineRowWeighted:           false,
		saturation.SwitchITLLineMeanFillSEGate:        true,
		saturation.SwitchFloorTrustOnShrinkingQueue:   true,
		saturation.SwitchStartKeepsAdmittedStarts:     true,
		saturation.SwitchITLBaselineFromFloor:         false,
		saturation.SwitchITLFloorBaselineHeld:         false,
		saturation.SwitchRoleWiseScaleDown:            true,
		saturation.SwitchDecodeAtPlannerFill:          true,
		saturation.SwitchTPOTAnalyticTail:             true,
		saturation.SwitchDecodeFallbackLine:           true,
		// The derived k2 at its windowed median: on from the constructor
		// (provisional), off here. Its pre-registration passed it as shipped
		// and failed it with this recipe on the reversal bar alone, so the
		// recipe's controller replay keeps it off.
		saturation.SwitchK2DerivedWindowMedian:     false,
		saturation.SwitchDecodeFallbackBandByClass: true,
		saturation.SwitchDecodeClassPrior:          true,
	}, PackageSLO: {
		// The slo analyzer sizes beside saturation, as in the controller.
		slo.SwitchSLOSizes:                  true,
		slo.SwitchTTFTHopUnqueued:           true,
		slo.SwitchTTFTStreamSplit:           true,
		slo.SwitchTTFTDecodeSpeculatingHeld: true,
		slo.SwitchSpecAcceptedAtMostK:       true,
		slo.SwitchTPOTAnalyticTail:          true,
		slo.SwitchCapAtStepBudget:           true,
		slo.SwitchPlannerKVTier:             false,
		slo.SwitchTTFTRouterWaitInPrefill:   whatif.DefaultRouterWaitInPrefill,
		slo.SwitchTTFTImbalanceAcrossCounts: whatif.DefaultPlannerImbalanceAcrossCounts,
		slo.SwitchV2EmptyGateAbstains:       true,
		slo.SwitchV2HeldOutFoldSpread:       whatif.DefaultRankMixtureHeldOutFoldSpread,
		// v2's tail switches, off: six have passed no scored check. The
		// seventh, the structural TTFT's level, is on by default in the
		// planner's backtests only (whatif.DefaultPlannerStructuralLevel,
		// provisional: client CV), never here: its level is a step's
		// measured queue, so fleet pricing at any other load refuses with it
		// (whatif TestStructuralLevel_FleetPricingRefusesAnUnmeasuredLoad).
		// The planner's backtest --rank-mixture-measured-shape,
		// --rank-mixture-fit-p90-closure, --rank-mixture-kv-wait-mean,
		// --rank-mixture-per-request-slope, --rank-mixture-slowest-pod and
		// --rank-mixture-structural take their defaults from here.
		slo.SwitchV2MeasuredShape:    false,
		slo.SwitchV2FitP90Closure:    false,
		slo.SwitchV2KVWaitMean:       false,
		slo.SwitchV2CoordinatorParts: false,
		slo.SwitchV2PerRequestSlope:  false,
		slo.SwitchV2SlowestPod:       false,
		slo.SwitchV2Structural:       false,
		slo.SwitchV2StructuralLevel:  false,
		slo.SwitchV2ShareLoadCurve:   whatif.DefaultRankMixtureShareLoadCurve,
		slo.SwitchLatencyEstimates:   true,
		slo.SwitchV2NLLine:           true,
		slo.SwitchV2KVHold:           true,
		slo.SwitchV2RemainderSpread:  true,
		slo.SwitchClassTable:         true,
		slo.SwitchTPOTBelowBand:      true,
		slo.SwitchOnlineLatency:      true,

		// The aggregated chunked TTFT, off as the planner's v2agg default
		// (whatif.DefaultRankMixtureAggChunked: it failed its pre-registered
		// DEV score); off from the slo analyzer's constructor too.
		slo.SwitchV2AggChunked: whatif.DefaultRankMixtureAggChunked,
		// The TTFT fallback with a band: the default TTFT refused every
		// test step of three of four client development days for want of
		// V_P (a fleet that never queued for capacity) or of a. The rule
		// is to answer, with a band.
		slo.SwitchTTFTFallbackBand: true,
	}}
}

// withPlannerSwitches is sw with every switch of PlannerSwitches it does not
// set, so a caller's own setting of one wins (a test turns one off).
func withPlannerSwitches(sw map[string]map[string]bool) map[string]map[string]bool {
	out := make(map[string]map[string]bool, len(sw)+1)
	for pkg, set := range sw {
		out[pkg] = maps.Clone(set)
	}
	for pkg, set := range PlannerSwitches() {
		if out[pkg] == nil {
			out[pkg] = map[string]bool{}
		}
		for name, on := range set {
			if _, ok := out[pkg][name]; !ok {
				out[pkg][name] = on
			}
		}
	}
	return out
}

// StateAt replays recording through the analyzers (in Normal mode, whatever
// opts.Mode says), with the planner's switches on where opts does not set
// them (PlannerSwitches), and returns the state of the model q names after q's
// cycle. A *QueryError is a model the recording does not hold or names
// ambiguously, or a cycle past its last; any other error is a recording
// that does not replay.
//
// The model and its cycle are resolved first, from the recording's
// saturation Analyze events alone, so the last cycle is a cycle number like
// any other: the replay stops there and the state is read once.
func StateAt(ctx context.Context, recording []byte, opts Options, q StateQuery) (*State, error) {
	return StateFrom(ctx, BytesSource(recording), opts, q)
}

// StateFrom is StateAt of the recording src opens, read in two passes and
// never held: one to resolve the model and its cycles, one to replay to the
// cycle.
func StateFrom(ctx context.Context, src Source, opts Options, q StateQuery) (*State, error) {
	st, _, err := StatesFrom(ctx, src, opts, q, nil)
	return st, err
}

// StatesFrom is StateFrom, and in the same replay the state at each of the
// earlier cycles also names, given the cycle q answers at: what StateFrom
// would answer at each, from one pass. A cycle at or past q's, or below 1,
// is not read; a nil also reads none.
func StatesFrom(ctx context.Context, src Source, opts Options, q StateQuery, also func(cycle int) []int) (*State, map[int]*State, error) {
	st, early, _, err := StatesRead(ctx, src, opts, q, also, ReadOptions{})
	return st, early, err
}

// ReadOptions is what StatesRead reads beside the states, or has read
// already.
type ReadOptions struct {
	// Models is the model q names counted in a pass the caller made over the
	// same recording (ModelCounter), nil to count them in a pass of its own.
	Models *ModelCounter
	// Series, when set, has the replay collect, in its own pass, every
	// series a plan of the model may read (SeriesSet).
	Series *SeriesWant
	// Start is the recording's start line as a pass the caller made over
	// the same recording decoded it, nil to decode it in the replay: the
	// replay reads it in place of the line's data, so the line is decoded
	// once.
	Start *learnrec.Start
}

// StatesRead is StatesFrom, with the model counted where ro.Models counted
// it, and with ro.Series every series of the model read in the replay's own
// pass (SeriesSet), each line decoded once for every reader; the set is nil
// without ro.Series. With both, the recording is read once.
func StatesRead(ctx context.Context, src Source, opts Options, q StateQuery, also func(cycle int) []int,
	ro ReadOptions) (*State, map[int]*State, *SeriesSet, error) {
	if q.Cycle < 0 {
		return nil, nil, nil, queryErrorf("cycle %d, want 1 or more, or 0 for the last", q.Cycle)
	}
	models := ro.Models
	if models == nil {
		models = NewModelCounter(q)
		if err := scan(src, models.observe); err != nil {
			return nil, nil, nil, err
		}
	}
	ns, model, total, err := models.Model()
	if err != nil {
		return nil, nil, nil, err
	}
	var set *SeriesSet
	if ro.Series != nil {
		set = newSeriesSet(ns, model, *ro.Series)
		opts.series = set
	}
	cycle := q.Cycle
	if cycle == 0 {
		cycle = total
	}
	if cycle > total {
		return nil, nil, nil, queryErrorf("cycle %d asked for, and the recording holds %d of %s/%s", cycle, total, ns, model)
	}
	early := map[int]bool{}
	if also != nil {
		for _, c := range also(cycle) {
			if c >= 1 && c < cycle {
				early[c] = true
			}
		}
	}
	stateOptions(&opts, ro.Start)
	sr := newStatesReader(&opts, ns, model, cycle, func(n int) bool { return early[n] })
	// The model's count read every line: the recording reads.
	if _, err := replayFrom(ctx, src, opts); err != nil {
		return nil, nil, nil, err
	}
	st, out, err := sr.finish(cycle, total)
	if err != nil {
		return nil, nil, nil, err
	}
	return st, out, set, nil
}

// stateOptions is opts as a replay read for its states runs: in Normal mode,
// with the planner's switches where opts sets none, writing no recording of
// its own, from the start line start decoded (nil to decode it).
func stateOptions(opts *Options, start *learnrec.Start) {
	opts.Mode = Normal
	opts.Switches = withPlannerSwitches(opts.Switches)
	opts.start = start
	opts.discardRecording = true
	opts.sloOptional = true
}

// snap is a state read before the replay's end, with what the closing of a
// state reads as of its cycle.
type snap struct {
	st                       *State
	windows, engine, arrived int
	itlMeans                 int
	rows, fit                map[string][]whatif.LineRow
	below                    map[string]belowBand
	ratios                   map[string]float64
	maxFill                  map[string]float64
	sequences                map[string]itl.SequenceLine
}

// statesReader is what a replay read for its states reads beside the
// analyzers, as the replay goes (newStatesReader).
type statesReader struct {
	// finish is the state at cycle, once the replay stopped there, and the
	// earlier states read on the way, given the model's total cycles.
	finish func(cycle, total int) (*State, map[int]*State, error)
	// snapshot is the state read at cycle on the way, taken out of the
	// reader, as if the recording held total cycles of the model; false
	// where none was read there.
	snapshot func(cycle, total int) (*State, bool)
	// err is the error that stopped the reading, if any.
	err func() error
}

// newStatesReader sets opts.stop to read the states of ns/model as the
// replay goes: the state at cycle, where the replay stops, and the one at
// each earlier cycle n early(n) asks for. opts is stateOptions's.
func newStatesReader(opts *Options, ns, model string, cycle int, early func(n int) bool) *statesReader {
	snaps := map[int]*snap{}
	var (
		st       *State
		stateErr error
		n        int
		firstAt  time.Time
		windows  []whatif.TPOTWindow
		engine   []whatif.TPOTWindow
		itlMeans []float64
		shapes   = map[string][]shapeSample{}
		resident = map[string][]residentSample{}
		satTally = map[string]whatif.SaturationTally{}
		ttft     = newTTFTSamples(opts.Switches[PackageSLO][slo.SwitchTTFTHopUnqueued])
		lines    = newLineSamples()
		batch    = newBatchSamples(opts.Switches[PackageSaturation][saturation.SwitchITLBatchTerm])
		cycleAt  = map[time.Time]int{}
		arrivals []float64
		serving  = map[string][]int{}
		times    []time.Time
		ranges   = map[string]ShapeRange{}
		series   = map[string][]CycleShape{}
		steps    = map[string]*capacity.StepTokens{}
	)
	ttft.promptSupport = opts.Switches[PackageSLO][slo.SwitchTTFTPromptSupport]
	ttft.chunkedTail = opts.Switches[PackageSLO][slo.SwitchTTFTChunkedTailPS]
	ttft.queueTail = opts.Switches[PackageSLO][slo.SwitchTTFTPrefillQueueTail]
	ttft.v3 = ttft.queueTail && opts.Switches[PackageSLO][slo.SwitchTTFTPrefillV3]
	ttft.hopWindowMeans = opts.Switches[PackageSLO][slo.SwitchTTFTHopWindowMeans]
	ttft.streamSplit = opts.Switches[PackageSLO][slo.SwitchTTFTStreamSplit]
	// Read once: the switches are set before the replay starts.
	lineAtFloor := opts.Switches[PackageSaturation][saturation.SwitchITLLineAtFloor]
	bandIntercept := opts.Switches[PackageSaturation][saturation.SwitchITLBandIntercept]
	bandConformal := opts.Switches[PackageSaturation][saturation.SwitchITLBandConformal]
	// heldTier keeps, per variant, the last cycle's fit at the full or the
	// pinned tier, for the band of a line the tracker holds
	// (VariantState.HeldBand).
	heldTier := opts.Switches[PackageSaturation][saturation.SwitchITLBandHeldTier]
	carried := map[string]HeldBand{}
	// holds keeps each decode variant's last fallback line (FallbackHold).
	holds := map[string]FallbackHold{}
	censored := opts.Switches[PackageSaturation][saturation.SwitchTPOTRatioCensored]
	residence := opts.Switches[PackageSaturation][saturation.SwitchDecodeResidencePull]
	burst := opts.Switches[PackageSaturation][saturation.SwitchDecodeBurstFill]
	fallback := opts.Switches[PackageSaturation][saturation.SwitchDecodeFallbackLine]
	bandByClass := opts.Switches[PackageSaturation][saturation.SwitchDecodeFallbackBandByClass]
	classPrior := opts.Switches[PackageSaturation][saturation.SwitchDecodeClassPrior]
	priorStacked := opts.Switches[PackageSaturation][saturation.SwitchDecodeClassPriorStacked]
	acceptedAtMostK := opts.Switches[PackageSLO][slo.SwitchSpecAcceptedAtMostK]
	stepSpread := opts.Switches[PackageSaturation][saturation.SwitchBacktestStepOutputDispersion]
	ownContext := opts.Switches[PackageSaturation][saturation.SwitchKVResidentOwnContext]
	stepBudgetPrompts := opts.Switches[PackageSaturation][saturation.SwitchStepBudgetPromptReading]
	stepBudgetScheduled := opts.Switches[PackageSaturation][saturation.SwitchStepBudgetDecodeReading]
	seqAxis := opts.Switches[PackageSaturation][saturation.SwitchITLSequenceAxis]
	lines.seqAxis = seqAxis
	rowWeighted := opts.Switches[PackageSaturation][saturation.SwitchITLLineRowWeighted]
	prefillShare := seqAxis && opts.Switches[PackageSaturation][saturation.SwitchITLAggregatedPrefillShare]
	ttft.prefixAttention = opts.Switches[PackageSLO][slo.SwitchTTFTPrefixAttention]
	ttft.computedHit = opts.Switches[PackageSLO][slo.SwitchTTFTComputedHit]
	ttft.tierLoad = opts.Switches[PackageSLO][slo.SwitchTTFTTierLoad]
	ttft.fallback = opts.Switches[PackageSLO][slo.SwitchTTFTFallbackBand]
	ttft.fallbackBelowFloor = opts.Switches[PackageSLO][slo.SwitchTTFTFallbackBelowFloor]
	ttft.tierKVWait = opts.Switches[PackageSLO][slo.SwitchTTFTTierKVWait]
	ttft.psByEngine = opts.Switches[PackageSLO][slo.SwitchTTFTPSByEngine]
	ttft.pullWork = opts.Switches[PackageSLO][slo.SwitchTTFTPullWork]
	ttft.servedOn = opts.Switches[PackageSaturation][saturation.SwitchPrefillVPServedUnqueued]
	ttft.vpAtServed = opts.Switches[PackageSaturation][saturation.SwitchPrefillVPAtServedWork]
	ttft.hitAtCount = opts.Switches[PackageSaturation][saturation.SwitchPrefillHitAtCount]
	ttft.kvTier = opts.Switches[PackageSLO][slo.SwitchPlannerKVTier]
	ttft.cachedTokenCost = opts.Switches[PackageSLO][slo.SwitchTTFTCachedTokenCost]
	ttft.specHeld = opts.Switches[PackageSLO][slo.SwitchTTFTDecodeSpeculatingHeld]
	// SwitchITLPerToken is on from the saturation analyzer's constructor: a
	// replay that does not name it fits the line per accepted token.
	perToken, named := opts.Switches[PackageSaturation][saturation.SwitchITLPerToken]
	ttft.itlPerToken = perToken || !named
	opts.stop = func(r *replayer, ev learnrec.RawEvent) bool {
		if ev.Kind != saturation.KindAnalyze {
			return false
		}
		// The replay applied the event before asking: its input is the one
		// it decoded there.
		_, in, err := r.analyzedOf(ev)
		if err != nil {
			stateErr = err
			return true
		}
		if in.Namespace != ns || in.ModelID != model {
			return false
		}
		// The cycle's policy as the saturation analyzer read it: with the
		// band floor it adapted (saturation.SwitchITLAdaptiveBandFloor), so
		// every reader of the band below reads the line's.
		in.Config = r.analyzedPolicy(in)
		n++
		if n == 1 {
			firstAt = ev.Now
		}
		cycleAt[ev.Now] = n
		// The variants whose line the analyzer reads at the busiest rank
		// (saturation.SwitchMoEBusiestRank): every fill below is read there.
		busiest := func(variant string) bool {
			rec := r.store.Get(in.Namespace, in.ModelID, variant)
			return rec != nil && r.sat.BusiestRankFillFor(rec.EngineParams)
		}
		fill, fillOK := decodeFill(in.ReplicaMetrics, rolesOf(in), busiest)
		arrivals = append(arrivals, in.ArrivalRate)
		noteServing(serving, in.VariantStates, len(arrivals))
		times = append(times, ev.Now)
		if w, ok := tpotWindow(in.RouterLatency); ok {
			windows = append(windows, withFill(w, fill, fillOK))
		}
		if w, ok := engineTPOTWindow(in.ReplicaMetrics, rolesOf(in),
			itlStepsFor(r.store, in), maxAccepted(r.store, in, acceptedAtMostK)); ok {
			engine = append(engine, withFill(w, fill, fillOK))
		}
		if l := latencyOf(in, ev.Now, SeriesVariants{}); l.EngineITLMean > 0 && whatif.Finite(l.EngineITLMean) {
			itlMeans = append(itlMeans, l.EngineITLMean)
		}
		noteShapes(shapes, in.ReplicaMetrics, n)
		noteRanges(ranges, shapes, n)
		noteSeries(series, shapes, n)
		since := stepTokensWindow
		if len(times) > 1 {
			since = times[len(times)-1].Sub(times[len(times)-2])
		}
		noteStepTokens(steps, in.ReplicaMetrics, since, stepBudgetPrompts, scheduledK(r.store, in, stepBudgetScheduled))
		noteResident(resident, in, n)
		noteSaturation(satTally, in, r.store)
		ttft.note(in, n, ev.Now)
		args := func(variant string) string {
			if rec := r.store.Get(in.Namespace, in.ModelID, variant); rec != nil {
				return rec.EngineParams.ArgsTag()
			}
			return ""
		}
		sglang := func(variant string) bool {
			rec := r.store.Get(in.Namespace, in.ModelID, variant)
			return rec != nil && rec.EngineParams != nil && rec.EngineParams.Engine == inferenceengine.EngineSGLang
		}
		ttft.noteJoint(in, ev.Now, args, sglang)
		lines.steps = itlStepsFor(r.store, in)
		lines.note(in, n, ev.Now, busiest, maxAccepted(r.store, in, acceptedAtMostK))
		for _, rep := range r.sat.LearnerReports()[in.Namespace+"|"+in.ModelID] {
			if rep.Learner != learn.ITL {
				continue
			}
			if t := saturation.ITLTier(rep.Source, false); t == whatif.TierOLS || t == whatif.TierPinnedB {
				lines.noteOwnFit(rep.Variant, ev.Now)
			}
			if heldTier {
				if hb, ok := r.heldBandOf(in, rep, ev.Now); ok {
					carried[rep.Variant] = hb
				}
			}
		}
		if fallback {
			r.noteFallbackHolds(holds, in, lines, ev.Now)
		}
		batch.note(in)
		ttft.noteTerm(in, ev.Now, args)
		if n == cycle || early(n) {
			s := r.stateOf(in, n, ev.Now, shapes)
			for i := range s.Variants {
				v := &s.Variants[i]
				v.ShapeRange = ranges[v.Variant]
				v.ShapeSeries = slices.Clone(series[v.Variant])
				if s := steps[v.Variant]; s != nil {
					v.StepTokens = s.Clone()
				}
				v.stepBudgetPrompts = stepBudgetPrompts
				v.stepBudgetScheduled = stepBudgetScheduled
				if domain.CanonicalRole(v.Role) != domain.RolePrefill {
					v.Resident = residentOf(resident[v.Variant], v.Shape, ownContextFor(ownContext, v.Params))
				}
				v.HeldBand = heldBandFor(*v, carried, heldTier)
				v.FallbackHold = holds[v.Variant]
				v.SaturationEvents = satTally[v.Variant].Counts()
			}
			// The window's first cycle, for the age of a V_P read before the
			// samples kept (PrefillState.WindowFrom); set again below.
			s.FirstAt = firstAt
			r.fillTTFT(s, in, ttft)
			batch.fit(s)
			// The replay applied the cycle's Analyze before asking: its
			// result is the cycle's.
			if res, ok := r.Result(domain.SaturationAnalyzerName, in.Namespace, in.ModelID); ok {
				s.RoleStartSeconds, s.RoleStartSeeded = maps.Clone(res.RoleStartSeconds), maps.Clone(res.RoleStartSeeded)
			}
			if q, on := r.sat.StartQuantileSecondsByRole(in, saturation.StartLeadQuantile); on {
				s.StartLead = &StartLead{DetectionSeconds: r.settle.interval.Seconds(), RoleStartQuantileSeconds: q,
					WarmUpSeconds: saturation.JoinedReplicaWindow.Seconds()}
			}
			if n == cycle {
				st = s
				return true
			}
			sn := &snap{st: s, windows: len(windows), engine: len(engine), itlMeans: len(itlMeans), arrived: len(arrivals),
				rows: map[string][]whatif.LineRow{}, fit: map[string][]whatif.LineRow{}, below: map[string]belowBand{}, ratios: map[string]float64{},
				maxFill: map[string]float64{}, sequences: map[string]itl.SequenceLine{}}
			for _, v := range s.Variants {
				sn.rows[v.Variant] = slices.Clone(lines.rows(v.Variant))
				v.ReadingsFrom, v.ReadingsTo = cyclesSpanned(v.LineReadings, cycleAt)
				sn.fit[v.Variant] = lines.fitRows(v)
				itlSec, fill := lines.leastBelowBand(v.Variant)
				least, byCount := lines.belowBandLeastSequences(v.Variant)
				sn.below[v.Variant] = belowBand{itlSec: itlSec, fill: fill, least: least, most: lines.belowBandMostSequences(v.Variant), byCount: byCount,
					measured: lines.below.MostSequences(v.Variant)}
				sn.ratios[v.Variant] = lines.busiestRatio(v.Variant)
				sn.maxFill[v.Variant] = lines.maxFill[v.Variant]
				sn.sequences[v.Variant] = lines.sequenceLineOf(v.Variant, seqAxis, rowWeighted)
			}
			snaps[n] = sn
		}
		return false
	}
	alwaysAnswer := opts.Switches[PackageSLO][slo.SwitchAlwaysAnswer]
	// finishSnap closes the state read at a cycle on the way (snaps), as if
	// the recording held total cycles of the model.
	finishSnap := func(sn *snap, total int) *State {
		s := sn.st
		s.FirstAt, s.Cycles = firstAt, total
		s.TPOTWindows, s.EngineTPOTWindows = slices.Clone(windows[:sn.windows]), slices.Clone(engine[:sn.engine])
		s.EngineITLMeans = slices.Clone(itlMeans[:sn.itlMeans])
		s.ArrivalRates = slices.Clone(arrivals[:sn.arrived])
		s.ServingReplicas = servingUpTo(serving, sn.arrived)
		s.TPOTRatioCensored, s.DecodeResidencePull, s.DecodeBurstFill = censored, residence, burst
		s.StepOutputDispersion, s.DecodeFallbackLine = stepSpread, fallback
		s.DecodeFallbackBandByClass, s.DecodeClassPrior, s.DecodeClassPriorStacked = bandByClass, classPrior, priorStacked
		s.AlwaysAnswer = alwaysAnswer
		s.SequenceAxis, s.AggregatedPrefillShare = seqAxis, prefillShare
		s.CycleTimes = slices.Clone(times[:sn.arrived])
		for i := range s.Variants {
			s.Variants[i].ReadingsFrom, s.Variants[i].ReadingsTo = cyclesSpanned(s.Variants[i].LineReadings, cycleAt)
			s.Variants[i].LineRows = sn.rows[s.Variants[i].Variant]
			s.Variants[i].FitRows = sn.fit[s.Variants[i].Variant]
			b := sn.below[s.Variants[i].Variant]
			s.Variants[i].BelowBandITL, s.Variants[i].BelowBandFill = b.itlSec, b.fill
			s.Variants[i].BelowBandLeastSequences, s.Variants[i].BelowBandByCount = b.least, b.byCount
			s.Variants[i].BelowBandMostSequences, s.Variants[i].MeasuredSequences = b.most, b.measured
			s.Variants[i].BusiestRankRatio = sn.ratios[s.Variants[i].Variant]
			s.Variants[i].MaxFill = sn.maxFill[s.Variants[i].Variant]
			s.Variants[i].SequenceLine = sn.sequences[s.Variants[i].Variant]
			s.Variants[i].liftToFloor(lineAtFloor && s.disaggregated())
			s.Variants[i].BandIntercept = bandIntercept
			s.Variants[i].BandConformal = bandConformal
		}
		return s
	}
	finish := func(cycle, total int) (*State, map[int]*State, error) {
		if stateErr != nil {
			return nil, nil, fmt.Errorf("learnreplay: %w", stateErr)
		}
		if st == nil {
			return nil, nil, fmt.Errorf("learnreplay: the replay ended after %d of the %d cycles of %s/%s", n, cycle, ns, model)
		}
		st.FirstAt, st.TPOTWindows, st.EngineTPOTWindows, st.Cycles = firstAt, windows, engine, total
		st.EngineITLMeans = itlMeans
		st.ArrivalRates, st.ServingReplicas = arrivals, servingUpTo(serving, len(arrivals))
		st.CycleTimes, st.TPOTRatioCensored, st.DecodeResidencePull, st.DecodeBurstFill = times, censored, residence, burst
		st.StepOutputDispersion, st.DecodeFallbackLine = stepSpread, fallback
		st.DecodeFallbackBandByClass, st.DecodeClassPrior, st.DecodeClassPriorStacked = bandByClass, classPrior, priorStacked
		st.AlwaysAnswer = alwaysAnswer
		st.SequenceAxis, st.AggregatedPrefillShare = seqAxis, prefillShare
		for i := range st.Variants {
			st.Variants[i].ReadingsFrom, st.Variants[i].ReadingsTo = cyclesSpanned(st.Variants[i].LineReadings, cycleAt)
			st.Variants[i].LineRows = lines.rows(st.Variants[i].Variant)
			st.Variants[i].FitRows = lines.fitRows(st.Variants[i])
			st.Variants[i].BelowBandITL, st.Variants[i].BelowBandFill = lines.leastBelowBand(st.Variants[i].Variant)
			st.Variants[i].BelowBandLeastSequences, st.Variants[i].BelowBandByCount = lines.belowBandLeastSequences(st.Variants[i].Variant)
			st.Variants[i].BelowBandMostSequences = lines.belowBandMostSequences(st.Variants[i].Variant)
			st.Variants[i].MeasuredSequences = lines.below.MostSequences(st.Variants[i].Variant)
			st.Variants[i].BusiestRankRatio = lines.busiestRatio(st.Variants[i].Variant)
			st.Variants[i].MaxFill = lines.maxFill[st.Variants[i].Variant]
			st.Variants[i].SequenceLine = lines.sequenceLineOf(st.Variants[i].Variant, seqAxis, rowWeighted)
			st.Variants[i].liftToFloor(lineAtFloor && st.disaggregated())
			st.Variants[i].BandIntercept = bandIntercept
			st.Variants[i].BandConformal = bandConformal
		}
		var out map[int]*State
		if len(snaps) > 0 {
			out = make(map[int]*State, len(snaps))
		}
		for c, sn := range snaps {
			out[c] = finishSnap(sn, total)
		}
		return st, out, nil
	}
	snapshot := func(cycle, total int) (*State, bool) {
		sn, ok := snaps[cycle]
		if !ok {
			return nil, false
		}
		delete(snaps, cycle)
		return finishSnap(sn, total), true
	}
	return &statesReader{finish: finish, snapshot: snapshot, err: func() error { return stateErr }}
}

// resolveModel is the model q names and how many saturation cycles the
// recording holds of it, read from its Analyze events without replaying
// them. It reads every line, so a recording that does not read is
// learnrec.Read's error.
func resolveModel(src Source, q StateQuery) (ns, model string, cycles int, err error) {
	c := NewModelCounter(q)
	if err := scan(src, c.observe); err != nil {
		return "", "", 0, err
	}
	return c.Model()
}

// ModelCounter counts the saturation cycles of the models a query names,
// from the Analyze events of a recording read in a pass of the caller's
// (Observe), for resolveModel's answer (Model): a reader that reads every
// line anyway, such as one that sums them, counts them in the same pass.
type ModelCounter struct {
	q      StateQuery
	counts map[[2]string]int
	// err is the first event that did not read; the count stops there.
	err error
}

// NewModelCounter is a counter of the models q names.
func NewModelCounter(q StateQuery) *ModelCounter {
	return &ModelCounter{q: q, counts: map[[2]string]int{}}
}

// Observe counts ev, the next event of the recording, in order.
func (c *ModelCounter) Observe(ev learnrec.RawEvent) {
	_, _ = c.observe(ev)
}

// observe is Observe as scan calls it: false, with the event's error, once
// an Analyze event does not read.
func (c *ModelCounter) observe(ev learnrec.RawEvent) (bool, error) {
	if c.err != nil {
		return false, c.err
	}
	if ev.Kind != saturation.KindAnalyze {
		return true, nil
	}
	id, err := analyzedModel(ev.Data)
	if err != nil {
		c.err = fmt.Errorf("learnreplay: seq %d %s: %w", ev.Seq, ev.Kind, err)
		return false, c.err
	}
	if c.q.ModelID != "" && id.ModelID != c.q.ModelID || c.q.Namespace != "" && id.Namespace != c.q.Namespace {
		return true, nil
	}
	c.counts[[2]string{id.Namespace, id.ModelID}]++
	return true, nil
}

// Model is the model the query names and how many saturation cycles the
// recording holds of it (resolveModel), or the error an event met.
func (c *ModelCounter) Model() (ns, model string, cycles int, err error) {
	if c.err != nil {
		return "", "", 0, c.err
	}
	q, counts := c.q, c.counts
	keys := make([]string, 0, len(counts))
	for k, c := range counts {
		ns, model, cycles = k[0], k[1], c
		keys = append(keys, k[0]+"/"+k[1])
	}
	slices.Sort(keys)
	switch {
	case len(keys) == 0 && q.ModelID == "":
		return "", "", 0, queryErrorf("the recording holds no saturation cycle")
	case len(keys) == 0:
		return "", "", 0, queryErrorf("the recording holds no cycle of model %q", q.ModelID)
	case len(keys) > 1:
		return "", "", 0, &QueryError{msg: fmt.Sprintf("the recording holds %s; name one with its namespace and model", strings.Join(keys, ", ")),
			Models: keys}
	}
	return ns, model, cycles, nil
}

// analyzedModel is the namespace and the model of a saturation Analyze
// event's input: two fields of it are all a scan reads, where learnrec's own
// decoder would hold every field to the type (the replay decodes the event in
// full). The two are found in the data, which a recording read has checked is
// JSON, without decoding the rest (learnrec.Raw.Member); data of another
// shape is read by encoding/json, as it was, for its error.
func analyzedModel(data json.RawMessage) (struct{ Namespace, ModelID string }, error) {
	var id struct{ Namespace, ModelID string }
	if in, ok := learnrec.Raw(data).Member("Input"); ok && len(in) > 0 && in[0] == '{' {
		ns, nsOK := in.Member("Namespace")
		model, modelOK := in.Member("ModelID")
		if nsOK && modelOK && isString(ns) && isString(model) &&
			json.Unmarshal(ns, &id.Namespace) == nil && json.Unmarshal(model, &id.ModelID) == nil {
			return id, nil
		}
	}
	var d struct {
		Input struct{ Namespace, ModelID string }
	}
	err := json.Unmarshal(data, &d)
	return d.Input, err
}

// isString reports whether the JSON value raw is a string.
func isString(raw learnrec.Raw) bool { return len(raw) > 0 && raw[0] == '"' }

// cyclesSpanned is the first and the last cycle readings were taken at: a
// reading is stamped with the clock of the Analyze that offered it.
func cyclesSpanned(readings []itl.Observation, cycleAt map[time.Time]int) (from, to int) {
	for _, o := range readings {
		c, ok := cycleAt[o.Timestamp]
		if !ok {
			continue
		}
		if from == 0 || c < from {
			from = c
		}
		to = max(to, c)
	}
	return from, to
}

// noteShapes keeps, per variant, the shape of each of its latest
// shapeCycles cycles with traffic: a row serving requests, or generating
// tokens, at the cycle.
//
// A cycle's spread of output lengths is read as every analyzer reads one
// (fleet.OutputMoments, which the saturation, slo and throughput analyzers'
// D calls): over the rows the lengths are averaged over, with their weights,
// and only when every one of them read the bound on E[O^2]. The planner's
// option is its weights: a row's rate counts only where the row says it read
// one (RequestRateKnown), where fleet.Mean's default counts any positive
// rate.
func noteShapes(shapes map[string][]shapeSample, rows []domain.ReplicaMetrics, cycle int) {
	type acc struct {
		weight, il, ol, hit, req float64
	}
	byVariant := map[string]*acc{}
	traffic := map[string]bool{}
	rate := func(rm domain.ReplicaMetrics) float64 {
		if rm.RequestRateKnown && rm.RequestRate > 0 {
			return rm.RequestRate
		}
		return 0
	}
	for _, rm := range rows {
		a := byVariant[rm.VariantName]
		if a == nil {
			a = &acc{}
			byVariant[rm.VariantName] = a
		}
		if rm.RunningRequests > 0 || rm.RequestRate > 0 || rm.GenerationTokenRate > 0 {
			traffic[rm.VariantName] = true
		}
		a.req += rate(rm)
	}
	// Rows weighted by their request rate, as the analyzers weight them, and
	// alike when none read one: a busy row of short requests and a quiet one
	// of long ones are one mean only by what each served.
	weightOf := func(rm domain.ReplicaMetrics) float64 {
		if byVariant[rm.VariantName].req > 0 {
			return rate(rm)
		}
		return 1
	}
	counted := func(rm domain.ReplicaMetrics) bool {
		return rm.AvgOutputTokens > 0 && weightOf(rm) > 0
	}
	for _, rm := range rows {
		if !counted(rm) {
			continue
		}
		a, w := byVariant[rm.VariantName], weightOf(rm)
		a.weight += w
		a.il += w * rm.AvgInputTokens
		a.ol += w * rm.AvgOutputTokens
		a.hit += w * rm.PrefixCacheHitRate
	}
	for v, a := range byVariant {
		if !traffic[v] || a.weight == 0 {
			continue
		}
		s := shapes[v]
		sample := shapeSample{cycle: cycle, il: a.il / a.weight, ol: a.ol / a.weight, hit: a.hit / a.weight, req: a.req}
		ofVariant := func(rm domain.ReplicaMetrics) bool { return rm.VariantName == v && counted(rm) }
		if _, squared, ok := fleet.OutputMoments(rows, ofVariant, fleet.WeightedBy(weightOf)); ok {
			sample.squared = squared
		}
		s = append(s, sample)
		if len(s) > shapeCycles {
			s = s[len(s)-shapeCycles:]
		}
		shapes[v] = s
	}
}

// shapeOf is a variant's measured shape: the mean of its latest shapeCycles
// cycles with traffic, each weighted by its request rate (equally when no
// cycle read one). The rows' own lengths are means over a window already;
// weighting by rate keeps a cycle of a light trickle from counting as much
// as one at load, and taking cycles with traffic only means a recording
// that ends idle is priced at the traffic it last served rather than at
// none.
//
// The spread is taken over the cycles that read it, with their own weights
// and their own mean, so a cycle with a row that read none (a rollout) costs
// the window that cycle and not its reading. Across a change of shape the
// window holds both, and their difference reads as spread: D reads high, and
// the question asks for more replicas, the side the planner may err on.
// Saturation prices D 1 there (resolvePricing); this mean is a mix of the two
// shapes too.
func shapeOf(samples []shapeSample) MeasuredShape {
	if len(samples) == 0 {
		return MeasuredShape{}
	}
	var total float64
	for _, s := range samples {
		total += s.req
	}
	var out MeasuredShape
	cycles := make([]fleet.OutputCycle, 0, len(samples))
	for _, s := range samples {
		w := 1 / float64(len(samples))
		if total > 0 {
			w = s.req / total
		}
		out.InputTokens += w * s.il
		out.OutputTokens += w * s.ol
		out.PrefixHitRate += w * s.hit
		cycles = append(cycles, fleet.OutputCycle{Weight: w, Mean: s.ol, Squared: s.squared})
	}
	// D pools the cycles that read E[O^2] (fleet.OutputPool's zero pool),
	// as a backtest step's own D pools its step.
	if d, ok := (fleet.OutputPool{}).Dispersion(cycles); ok {
		out.OutputDispersion = d
	}
	out.FromCycle, out.ToCycle, out.Cycles = samples[0].cycle, samples[len(samples)-1].cycle, len(samples)
	return out
}

// tpotWindow is the router's per-request TPOT histogram of one cycle, as the
// what-if library reads it: bucket rates for counts, which give the same
// quantile and mean.
// It is whatif.TPOTWindowOf, the window the slo analyzer's default TPOT
// percentile reads from its own cycles.
func tpotWindow(rl *domain.RouterLatency) (whatif.TPOTWindow, bool) {
	return whatif.TPOTWindowOf(rl)
}

// analyzedPolicy is in's recorded config, or, where the saturation analyzer
// adapted the ITL band floor for the cycle, a copy of its policy with that
// floor (saturation.SwitchITLAdaptiveBandFloor).
func (r *replayer) analyzedPolicy(in domain.AnalyzerInput) domain.AnalyzerConfig {
	floor, _, ok := r.sat.ITLBandFloor(in.Namespace, in.ModelID)
	if !ok {
		return in.Config
	}
	var p config.ScalingPolicy
	if rec, isPolicy := in.Config.(*config.ScalingPolicy); isPolicy && rec != nil {
		p = *rec
	}
	_, hi := p.ITLBand()
	p.AnalyzerTuning.ITLBand.MinObservableK, p.AnalyzerTuning.ITLBand.MaxObservableK = floor, hi
	return &p
}

// stateOf reads the analyzers' learned state of the model in after its
// saturation Analyze.
func (r *replayer) stateOf(in domain.AnalyzerInput, cycle int, now time.Time, shapes map[string][]shapeSample) *State {
	st := &State{Namespace: in.Namespace, ModelID: in.ModelID, Cycle: cycle, At: now}
	st.Policy, _ = in.Config.(*config.ScalingPolicy)
	if floor, policy, ok := r.sat.ITLBandFloor(in.Namespace, in.ModelID); ok {
		st.ITLBandFloor, st.ITLBandPolicyFloor = floor, policy
	}
	res := r.results[resultKey(domain.SaturationAnalyzerName, in.Namespace, in.ModelID)]
	if res == nil {
		return st
	}
	reports := map[string]learn.Report{}
	for _, rep := range r.sat.LearnerReports()[in.Namespace+"|"+in.ModelID] {
		if rep.Learner == learn.ITL {
			reports[rep.Variant] = rep
		}
	}
	learning := st.Policy != nil && st.Policy.EnableBatchCapLearning
	minSettled := st.Policy.ITLSteadiness().MinSettledSamples
	// A decode the analyzer priced on its class's prior
	// (saturation.SwitchDecodeClassPrior) has no line of its own: the
	// state says so, and the planner prices it on the prior itself,
	// flagged (State.DecodeClassPrior), not as a line it learned.
	onPrior := r.sat.ClassPriorVariants(in.Namespace, in.ModelID)
	for _, vc := range res.VariantCapacities {
		vs := VariantState{Variant: vc.VariantName, Role: vc.Role, Replicas: vc.ReplicaCount, MinSettled: minSettled}
		// The decode eps and the class prior's pool, as the controller
		// prices them (step_share_pool.go).
		vs.StepShare = r.sat.StepShare(in.Namespace, in.ModelID, vc.VariantName, vc.Role)
		vs.StepEngines = r.sat.StepShareEngines(in.Namespace, in.ModelID, vc.VariantName, vc.Role)
		vs.Hardware, _ = r.sat.HardwareKey(in.Namespace, in.ModelID, vc.VariantName)
		vs.PriorWindows, vs.PriorRun = r.sat.SeededWindows()
		for _, rs := range in.VariantStates {
			if rs.VariantName == vc.VariantName {
				vs.Accelerator, vs.GPUsPerReplica = rs.AcceleratorName, rs.GPUsPerReplica
			}
		}
		if sr := vc.ServiceRate; sr != nil && sr.HasLine && !slices.Contains(onPrior, vc.VariantName) {
			vs.Line = itl.Model{A: sr.LineSlope, B: sr.LineIntercept}
		}
		for _, b := range vc.Borrowed {
			if b.Quantity == domain.BorrowedITLLine {
				vs.BorrowedFrom = b.DonorNamespace + "/" + b.Donor
			}
		}
		rep := reports[vc.VariantName]
		if !vs.Line.IsZero() {
			vs.Tier = saturation.ITLTier(rep.Source, vs.BorrowedFrom != "")
		}
		if rep.PricingKey != "" {
			vs.PricingKey = rep.PricingKey
			vs.Readings = r.sat.ITLReadings(rep.PricingKey)
			vs.analyzerOneSided, vs.analyzerRaised = r.sat.ITLOneSided(rep.PricingKey)
		} else if domain.CanonicalRole(vs.Role) == domain.RoleDecode {
			// No line was fitted: the variant's own window is still read, for
			// the decode fallback line (saturation.SwitchDecodeFallbackLine),
			// which is for exactly a window too narrow to fit. PricingKey
			// stays empty: nothing was priced under it.
			vs.Readings = r.sat.ITLReadings(r.sat.ITLWindowKey(in.Namespace, in.ModelID, vc.VariantName, vs.Accelerator, vs.GPUsPerReplica))
		}
		vs.refit()
		var params *capacity.EngineParams
		var live int64
		if rec := r.store.Get(in.Namespace, in.ModelID, vc.VariantName); rec != nil {
			if rec.EngineParams != nil {
				p := *rec.EngineParams
				params = &p
			}
			live = rec.TotalKvCapacityTokens
		}
		for _, rm := range in.ReplicaMetrics {
			if rm.VariantName == vc.VariantName {
				vs.Ranks = max(vs.Ranks, rm.EngineRanks)
			}
		}
		if vs.Ranks < 1 {
			vs.Ranks = 1
			if params != nil && params.DataParallelSize > 1 {
				vs.Ranks = params.DataParallelSize
			}
		}
		vs.Shape = shapeOf(shapes[vc.VariantName])
		vs.CapacityTokens = whatif.CapacityTokens(params, vs.Ranks, live)
		vs.Params = params
		if params != nil {
			vs.TensorParallel = params.TensorParallelSize
			if params.MaxModelLen > 0 {
				vs.MaxModelLen = params.MaxModelLen
			}
			vs.MaxModelLenUnresolved = slices.Contains(params.Unresolved, "max_model_len") || slices.Contains(params.Unresolved, "context_length")
		}
		vs.BusiestRankFill = r.sat.BusiestRankFillFor(params)
		mix := stepMixOf(vs, in.ReplicaMetrics)
		vs.SpecAccepted = mix.Accepted
		vs.BatchCap, vs.BatchCapSource = r.sat.PricingBatchCapAt(in.Namespace, in.ModelID, vc.VariantName, params, learning, mix)
		vs.SaturatedKV, _ = r.sat.MeasuredK2(in.Namespace, in.ModelID, vc.VariantName)
		vs.Resources = r.sat.ResourceModels(in.Namespace, in.ModelID, vc.VariantName)
		st.Variants = append(st.Variants, vs)
	}
	slices.SortFunc(st.Variants, func(a, b VariantState) int { return strings.Compare(a.Variant, b.Variant) })
	return st
}

// stepMixOf is the step-budget mix a variant is priced at
// (whatif.StepBudgetCapMix): the computed prompt a request (none on a P/D
// decode), the output, and the accepted drafts a step its rows read live
// this cycle, their mean; 0 where none read it, the lenient side.
func stepMixOf(vs VariantState, rows []domain.ReplicaMetrics) whatif.StepBudgetMix {
	mix := whatif.StepBudgetMix{OutputTokens: vs.Shape.OutputTokens}
	if domain.CanonicalRole(vs.Role) != domain.RoleDecode {
		mix.ComputedPrompt = vs.Shape.InputTokens * (1 - vs.Shape.PrefixHitRate)
	}
	var sum float64
	var n int
	for _, rm := range rows {
		if rm.VariantName == vs.Variant && rm.SpecAcceptedPerStepKnown {
			sum += rm.SpecAcceptedPerStep
			n++
		}
	}
	if n > 0 {
		mix.Accepted = sum / float64(n)
	}
	return mix
}

// heldBandFor is v's HeldBand (VariantState.HeldBand): with the switch on,
// for a held line that is the line carried for its variant, a copy of what
// was carried; nil otherwise.
func heldBandFor(v VariantState, carried map[string]HeldBand, on bool) *HeldBand {
	hb, ok := carried[v.Variant]
	if !on || !ok || v.Tier != whatif.TierHeld || !sameLine(hb.Line, v.Line) {
		return nil
	}
	return &hb
}

// sameLine reports two lines equal to a part in a billion: a refit of the
// readings a line was fitted from gives it back to the last bits.
func sameLine(a, b itl.Model) bool {
	near := func(x, y float64) bool { return math.Abs(x-y) <= 1e-9*max(math.Abs(x), math.Abs(y)) }
	return near(a.A, b.A) && near(a.B, b.B)
}

// refit finds the readings the line was fitted from, by making the tracker's
// choice of fit again on the key's windows: in the band, at the line's B,
// and, when that does not give the line back, the above-band fallback, which
// marks the line TierAboveBand. A held or borrowed line was fitted from no
// readings of the variant's own here.
//
// A pinned line the analyzer priced at the prior on B (issue ev-shindin/llm-scaling-manager#467; the
// recorded itl.Reading.PinnedAtBPrior) is refit with the analyzer's
// one-sided admission, which the state keeps for the bands (OneSided), so a
// resample prices as the controller did.
func (vs *VariantState) refit() {
	if vs.Tier != whatif.TierOLS && vs.Tier != whatif.TierPinnedB {
		return
	}
	vs.Baseline = vs.Line.B
	var adm itl.Admission
	if vs.Tier == whatif.TierPinnedB && vs.analyzerRaised {
		adm = vs.analyzerOneSided
	}
	adm.OLSLatched = vs.Tier == whatif.TierOLS && vs.Readings.OLSLatched
	// The readings are judged by the gate their windows were made under
	// (saturation.SwitchITLLineMeanFillSEGate).
	adm.SlopeSEGate = vs.Readings.SlopeSEGate
	if got := itl.Refit(vs.Readings.All, vs.Readings.Steady, vs.Baseline, vs.MinSettled, adm); got.Tier != "" && sameLine(got.Model, vs.Line) {
		vs.Tier, vs.LineReadings, vs.Refitted, vs.OneSided = got.Tier, got.Read, true, adm
		if got.Tier == itl.TierOLS {
			vs.StepMoments = got.StepMoments
		}
		return
	}
	if got := itl.RefitAboveBand(vs.Readings.Above, vs.Readings.AboveSteady, vs.MinSettled); got.Tier != "" && sameLine(got.Model, vs.Line) {
		vs.Tier, vs.LineReadings, vs.Refitted = whatif.TierAboveBand, got.Read, true
	}
}

// HeldBand is the readings and the fit a held line's band is bootstrapped
// from (VariantState.HeldBand): the key's windows as they stood on the last
// cycle its line was fitted at the full or the pinned tier (or the above-band
// fallback), and that fit, as VariantState.refit found it.
type HeldBand struct {
	// Readings is the key's windows on that cycle.
	Readings itl.KeyReadings
	// Tier is the tier the line was fitted at there: TierOLS, TierPinnedB or
	// TierAboveBand. Line, Baseline and OneSided are the fit's, as
	// VariantState's of the same names.
	Tier     string
	Line     itl.Model
	Baseline float64
	OneSided itl.Admission
	// At is that cycle's time.
	At time.Time
}

// heldBandOf is the HeldBand of rep's variant on this cycle: its line as the
// cycle's saturation result priced it, refit on the key's windows
// (VariantState.refit). ok is false for a line at another tier than the full
// or the pinned one, one that fitted no slope a hold would hold (a full fit
// resting between the tier's clear and set values teaches none:
// saturation.SaturationAnalyzer.ITLSlopeFittedAt), or one the refit does not
// give back.
func (r *replayer) heldBandOf(in domain.AnalyzerInput, rep learn.Report, at time.Time) (HeldBand, bool) {
	if rep.PricingKey == "" || !r.sat.ITLSlopeFittedAt(rep.PricingKey).Equal(at) {
		return HeldBand{}, false
	}
	tier := saturation.ITLTier(rep.Source, false)
	if tier != whatif.TierOLS && tier != whatif.TierPinnedB {
		return HeldBand{}, false
	}
	res := r.results[resultKey(domain.SaturationAnalyzerName, in.Namespace, in.ModelID)]
	if res == nil {
		return HeldBand{}, false
	}
	policy, _ := in.Config.(*config.ScalingPolicy)
	for _, vc := range res.VariantCapacities {
		sr := vc.ServiceRate
		if vc.VariantName != rep.Variant || sr == nil || !sr.HasLine {
			continue
		}
		vs := VariantState{Line: itl.Model{A: sr.LineSlope, B: sr.LineIntercept}, Tier: tier,
			MinSettled: policy.ITLSteadiness().MinSettledSamples, Readings: r.sat.ITLReadings(rep.PricingKey)}
		vs.analyzerOneSided, vs.analyzerRaised = r.sat.ITLOneSided(rep.PricingKey)
		vs.refit()
		if !vs.Refitted {
			return HeldBand{}, false
		}
		return HeldBand{Readings: vs.Readings, Tier: vs.Tier, Line: vs.Line, Baseline: vs.Baseline, OneSided: vs.OneSided, At: at}, true
	}
	return HeldBand{}, false
}

// CycleShape is one cycle's shape of a variant: its mean lengths and prefix
// hit rate, and its rows' summed request rate, 0 where none read one. Cycle
// counts from 1, as State.Cycle does: State.ArrivalRates[Cycle-1] is the
// model's arrival rate at it.
type CycleShape struct {
	Cycle                                    int
	InputTokens, OutputTokens, PrefixHitRate float64
	RequestRate                              float64
}

// noteSeries adds each variant's sample of cycle n, if it has one, to its
// series.
func noteSeries(series map[string][]CycleShape, shapes map[string][]shapeSample, n int) {
	for v, s := range shapes {
		if len(s) == 0 || s[len(s)-1].cycle != n {
			continue
		}
		x := s[len(s)-1]
		series[v] = append(series[v], CycleShape{Cycle: n, InputTokens: x.il, OutputTokens: x.ol, PrefixHitRate: x.hit, RequestRate: x.req})
	}
}

// disaggregated reports a P/D model: one with a prefill variant
// (domain.HasPrefill), as the analyzer reads it.
func (st *State) disaggregated() bool {
	roles := make(map[string]string, len(st.Variants))
	for _, v := range st.Variants {
		roles[v.Variant] = v.Role
	}
	return domain.HasPrefill(roles)
}

// liftToFloor raises a decode variant's line to the floor read below the
// band, when on is set (saturation.SwitchITLLineAtFloor; whatif.LiftToFloor):
// the caller sets it only for a P/D model (State.disaggregated). It runs
// after the refit, which finds the readings of the line as fitted. Only a
// decode role of a P/D model: an aggregated variant's readings below the
// band carry prefill chunks, which would read a floor its decode steps do
// not have, and the evidence for the lift is P/D decode alone.
func (vs *VariantState) liftToFloor(on bool) {
	if !on || domain.CanonicalRole(vs.Role) != domain.RoleDecode {
		return
	}
	vs.LineAtFloor = true
	vs.Line, vs.LineLift = whatif.LiftToFloor(vs.Tier, vs.Line, whatif.LineFloor{ITL: vs.BelowBandITL, Fill: vs.BelowBandFill})
}

// ShapeRange is the range of a variant's per-cycle mean lengths and prefix-hit
// rate, over the cycles with traffic; Cycles is how many, 0 with none.
type ShapeRange struct {
	ILMin, ILMax, OLMin, OLMax float64
	HitMin, HitMax             float64
	Cycles                     int
}

// noteRanges widens each variant's range by its sample of cycle n, if it has
// one: the latest of its shape window.
func noteRanges(ranges map[string]ShapeRange, shapes map[string][]shapeSample, n int) {
	for v, s := range shapes {
		if len(s) == 0 || s[len(s)-1].cycle != n {
			continue
		}
		x, r := s[len(s)-1], ranges[v]
		if r.Cycles == 0 {
			r = ShapeRange{ILMin: x.il, ILMax: x.il, OLMin: x.ol, OLMax: x.ol, HitMin: x.hit, HitMax: x.hit}
		}
		r.ILMin, r.ILMax = min(r.ILMin, x.il), max(r.ILMax, x.il)
		r.OLMin, r.OLMax = min(r.OLMin, x.ol), max(r.OLMax, x.ol)
		r.HitMin, r.HitMax = min(r.HitMin, x.hit), max(r.HitMax, x.hit)
		r.Cycles++
		ranges[v] = r
	}
}

// noteServing appends each variant's serving replicas at cycle n (1-based)
// to serving: CurrentReplicas less PendingReplicas, never below 0. A
// variant first named at a later cycle reads -1 at the cycles before it,
// and one the cycle does not name reads -1 at it.
func noteServing(serving map[string][]int, states []domain.VariantReplicaState, n int) {
	for _, vs := range states {
		row := serving[vs.VariantName]
		for len(row) < n-1 {
			row = append(row, -1)
		}
		if len(row) < n {
			row = append(row, max(vs.CurrentReplicas-vs.PendingReplicas, 0))
		}
		serving[vs.VariantName] = row
	}
}

// servingUpTo is serving cut or padded with -1 to n cycles, each row its own
// copy; nil with no variant.
func servingUpTo(serving map[string][]int, n int) map[string][]int {
	if len(serving) == 0 {
		return nil
	}
	out := make(map[string][]int, len(serving))
	for v, row := range serving {
		r := slices.Clone(row[:min(len(row), n)])
		for len(r) < n {
			r = append(r, -1)
		}
		out[v] = r
	}
	return out
}
