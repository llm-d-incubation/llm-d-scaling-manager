package domain

import (
	"time"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// DecisionReason categorizes the reason for a scaling decision.
// It is the typed category passed to SetDecisionReason (read back via
// ReasonCategory) and is paired there with a human-readable detail string
// (read back via Reason).
type DecisionReason string

// Defined DecisionReason values for the built-in scaling categories.
const (
	// DecisionReasonV2 indicates a V2 pipeline decision.
	DecisionReasonV2 DecisionReason = "V2"
	// DecisionReasonSaturationOnly indicates decision from saturation-only mode.
	DecisionReasonSaturationOnly DecisionReason = "saturation-only mode"
	// DecisionReasonScaleFromZero indicates scale-up from zero replicas.
	DecisionReasonScaleFromZero DecisionReason = "scale-from-zero"
	// DecisionReasonRescale indicates a priority-weighted rescale reclaim — a
	// deliberate, redistributive scale-down (not flappy demand), which downstream
	// stabilization must not damp as if it were noise.
	DecisionReasonRescale DecisionReason = "rescale"
	// DecisionReasonUtilizationShare marks a target the utilization-share
	// optimizer owns: a donor lowered or a receiver raised by a transfer, or an
	// idle fill. The ledger, not the sticky scale-down hold, owns such a target
	// -- a cancelled transfer must be able to lift a donor's lowered one
	// (docs/proposals/utilization-share-optimizer.md, section 6.3).
	DecisionReasonUtilizationShare DecisionReason = "utilization-share"
	// DecisionReasonTest is used for test scenarios.
	DecisionReasonTest DecisionReason = "test"
)

// SaturationAnalyzerName is the canonical name for the saturation analyzer.
const SaturationAnalyzerName = "saturation"

// RoleBoth represents the default role when a variant serves both prefill and decode.
const RoleBoth = "both"

// RolePrefill represents the prefill-only role in a P/D disaggregated deployment.
const RolePrefill = "prefill"

// RoleDecode represents the decode-only role in a P/D disaggregated deployment.
const RoleDecode = "decode"

// DemandUnpriced is the TotalDemand of a decision whose variant's share of
// the demand could not be told: a variant with no rows this cycle while its
// siblings had some. Nothing that re-prices a replica count may treat it as
// zero.
const DemandUnpriced = -1

// DecisionStep represents a single step in the decision pipeline.
// Each pipeline stage (saturation analysis, resource limiting, etc.) adds its own step.
type DecisionStep struct {
	// Name identifies the pipeline stage (e.g., "saturation", "limiter", "enforcer")
	Name string
	// Action is the action determined by this step
	Action SaturationAction
	// TargetReplicas is the target replicas after this step
	TargetReplicas int
	// Reason explains why this step made its decision
	Reason string
	// WasConstrained is true if this step modified the previous step's target
	WasConstrained bool
	// Timestamp when this step was executed
	Timestamp metav1.Time
}

// VariantDecision represents the scaling decision for a single variant.
//
// This type serves as shared state that flows through the decision pipeline.
// Each pipeline stage (saturation analysis, resource limiting, enforcement)
// reads and modifies the decision, adding its step to DecisionSteps.
//
// Pipeline stages modify the state they own:
//   - Saturation analyzer: sets initial Action, TargetReplicas, SaturationBased
//   - Resource limiter: may constrain TargetReplicas, adds limiting step
//   - Enforcer: applies final constraints (min/max), adds enforcement step
type VariantDecision struct {
	// --- Variant identification ---
	VariantName     string
	Namespace       string
	ModelID         string
	AcceleratorName string
	Cost            float64
	Role            string // "prefill", "decode", "both"

	// --- Scaling state ---
	Action                 SaturationAction
	CurrentReplicas        int
	TargetReplicas         int // Current target (modified by pipeline stages)
	OriginalTargetReplicas int // Original target before resource limiting (for logging)
	DesiredReplicas        int // Original desired replicas from optimizer (from CRD status)
	// HeldUnrouted marks a variant no InferencePool selects in a model a pool
	// routes (VariantMetadata.HeldUnrouted). Nothing moves it -- not the
	// scale-to-zero enforcer -- and it never counts as covering the model.
	HeldUnrouted bool `learnrec:"omitzero"`

	// --- Resource requirements (for resource limiting) ---
	GPUsPerReplica int // GPUs required per replica
	// SpareCapacity is the variant's absolute spare in KV-cache tokens,
	// max(0, TotalSupply - TotalDemand/scaleDownBoundary) from AnalyzerResult —
	// the scale-down companion to RequiredCapacity, in the same token units.
	SpareCapacity float64
	// Utilization is the variant-level utilization ratio reported for
	// observability: TotalDemand / TotalCapacity from AnalyzerResult. It is
	// capacity-weighted, and unbounded above — a value > 1.0 means demand
	// exceeds supply.
	Utilization float64
	// KvCacheTokensUsed is the sum of TokensInUse across this variant's replicas.
	KvCacheTokensUsed int64
	// KvCacheTokensCapacity is the sum of TotalKvCapacityTokens across this variant's replicas.
	KvCacheTokensCapacity int64
	// RequiredCapacity indicates whether scale-up is needed (>0 means yes). It is
	// the token-based deficit from AnalyzerResult — per-role for P/D
	// disaggregated models, model-level otherwise.
	RequiredCapacity float64
	// RequiredCapacityUnit names the unit of RequiredCapacity, always
	// constants.UnitContinuous (a token magnitude). Exposed as the `unit`
	// Prometheus label on llmsm_required_capacity and llmsm_spare_capacity.
	RequiredCapacityUnit string
	// TotalDemand is the demand that priced this decision's target (the
	// model's, or its role's when disaggregated -- scheduler queue included),
	// PerReplicaCapacity the analyzer's per-replica capacity for this variant,
	// both in RequiredCapacity's token units, and ScaleUpThreshold the resolved
	// threshold that priced RequiredCapacity. Carried so a later stage can ask
	// what utilization a replica count OTHER than the current one would run
	// at -- the question the sticky scale-down asks about the count already
	// published.
	TotalDemand        float64
	PerReplicaCapacity float64
	ScaleUpThreshold   float64
	// DemandBeforeHold is TotalDemand from before a hold raised it
	// (AnalyzerResult.HeldRoleDemand), at the same share, where DemandHeld
	// says a hold raised the role's demand. A hold keeps a count, it does not
	// order one: a stage asking whether a count is short reads
	// LoadDemand, a stage asking whether it may be released reads
	// TotalDemand. ScaleDownBoundary is the resolved boundary that priced
	// SpareCapacity.
	DemandBeforeHold  float64
	DemandHeld        bool
	ScaleDownBoundary float64
	// ScaleTargetRef references the Deployment/StatefulSet for scheduling constraints
	ScaleTargetRef *autoscalingv2.CrossVersionObjectReference

	// --- Pipeline tracking ---
	// DecisionSteps records each pipeline stage's contribution to the final decision.
	// This replaces the single Reason field with structured multi-step tracking.
	DecisionSteps []DecisionStep

	// decisionReason is the categorized reason used for Prometheus metric labels.
	// Set via SetDecisionReason along with the detailed reason string.
	decisionReason DecisionReason

	// reason contains the detailed human-readable reason for this decision.
	// Used in logs, events, and status updates.
	// Set via SetDecisionReason along with the categorized decisionReason.
	reason string

	// --- Saturation-specific flags ---
	SaturationBased    bool        // True if decision is primarily saturation-driven
	ModelBasedDecision bool        // True if decision considers model-based optimizer
	SafetyOverride     bool        // True if saturation veto overrode model-based decision
	LastRunTime        metav1.Time // Time when decision was made (for status updates)
	SaturationOnly     bool        // True if operating in saturation-only mode (no model-based analysis)

	// --- Allocation state ---
	// CurrentAllocation carries the collected metrics/allocation state
	// This helps the Controller update status without re-collecting metrics
	CurrentAllocation *Allocation

	// --- Resource limiting results ---
	// GPUsAllocated is the total GPU footprint the target commits for this
	// variant (TargetReplicas × GPUsPerReplica), not the scale-up delta.
	GPUsAllocated int
	// WasLimited indicates that the optimizer wanted to scale this variant
	// further but a GPU budget ran out. It is set only for genuine scarcity —
	// a target held back by the variant's own MaxReplicas ceiling is user
	// intent and leaves this false.
	WasLimited bool
	// LimitedBy names the constraint provider whose pool bound the decision
	// (empty when no provider imposes a finite bound). It is the one value
	// the limiter_name label of llmsm_decisions_limited_total carries: on a tie,
	// the first provider in the declared order.
	LimitedBy string
	// LimitedByAlso names the other providers whose pools bound the decision
	// exactly as tightly as LimitedBy's, in the declared order; nil when one
	// bound alone. The ResourceConstrained Event and the scaling-decision line
	// name them beside LimitedBy.
	LimitedByAlso []string
	// ShadowLimitedBy is what LimitedBy would name, set by a pass that acts on
	// nothing (GreedyByScoreOptimizer.ShadowOptimize: a passive model's
	// would-be pass) instead of WasLimited and LimitedBy, which the sticky
	// scale-down and the ResourceConstrained Event read. Only the
	// suggested/provided series (llmsm_replicas_short) read it.
	ShadowLimitedBy string

	// --- Replica bounds ---
	// MinReplicas is the minimum number of replicas for this variant (from VA spec field).
	// nil means not set (default: 0).
	MinReplicas *int
	// MaxReplicas is the maximum number of replicas for this variant (from VA spec field).
	// nil means not set (no cap).
	MaxReplicas *int

	// --- Metrics availability ---
	// MetricsAvailable indicates whether saturation metrics were available for this decision
	MetricsAvailable bool
	// MetricsReason is the reason for the MetricsAvailable condition
	MetricsReason string
	// MetricsMessage is the human-readable message for the MetricsAvailable condition
	MetricsMessage string
}

// AddDecisionStep adds a step to the decision pipeline history.
// This should be called by each pipeline stage after modifying the decision.
func (d *VariantDecision) AddDecisionStep(name string, reason string, wasConstrained bool) {
	step := DecisionStep{
		Name:           name,
		Action:         d.Action,
		TargetReplicas: d.TargetReplicas,
		Reason:         reason,
		WasConstrained: wasConstrained,
		Timestamp:      metav1.Now(),
	}
	d.DecisionSteps = append(d.DecisionSteps, step)
}

// LastStep returns the most recent decision step, or nil if none.
func (d *VariantDecision) LastStep() *DecisionStep {
	if len(d.DecisionSteps) == 0 {
		return nil
	}
	return &d.DecisionSteps[len(d.DecisionSteps)-1]
}

// LoadDemand is the demand the load puts on the variant: TotalDemand, or
// where a hold raised it (DemandHeld), the lower figure from before the
// hold. It is the figure that says whether a replica count is short.
func (d *VariantDecision) LoadDemand() float64 {
	if d.DemandHeld && d.DemandBeforeHold < d.TotalDemand {
		return d.DemandBeforeHold
	}
	return d.TotalDemand
}

// SetDecisionReason sets both the typed reason category and detailed reason string.
// The decisionReason should be one of the DecisionReason* constants.
// The detailedReason provides human-readable context for logs, events, and status.
func (d *VariantDecision) SetDecisionReason(action SaturationAction, decisionReason DecisionReason, detailedReason string) {
	d.Action = action
	d.decisionReason = decisionReason
	d.reason = detailedReason
}

// ReasonCategory returns the categorized reason used for Prometheus metric labels.
func (d *VariantDecision) ReasonCategory() DecisionReason {
	return d.decisionReason
}

// Reason returns the detailed human-readable reason for this decision.
func (d *VariantDecision) Reason() string {
	return d.reason
}

// SaturationAction represents the scaling action
type SaturationAction string

const (
	ActionScaleUp   SaturationAction = "scale-up"
	ActionScaleDown SaturationAction = "scale-down"
	ActionNoChange  SaturationAction = "no-change"
)

// VariantReplicaState holds the current and desired replica counts for a variant
type VariantReplicaState struct {
	VariantName     string
	CurrentReplicas int
	DesiredReplicas int // From optimizer/CRD status, 0 if not set
	// PendingReplicas are pods that exist but are not yet ready to serve traffic
	// (CurrentReplicas - ReadyReplicas). This typically occurs during scale-up when
	// new pods are starting (containers initializing, model loading, health checks).
	// Pod startup can take 2-7 minutes depending on model size and hardware.
	// The scaling manager uses this to prevent cascade scaling - avoiding new scale-up requests
	// while pending pods are still becoming ready.
	PendingReplicas int
	// PendingAges is how long each starting replica has been alive, in seconds,
	// one entry per Pod that exists and is not Ready. Nil when unavailable, which
	// leaves the demand floor on a count-based estimate of the same credit.
	PendingAges []float64
	// StuckReplicas is how many of this variant's Pods are not Ready and not
	// starting either. See domain.VariantCapacity.StuckReplicas.
	StuckReplicas int
	// HeldReplicas counts replicas holding GPUs, terminating ones included; see
	// VariantMetadata.HeldReplicas. HeldKnown false means it could not be read.
	HeldReplicas int
	HeldKnown    bool
	// FilledReplicas counts replicas every pod of which holds GPUs; see
	// VariantMetadata.FilledReplicas. Read only when HeldKnown.
	FilledReplicas int
	// PodGPUs is each pod's GPUs in one replica; see VariantMetadata.PodGPUs.
	PodGPUs []int
	// Tolerations and TopologyKey say which nodes a replica's pods may land
	// on; see VariantMetadata.
	Tolerations []corev1.Toleration
	TopologyKey string
	// Placements is each pod template's node placement; see
	// VariantMetadata.Placements.
	Placements []PodPlacement
	// ReplicaRequests is what one replica requests of each resource; see
	// VariantMetadata.ReplicaRequests.
	ReplicaRequests map[string]int64
	// PriorityClass is the replica's Kueue priority class; see
	// VariantMetadata.PriorityClass.
	PriorityClass string
	// UnplacedReplicas, UnplacedSince, UnplacedPods and UnplacedAt: see
	// VariantMetadata.UnplacedReplicas.
	UnplacedReplicas int
	UnplacedSince    time.Time
	UnplacedPods     []string
	UnplacedAt       map[string]time.Time
	// GatedAt: see VariantMetadata.GatedAt.
	GatedAt map[string]time.Time
	// GPUsPerReplica is the number of GPUs required per replica, extracted from
	// the deployment's container resource requests (nvidia.com/gpu, amd.com/gpu, etc.).
	// Defaults to 1 if no GPU requests are found.
	GPUsPerReplica int
	// Role is the P/D disaggregation role: "prefill", "decode", or "both" (default).
	Role string
	// AcceleratorName is the GPU product the variant runs on, resolved by the
	// discovery step. It is an analyzer *input* (used e.g. for cross-variant
	// capacity lookup); the per-variant identity on the analyzer's *output* is
	// filled by the capacity builder from discovery, not laundered per-pod.
	AcceleratorName string
	// Engine is the inference engine the variant runs ("vllm", "sglang"),
	// resolved by discovery. Analyzers with per-engine query bodies use it to
	// select the body for this variant.
	Engine string
	// MinReplicas is the minimum number of replicas for this variant (from VA spec field).
	// nil means not set (default: 0, allows scale to zero).
	MinReplicas *int
	// MaxReplicas is the maximum number of replicas for this variant (from VA spec field).
	// nil means not set (default: 0, no cap).
	MaxReplicas *int
	// StartSeedSeconds is the replicaStartSeconds the variant's ScaledObject
	// seeds, set on cycles where the model has replica rows. The saturation
	// analyzer's start-time prior (start_est.go). Left out of a recording
	// while zero (omitzero).
	StartSeedSeconds float64 `learnrec:"omitzero"`
	// StartSeedSet says StartSeedSeconds holds a seed.
	StartSeedSet bool `learnrec:"omitzero"`
	// Controller is what the controller published for the variant at the
	// cycle's step, as a capacity-planner capture read it
	// (internal/whatifsource). No analyzer reads it; the planner's pages
	// show it beside their own figures. Nil where the source had no
	// controller or its series could not be read: never a 0. Left out of a
	// recording while nil (omitzero).
	Controller *ControllerReading `learnrec:"omitzero"`
}

// ControllerReading is what the controller published for one variant at one
// step (internal/constants/replica_gap_metrics.go, slo_metrics.go). Each
// figure has a presence bit or is a map: a series the step did not carry is
// unset, never 0.
type ControllerReading struct {
	// Suggested is X, the replicas the analyzers asked for before the
	// limiters, maxReplicas and the utilization share
	// (llmsm_replicas_suggested); SuggestedSet says it was published.
	Suggested    int
	SuggestedSet bool
	// Provided is Y, the replicas after them (llmsm_replicas_provided): in
	// active mode the target the controller set, in passive or shadow mode
	// the one it would set. ProvidedSet says it was published.
	Provided    int
	ProvidedSet bool
	// Mode is the mode Y was published under (llmsm_replicas_provided's
	// mode label, constants.ReplicasMode*): passive where the controller
	// held the model passive, so it applied nothing and skipped its sticky
	// scale-down hold. "" where the series carried no mode. Left out of a
	// recording while "" (omitzero).
	Mode string `learnrec:"omitzero"`
	// Short is the part of X minus Y each reason accounts for
	// (llmsm_replicas_short, by constants.ReplicasShortReason*); nil where
	// nothing held the variant below X.
	Short map[string]int
	// TTFTSeconds and TPOTSeconds are the latency the slo analyzer predicted
	// for the variant at its running replicas, by statistic
	// (llmsm_slo_predicted_ttft_seconds, _tpot_seconds, learner slo); nil
	// where it published none.
	TTFTSeconds, TPOTSeconds map[string]float64
}
