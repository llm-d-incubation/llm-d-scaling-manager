package whatifapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The day plan (POST /v1/dayplan): the prefill and decode replicas a
// window's traffic needed, bucket by bucket, against the replicas the fleet
// had. Each bucket is sized as POST /v1/size sizes a rate, by the same
// search (sizer.search) on the same priced fleets: the learned state is read
// once, by the inputs, and every bucket of one shape shares one sizer, whose
// fleets are priced once whatever the rate. Nothing new is modelled.
//
// A term the source cannot price refuses every rate alike: a prefill rate
// V_P or a fixed latency a it did not learn, a TTFT target under the TTFT at
// zero load, a decode line it did not fit. Such a refusal is not a bucket's:
// the plan probes each shape once, drops the term it cannot price, sizes on
// what does price, and says so in Refused. Only a rate no fleet within the
// bound serves is a bucket's own refusal (unmet).

// SeriesSample is one cycle of the source: its time, the model's arrival
// rate (RateKnown false where it is the decode rows' sum), the serving pods
// of the priced variants, and the traffic's shape where the cycle read one
// (HasShape).
type SeriesSample struct {
	At                      time.Time
	Rate                    float64
	RateKnown               bool
	Prefill, Decode         int
	PrefillGPUs, DecodeGPUs int
	PromptTokens            float64
	OutputTokens            float64
	PrefixHitRate           float64
	HasShape                bool
	// OutputTokensSquared is the decode rows' bound on E[O^2], weighted as
	// OutputTokens is (learnreplay.CycleSample); 0 unless every row read
	// one. A backtest step's output spread is read from it.
	OutputTokensSquared float64
	// OtherPods is the serving pods of prefill and decode variants other
	// than the priced ones.
	OtherPods int
	// PromptComputedRate, PromptRequestRate and PromptBuckets are the
	// prefill pods' computed prompt tokens and requests a second and their
	// pooled computed-token histogram (learnreplay.CycleSample), for a
	// backtest's prompt spread; zero and nil with none.
	PromptComputedRate, PromptRequestRate float64
	PromptBuckets                         map[float64]float64
	// FlowControlSeries says the cycle read the router's flow-control queue
	// series.
	FlowControlSeries bool
	// EngineRate is the decode and unsplit rows' request rate, summed,
	// PrefillReplicas and DecodeReplicas the priced variants' serving
	// replicas as their states give them, 0 where none is stated, and
	// RouterQueued a cycle whose router queue held requests
	// (learnreplay.CycleSample): what EngineRowsShort compares the rows
	// with. RouterQueue is how many it held, what bucketServedRate
	// reads.
	EngineRate                      float64
	PrefillReplicas, DecodeReplicas int
	RouterQueued                    bool
	RouterQueue                     int64
	// PrefillNotServing and DecodeNotServing are the priced variants'
	// replicas asked for and not serving (learnreplay.CycleSample).
	PrefillNotServing, DecodeNotServing int
	// Controller is what the controller published for the priced
	// variants at the cycle (learnreplay.ControllerSample, field for
	// field); nil where the cycle carried none of it.
	Controller *SeriesController
	// DecodeKVBusiest and DecodeKVMean are the priced decode pods' KV fill,
	// the busiest pod's and their mean, over DecodeKVPods pods
	// (learnreplay.CycleSample): what DecodeKVSpreadOf reads.
	DecodeKVBusiest, DecodeKVMean float64
	DecodeKVPods                  int
	// DecodePreemptionRate is the sequences the decode rows' engines
	// preempted a second at the cycle, summed over the rows DecodeKVBusiest
	// reads; DecodePreemptionKnown says every one of those rows published
	// it (vLLM does, SGLang does not), so a zero is a measured zero.
	DecodePreemptionRate  float64
	DecodePreemptionKnown bool
}

// The day plan's defaults and bounds.
const (
	// DefaultDayPlanStep is a bucket's length when the request names none.
	DefaultDayPlanStep = 5 * time.Minute
	// minDayPlanStep and maxDayPlanStep bound a bucket's length.
	minDayPlanStep = 15 * time.Second
	maxDayPlanStep = 24 * time.Hour
	// maxDayPlanBuckets bounds the buckets one day plan sizes.
	maxDayPlanBuckets = 3000
	// DefaultMinRequests is the fewest requests a bucket must hold to be
	// sized when the request names none.
	DefaultMinRequests = 30
	// MinPercentileCycles is the fewest cycles a bucket must hold to be
	// sized for its p95: of fewer, the p95 is the highest cycle or the one
	// under it, and the bucket is sized for its mean instead.
	MinPercentileCycles = 20
	// shapeGrid is the ratio between neighbouring shapes a bucket's
	// observed lengths are rounded to, so that buckets of nearly the same
	// shape share a sizer and its priced fleets.
	shapeGrid = 1.05
)

// What a bucket is sized for (DayPlanRequest.SizeFor).
const (
	SizeForMean = "mean"
	SizeForP95  = "p95"
	SizeForMax  = "max"
	// SizeForP95Modulation is the p95 less the counting noise of a one-minute
	// rate (ModulationP95): a bucket of a steady Poisson stream is sized for
	// its mean, one whose rate swings for close to its p95.
	SizeForP95Modulation = LoadP95Modulation
)

// maxDayPlanLead bounds a stated scale-up lead time, seconds.
const maxDayPlanLead = 24 * 3600.0

// Where a role's scale-up lead time came from (RoleLead.Source).
const (
	LeadFromRequest = "request"
	LeadLearned     = "learned"
	LeadSeeded      = "seeded"
	LeadNone        = "none"
)

// A bucket's status.
const (
	BucketSized         = "sized"
	BucketTooLittleData = "tooLittleData"
	BucketNoData        = "noData"
	// BucketUnmet is a bucket whose rate no fleet within the bound serves.
	BucketUnmet = "unmet"
	// BucketRefused is a bucket no role could be sized for: every term
	// that sizes decode is refused (Refused says why).
	BucketRefused = "refused"
)

// A bucket's or an hour's verdict: the fleet it had against the one it
// needed.
const (
	DayVerdictUnder   = "under"
	DayVerdictOver    = "over"
	DayVerdictMatch   = "match"
	DayVerdictRefused = "refused"
)

// The flags a day plan adds to a bucket, beside the planner's own.
const (
	// FlagWindowShape is a bucket priced at the inputs' shape: its cycles
	// read no lengths of their own, or the plan prices with the
	// experimental models, which are fitted at that shape.
	FlagWindowShape = "WindowShape"
	// FlagExtrapolated is a bucket priced at a stated shape outside the
	// lengths the window's buckets observed.
	FlagExtrapolated = "Extrapolated"
	// FlagFewCyclesForP95 is a bucket asked for its p95 and sized for its
	// mean: it holds fewer than MinPercentileCycles cycles.
	FlagFewCyclesForP95 = "FewCyclesForP95"
	// FlagRateFromDecodeRows is a bucket with a cycle whose input carried no
	// model arrival rate: its rate is the decode rows' request rates summed.
	FlagRateFromDecodeRows = "RateFromDecodeRows"
	// FlagTPOTNotPriced is a bucket sized without its TPOT target, which the
	// source cannot price (Refused).
	FlagTPOTNotPriced = "TPOTNotPriced"
	// FlagPrefillNotPriced is a bucket whose prefill replicas are not sized,
	// the source being unable to price its TTFT (Refused).
	FlagPrefillNotPriced = "PrefillNotPriced"
	// FlagTTFTAtFloor is a bucket whose TTFT target is at the prefill TTFT
	// floor for its prompt, inside the floor's band over V_P and f
	// (whatif.TargetNearFloor): prefill is sized at the least target clear
	// of that band (Unanswerable.Achievable), said in the plan's refusals,
	// never at a count the floor's error decides.
	FlagTTFTAtFloor = "TTFTAtFloor"
	// FlagFleetRefused is a bucket whose fleet limit the source refuses at
	// more replicas than one (Refused, term fleet).
	FlagFleetRefused = "FleetRefused"
	// FlagWindowGapAtPeak is a bucket refused because a gap in the window,
	// at least RollingWindow long, borders it while it is the busiest sized
	// bucket (Refused, term window; refuseGapAtPeak).
	FlagWindowGapAtPeak = "WindowGapAtPeak"
	// FlagBucketBudgetExceeded is a bucket whose pricing ran past its share
	// of the plan budget (Refused, term budget; budgetSpent): it is not
	// sized, or, where its need was found before its verdict, has no
	// verdict, and the other buckets are answered.
	FlagBucketBudgetExceeded = "BucketBudgetExceeded"
	// FlagOtherVariantsServed is a bucket in which a prefill or decode
	// variant other than the priced ones served: the rate is the model's,
	// and part of it went to pods Actual does not count.
	FlagOtherVariantsServed = "OtherVariantsServed"
	// FlagBelowSettled is a bucket whose serving count is below the fleet
	// the deployment last settled at, capped at what it asked for in the
	// bucket (DayBucket.Settled): replicas out of serving and their
	// replacements starting, as in a rolling update or a restart. Actual is
	// still what served, and the verdict judges it.
	FlagBelowSettled = "BelowSettled"
	// FlagDecodeServedFloor is a bucket whose decode knee is held to at
	// least the rate the decode fleet that ran in it served stably
	// (Knobs.DecodeServed): figures past the knee decode's line reads on
	// its own carry whatif.DecodeServedFloor.
	FlagDecodeServedFloor = "DecodeServedFloor"
	// FlagTPOTScaled is a bucket whose decode steps are held to the TPOT
	// it measured (Knobs.TPOTScale): DayBucket.TPOTScaled says by how much
	// and at what decode count the scale was solved. Unflagged, a bucket
	// scaled to its own measurement read like one priced on the line, and
	// a plan's needed decode moved 3 to 21 between adjacent buckets with
	// nothing on the page to say why.
	FlagTPOTScaled = "TPOTScaled"
	// FlagMeasuredTTFTOverTarget is a bucket the model would call over
	// (a replica to spare) whose TTFT, as the router measured it in the
	// bucket, was over its target: it is given no verdict, since a fleet
	// that missed its TTFT target has nothing to spare (DayBucket.MeasuredTTFT).
	FlagMeasuredTTFTOverTarget = "MeasuredTTFTOverTarget"
)

// DayPlanRequest is POST /v1/dayplan. Every field but InputsID defaults as a
// size's does; the traffic's classes are refused, since the rates are the
// source's own, bucket by bucket.
type DayPlanRequest struct {
	InputsID    string      `json:"inputsId"`
	Traffic     *Traffic    `json:"traffic,omitempty"`
	SLO         *SLORequest `json:"slo,omitempty"`
	Assume      *Assume     `json:"assume,omitempty"`
	Headroom    *float64    `json:"headroom,omitempty"`
	MaxReplicas *FleetKnob  `json:"maxReplicas,omitempty"`
	// Step is a bucket's length, a Go duration ("5m"); default 5m.
	Step string `json:"step,omitempty"`
	// SizeFor is the rate of a bucket the fleet is sized for: "mean", "p95",
	// "p95-modulation" (the p95 less counting noise) or "max" of its cycles'
	// rates; default p95-modulation (#295). A bucket of fewer than MinPercentileCycles cycles
	// asked for its p95 or its p95 less counting noise is sized for its mean.
	SizeFor string `json:"sizeFor,omitempty"`
	// Lead is each role's scale-up lead time asked, seconds: how long before
	// its bucket a replica must start to be Ready when the bucket starts. A
	// role it does not set takes the start time the source learned
	// (fleet.<role>.startSeconds), else 0.
	Lead *DayLead `json:"lead,omitempty"`
	// MinRequests is the fewest requests a bucket must hold to be sized;
	// default 30.
	MinRequests *float64 `json:"minRequests,omitempty"`
	// ExperimentalModels requires the experimental TTFT and TPOT models its
	// inputs were resolved with (InputsRequest.TTFTModel and TPOTModel, the
	// class table's choice, or a server started with --experimental-ttft=v2
	// or --experimental-tpot=v2): inputs resolved with no experimental model
	// are refused. Unset, the plan is priced with whatever models the inputs
	// carry all the same, as a plan and a size on those inputs are priced (a
	// bucket's limit, its need and the fleet it had), so the day plan, the
	// fleets table and the What-if agree; the planner's own where they carry
	// none.
	ExperimentalModels bool `json:"experimentalModels,omitempty"`
	// ClassicModels prices the plan with the planner's own models, whatever
	// the inputs carry; it cannot be asked with ExperimentalModels.
	ClassicModels bool `json:"classicModels,omitempty"`
	// ControllerReplay asks, in replay mode, for what the controller
	// replayed over the recording played back with this switch set ordered
	// (ControllerAsShipped, ControllerPlannerRecipe): on each bucket it has
	// reached (DayBucket.ControllerReplayed), and how far it has
	// (DayPlanResponse.ControllerReplay). Empty asks for none.
	ControllerReplay string `json:"controllerReplay,omitempty"`
	// ControllerReplaySLOSource says where the plan's SLO came from on the
	// page (ControllerSLOSources): echoed on DayControllerReplay.SLOSource,
	// so the replay's answer says which SLO it was replayed at. Optional.
	ControllerReplaySLOSource string `json:"controllerReplaySLOSource,omitempty"`
	// KeepSizing keeps each bucket's sizing on the response, so that any
	// replica count can be priced again at the bucket with the group that
	// sized it (DayPlanResponse.PriceAt). Never on the wire.
	KeepSizing bool `json:"-"`
	// Latest sizes the window's latest complete bucket alone: the latest
	// that served traffic with at least 0.8 of the window's median cycles a
	// bucket (latestComplete), priced as the whole window's plan prices it.
	// A page asks it first, to draw the figures of now before the whole
	// window's plan lands.
	Latest bool `json:"latest,omitempty"`
}

// DayLead is each role's scale-up lead time, seconds; a role left out takes
// the source's.
type DayLead struct {
	Prefill *float64 `json:"prefill,omitempty"`
	Decode  *float64 `json:"decode,omitempty"`
}

// RoleLead is one role's scale-up lead time as the plan took it: Seconds,
// and Source "request", "learned" (the source's start time), "seeded" (a
// ScaledObject's replicaStartSeconds seed, nothing of the role measured) or
// "none" (0: neither asked nor learned).
type RoleLead struct {
	Seconds float64 `json:"seconds"`
	Source  string  `json:"source"`
	// Terms is what a lead from the source's start is made of, where the
	// source read its other terms (RoleInfo.StartLead); absent otherwise.
	Terms *LeadTerms `json:"terms,omitempty"`
}

// LeadTerms is a source's lead taken apart: Seconds is Detection plus
// Start plus WarmUp.
type LeadTerms struct {
	// DetectionSeconds is the controller's optimize interval.
	DetectionSeconds float64 `json:"detectionSeconds"`
	// StartSeconds is the start the lead waits on: the p90 of the role's
	// admitted starts, never under the start the source sizes on
	// (RoleInfo.StartSeconds), and StartStatistic "p90" where the p90 is
	// it, else "estimate".
	StartSeconds   float64 `json:"startSeconds"`
	StartStatistic string  `json:"startStatistic"`
	// WarmUpSeconds is how long a new replica waits Ready before its
	// reading counts.
	WarmUpSeconds float64 `json:"warmUpSeconds"`
}

// The start a source's lead waits on (LeadTerms.StartStatistic).
const (
	leadStartP90      = "p90"
	leadStartEstimate = "estimate"
)

// DayLeads is each role's scale-up lead time as the plan took it.
type DayLeads struct {
	Prefill RoleLead `json:"prefill"`
	Decode  RoleLead `json:"decode"`
}

// any says a role's lead is above 0.
func (l DayLeads) any() bool { return l.Prefill.Seconds > 0 || l.Decode.Seconds > 0 }

// DayPlanResponse is a day plan: every bucket, the hours they make, the
// summary, and what the source could not price.
type DayPlanResponse struct {
	// SelfCheck is the planner checked on the source the plan reads.
	SelfCheck     *SelfCheck `json:"selfCheck,omitempty"`
	SchemaVersion int        `json:"schemaVersion"`
	WhatifSchema  string     `json:"whatifSchema"`
	DayPlanID     string     `json:"dayPlanId"`
	InputsID      string     `json:"inputsId"`
	Banner        string     `json:"banner"`
	// From and To are the first bucket's start and the last bucket's end.
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// Step is a bucket's length, seconds.
	Step float64 `json:"step"`
	// SizeFor is what was asked of each bucket, and SizeForSource
	// "request" or "default"; each bucket says what it was sized for.
	SizeFor       string  `json:"sizeFor"`
	SizeForSource string  `json:"sizeForSource"`
	MinRequests   float64 `json:"minRequests"`
	// Lead is each role's scale-up lead time the held fleets are priced at
	// (DayBucket.Held); absent where neither role has one.
	Lead *DayLeads `json:"lead,omitempty"`
	// TTFT is absent with no TTFT target: neither the request nor the
	// policy sets one, and decode is sized alone (Refused, term ttft).
	TTFT *ResolvedObjective `json:"ttft,omitempty"`
	// TPOT is absent with no TPOT asked.
	TPOT        *ResolvedObjective `json:"tpot,omitempty"`
	Headroom    float64            `json:"headroom"`
	MaxReplicas FleetCounts        `json:"maxReplicas"`
	// Refused is every term the source could not price, which the plan
	// dropped, with what it did instead; empty when every term priced.
	Refused []DayRefusal `json:"refused"`
	Buckets []DayBucket  `json:"buckets"`
	Hours   []DayHour    `json:"hours"`
	Summary DaySummary   `json:"summary"`
	// Searched is how many fleets the day plan priced.
	Searched int `json:"searched"`
	// TTFTModel and TPOTModel are the experimental models the plan was
	// asked to price with (DayPlanRequest.ExperimentalModels), as the
	// inputs fitted them, an abstention included; absent where the plan is
	// the planner's own. A bucket a model priced carries its flag
	// (RankMixtureTTFT, TPOTDistribution) on its limit.
	TTFTModel *TTFTModelInfo `json:"ttftModel,omitempty"`
	TPOTModel *TPOTModelInfo `json:"tpotModel,omitempty"`
	// Models is which TTFT and TPOT models the plan is priced with, and
	// why: its inputs' (InputsResponse.Models).
	Models *ModelSelections `json:"models,omitempty"`
	// Notes are what the plan does not price, in words.
	Notes []string `json:"notes"`
	// Gaps is how much of the source's span its cycles cover; absent with
	// fewer than three distinct cycles. A bucket inside a gap has no data.
	Gaps *WindowGaps `json:"gaps,omitempty"`
	// ControllerReplay is the replayed controller's state, given where the
	// request asked for a switch set (DayPlanRequest.ControllerReplay).
	ControllerReplay *DayControllerReplay `json:"controllerReplay,omitempty"`
	// ControllerCycles is the replayed controller's every cycle inside the
	// plan's buckets, in order: what it recommended at each, where a
	// bucket's ControllerReplayed is the median over them. In passive mode
	// the recommendation is never applied, and only these show how it
	// moved from one cycle to the next. Absent where no replay ran.
	ControllerCycles []DayControllerCycle `json:"controllerCycles,omitempty"`
	// Aggregated is how a fleet with no prefill role was priced: its
	// buckets' needs are the pods' count (DayNeeded.Decode), Prefill
	// absent, and provisional (dayplan_agg.go). Absent on a P/D fleet.
	Aggregated *DayAggregated `json:"aggregated,omitempty"`
	// sizing is each bucket's group, kept where the request asked
	// (DayPlanRequest.KeepSizing); nil otherwise.
	sizing *daySizing
	// partial says a part of the plan ran past its share of the plan
	// budget and was flagged (budgetSpent): the answer is kept from the
	// cache, so that the same plan asked again prices it again.
	partial bool
}

// DayRefusal is a term the source cannot price at any rate: the role it
// sizes, the term ("ttft", "tpot" or "decodeKnee"), the reason and its
// detail, what to do about it (Hint), what the plan did instead (Effect),
// and how many buckets it touched.
type DayRefusal struct {
	Role    string `json:"role"`
	Term    string `json:"term"`
	Reason  string `json:"reason"`
	Detail  string `json:"detail"`
	Hint    string `json:"hint"`
	Effect  string `json:"effect"`
	Buckets int    `json:"buckets"`
}

// DayRate is a bucket's or an hour's request rate over its cycles, r/s.
type DayRate struct {
	Mean float64 `json:"mean"`
	P95  float64 `json:"p95"`
	Max  float64 `json:"max"`
	// P95Modulation is the p95 less the counting noise of a one-minute rate
	// (ModulationP95); given only on a bucket sized for it.
	P95Modulation *float64 `json:"p95Modulation,omitempty"`
}

// DayShape is the lengths a bucket was priced at, and Source "bucket" (its
// own cycles'), "window" (the inputs') or "stated" (the request's mix).
type DayShape struct {
	PromptTokens  *float64 `json:"promptTokens,omitempty"`
	OutputTokens  *float64 `json:"outputTokens,omitempty"`
	PrefixHitRate *float64 `json:"prefixHitRate,omitempty"`
	Source        string   `json:"source"`
	// Model is the shape the experimental models read for the bucket, over
	// a window around it, where the plan is asked for them and a model
	// prices a target it asks (dayplan_shape.go); absent otherwise.
	Model *DayModelShape `json:"model,omitempty"`
}

// neededWhat names what a size's needed fleet is the fewest of: GPUs where
// the roles' GPUs per replica are stated and differ, else replicas (where
// they are equal the fewest GPUs are the fewest replicas).
func neededWhat(gpusPerReplica FleetCounts) string {
	if WeighsGPUs(gpusPerReplica) {
		return "fewest GPUs"
	}
	return "fewest replicas"
}

// neededOrder is the order neededWhat's search ranks fleets in, in words.
func neededOrder(gpusPerReplica FleetCounts) string {
	if WeighsGPUs(gpusPerReplica) {
		return fmt.Sprintf("the fewest GPUs at %d a prefill and %d a decode replica, ties to fewer replicas, then fewer decode",
			gpusPerReplica.Prefill, gpusPerReplica.Decode)
	}
	return "the fewest in all, ties to fewer decode"
}

// WeighsGPUs reports whether a size's search on gpusPerReplica ranks fleets
// otherwise than by replicas: both roles stated, and unequal.
func WeighsGPUs(gpusPerReplica FleetCounts) bool {
	w, on := ReplicaCost(gpusPerReplica)
	return on == MinimizesGPUs && w.Prefill != w.Decode
}

// DayNeeded is the cheapest fleet that serves a bucket's rate, the fewest
// GPUs or replicas (SmallestFleet, ReplicaCost), ties going to fewer
// replicas, then fewer decode: one fleet that serves it, and
// another mix may serve it too. Prefill is absent where the source cannot
// price it (Refused); Decode is then sized on decode's own limit alone, a
// lower bound (AtLeast): the fleet's limit, which decode admission can hold
// down, is not priced. A need over several buckets (an hour's, the peak)
// where some priced prefill and some did not carries the most prefill of
// those that did, and is a lower bound in both roles (AtLeast).
type DayNeeded struct {
	Prefill *int `json:"prefill,omitempty"`
	Decode  int  `json:"decode"`
	AtLeast bool `json:"atLeast,omitempty"`
}

// DayBucket is one bucket: what it saw, what it was sized for, the fleet it
// needed and the fleet it had.
type DayBucket struct {
	Start time.Time `json:"start"`
	// Samples is the cycles in the bucket, and Requests the requests they
	// carried (the mean rate times the time they cover).
	Samples  int      `json:"samples"`
	Requests float64  `json:"requests"`
	Rate     *DayRate `json:"rate,omitempty"`
	// SizedFor is the statistic of the cycles' rates the bucket was sized
	// for, and SizedRate that rate.
	SizedFor  string   `json:"sizedFor,omitempty"`
	SizedRate *float64 `json:"sizedRate,omitempty"`
	Shape     DayShape `json:"shape"`
	Status    string   `json:"status"`
	// Needed is the cheapest fleet that serves SizedRate (sized), and Limit
	// the limit they were sized on.
	Needed *DayNeeded `json:"needed,omitempty"`
	Limit  *Figure    `json:"limit,omitempty"`
	// Held is the fleet the plan holds in the bucket with each role's
	// scale-up lead: the role's most need over the bucket and every bucket
	// that starts within the lead after it ends, whose replicas must start
	// in it to be Ready in time (heldOf). Given only with a lead; a bucket
	// not sized itself can hold the replicas of one after it.
	Held *DayNeeded `json:"held,omitempty"`
	// HadLimit is the limit of the fleet the bucket had, priced whole at the
	// same targets and headroom: the verdict's basis.
	HadLimit *Figure `json:"hadLimit,omitempty"`
	// Unmet is why no fleet within the bound serves the rate, and UnmetRole
	// the role short: "prefill", "decode" or "fleet" (both).
	Unmet     *Refusal `json:"unmet,omitempty"`
	UnmetRole string   `json:"unmetRole,omitempty"`
	// Actual is the median serving pods of each priced variant over the
	// bucket's cycles; absent with no cycles.
	Actual *FleetCounts `json:"actual,omitempty"`
	// NotServing is the median, over the bucket's cycles, of each priced
	// role's replicas asked for and not serving: replicas that exist and
	// are not ready (starting, unschedulable, or held by an admission gate
	// such as Kueue's; learnreplay.CycleSample). Actual leaves them out;
	// absent when both are 0.
	NotServing *FleetCounts `json:"notServing,omitempty"`
	// Settled is the fleet the deployment last settled at, by the bucket's
	// last cycle: each role's serving count over the latest run of at least
	// two minutes in which every replica its scale target owned was serving
	// (settledSeries), capped at the most each role asked for (serving and
	// not serving) at any of the bucket's cycles, so a count the deployment
	// no longer asks for is not given. Given only where Actual is below it in some role, the
	// bucket then flagged BelowSettled: groups out of serving and their
	// replacements still starting, as in a rolling update or a restart.
	// Actual stays what served; this is the count the fleet returns to.
	Settled *FleetCounts `json:"settled,omitempty"`
	// Controller is what the controller published over the bucket's
	// cycles (DayController); absent where no cycle carried any of it: a
	// source with no controller, or one the capture could not read. Needed
	// is the planner's figure; this is the controller's own.
	Controller *DayController `json:"controller,omitempty"`
	// ControllerReplayed is what the controller replayed over the
	// recording ordered over the bucket's cycles, with the switch set asked
	// (DayPlanResponse.ControllerReplay), under no quota or inventory;
	// absent where the replay has not reached the bucket or was not asked
	// for. ControllerReplayedWarmUp says some of those cycles are a cold
	// start's warm-up.
	ControllerReplayed       *DayController `json:"controllerReplayed,omitempty"`
	ControllerReplayedWarmUp bool           `json:"controllerReplayedWarmUp,omitempty"`
	Verdict                  string         `json:"verdict,omitempty"`
	// Scope is ScopeDecodeOnly where the verdict judges decode alone: the
	// source did not price prefill, so "over" says decode has a replica to
	// spare, never that the fleet does. Empty on a whole fleet's verdict.
	Scope string `json:"scope,omitempty"`
	// MeasuredTTFT is the TTFT the router measured in the bucket at the TTFT
	// target's statistic, seconds, read as a backtest step reads it (the
	// bucket's last cycle, whose window covers it); absent with no router
	// histogram, too few requests to read the statistic, or no TTFT target.
	MeasuredTTFT *float64 `json:"measuredTTFT,omitempty"`
	// TPOTScaled is, on a bucket flagged FlagTPOTScaled, the scale decode's
	// steps were held to and where it was solved; absent otherwise.
	TPOTScaled *TPOTScaled `json:"tpotScaled,omitempty"`
	// TPOTFloor is, where the TPOT target is under the lowest TPOT the
	// needed decode was measured to run at, that floor against the target
	// and the same in plain words: Needed is sized at the floor, and does
	// not meet the target as priced. Absent otherwise.
	TPOTFloor *DayTPOTFloor `json:"tpotFloor,omitempty"`
	// Trust is what the source's self-check says of Verdict, as a
	// report's verdict's: "not trusted: ..." when the verdict rests on
	// figures it found inconsistent (the day plan then exits
	// ExitUntrusted), "not covered by the self-check: ..." when the
	// sized rate on the fleet the bucket had is not one it tested; empty
	// otherwise (JudgeTrust).
	Trust string   `json:"trust,omitempty"`
	Flags []string `json:"flags,omitempty"`
}

// TPOTScaled is the scale a bucket's decode steps were held to
// (Knobs.TPOTScale, bucketTPOTScale): Scale times as long as the line
// prices them, solved so the model's TPOT at the Decode replicas that ran
// in the bucket, at its rate, is the Measured TPOT at Statistic.
type TPOTScaled struct {
	Scale     float64 `json:"scale"`
	Decode    int     `json:"decode"`
	Measured  float64 `json:"measured"`
	Statistic string  `json:"statistic"`
}

// DayHour is one hour of buckets, for a table: its rate over every cycle,
// the fleet that holds every one of its sized buckets, the median it had,
// and its verdict: under when any bucket was under or unmet, refused when
// every bucket with data was refused, over when every sized bucket was over.
type DayHour struct {
	Start time.Time `json:"start"`
	Rate  *DayRate  `json:"rate,omitempty"`
	// Needed is a fleet that holds every sized bucket of the hour, priced
	// again at each bucket's rate and shape: the fewest of the buckets' own
	// fleets that holds them all, else each role's most (holding). Busiest is the fleet of the one bucket of the highest
	// sized rate, which need not hold the others: a bucket of long outputs
	// at a lower rate can need more decode.
	Needed  *DayNeeded `json:"needed,omitempty"`
	Busiest *DayNeeded `json:"busiest,omitempty"`
	// Held is each role's most held over the hour's buckets
	// (DayBucket.Held): the need and the replicas starting ahead of the
	// next buckets. Given only with a lead.
	Held *DayNeeded `json:"held,omitempty"`
	// NotConfirmed says Needed, priced again, fell short at a bucket of the
	// hour: a fleet limit that does not rise with the replicas.
	NotConfirmed bool `json:"notConfirmed,omitempty"`
	// Actual is each role's median serving replicas over the hour's
	// buckets that had data (DayBucket.Actual), as a bucket's own is the
	// median over its cycles. The least of them would read a
	// single bucket's dip as the hour's fleet.
	Actual *FleetCounts `json:"actual,omitempty"`
	// NotServing is, for each role, the replicas asked for and not serving
	// in a bucket that had the hour's Actual, the most of those at a tie:
	// had and (+n) read off one bucket, so a replica serving in one bucket
	// and restarting in another is not counted twice. Absent when none
	// was.
	NotServing *FleetCounts `json:"notServing,omitempty"`
	Verdict    string       `json:"verdict,omitempty"`
	// Scope is ScopeDecodeOnly where a bucket the verdict counts judged
	// decode alone (DayBucket.Scope); an hour under is decode's alone only
	// where no bucket of the whole fleet in it was under.
	Scope string `json:"scope,omitempty"`
	// Sized and Unmet are how many of its buckets were sized and unmet.
	Sized int `json:"sized"`
	Unmet int `json:"unmet"`
	// Trust is its worst bucket's Trust, its opening words only: TrustNot,
	// or TrustNotCovered; empty when every bucket's is.
	Trust string `json:"trust,omitempty"`
}

// DaySummary is the plan in a few figures. The needed and the had
// replica-hours over the sized buckets compare like with like; HadAll is
// what the fleet ran over every bucket with data. Every figure of a need is
// absent when no bucket was sized; a role's is absent when it was not
// priced.
type DaySummary struct {
	// PeakNeeded is a fleet that holds every sized bucket of the plan, as
	// an hour's Needed holds the hour's; BusiestNeeded the fleet of the one
	// bucket of the highest sized rate, and MinNeeded that of the lowest.
	// PeakNotConfirmed says PeakNeeded, priced again, fell short at a bucket.
	PeakNeeded       *DayNeeded `json:"peakNeeded,omitempty"`
	BusiestNeeded    *DayNeeded `json:"busiestNeeded,omitempty"`
	PeakNotConfirmed bool       `json:"peakNotConfirmed,omitempty"`
	MinNeeded        *DayNeeded `json:"minNeeded,omitempty"`
	// Unreachable are the buckets unmet because the TPOT target is under
	// the lowest TPOT decode was measured at: no count reaches it, so
	// PeakNeeded, which holds the sized buckets, does not hold them, and the
	// needed hours leave them out. Unresolved are the buckets whose TPOT
	// percentile target the histogram cannot tell from that floor
	// (whatif.TPOTPercentileUnresolvedFlag): no count is shown to meet it,
	// and none is shown not to. Each absent where none.
	Unreachable []time.Time `json:"unreachable,omitempty"`
	Unresolved  []time.Time `json:"unresolved,omitempty"`
	// NeededReplicaHours and HadReplicaHours are over the sized buckets;
	// HadReplicaHoursAll over every bucket with data. A bucket counts for the
	// span its samples cover, never more than the step.
	NeededReplicaHours *RoleHours `json:"neededReplicaHours,omitempty"`
	HadReplicaHours    *RoleHours `json:"hadReplicaHours,omitempty"`
	HadReplicaHoursAll RoleHours  `json:"hadReplicaHoursAll"`
	// HeldReplicaHours is the need's replica-hours with each scale-up's
	// replicas held from one lead before their bucket, over the plan (the
	// held fleet at every moment, heldHours); HeldGPUHours its GPU-hours.
	// Given only with a lead, prefill's only when every sized bucket priced
	// prefill.
	HeldReplicaHours *RoleHours `json:"heldReplicaHours,omitempty"`
	HeldGPUHours     *float64   `json:"heldGpuHours,omitempty"`
	// GPUsPerReplica is the priced variants' GPUs per replica, where the
	// source states them; the GPU-hours follow the replica-hours.
	GPUsPerReplica *FleetCounts `json:"gpusPerReplica,omitempty"`
	// SizedOnGPUs is the GPUs per replica the buckets' search weighed each
	// role by (ReplicaCost), set only where they differ between the roles
	// and the search so ranked fleets by GPUs rather than by replicas.
	SizedOnGPUs    *FleetCounts `json:"sizedOnGpus,omitempty"`
	NeededGPUHours *float64     `json:"neededGpuHours,omitempty"`
	HadGPUHours    *float64     `json:"hadGpuHours,omitempty"`
	HadGPUHoursAll *float64     `json:"hadGpuHoursAll,omitempty"`
	// UnderHours are the hours with a bucket under or unmet (SLO risk),
	// OverHours those whose every sized bucket was over, the whole fleet
	// judged (waste), DecodeOverHours those over with decode judged alone
	// (DayHour.Scope): decode has a replica to spare, and prefill was not
	// sized, so they are no fleet's waste. RefusedHours are those whose
	// every bucket with data was refused.
	UnderHours      []time.Time `json:"underHours"`
	OverHours       []time.Time `json:"overHours"`
	DecodeOverHours []time.Time `json:"decodeOverHours"`
	RefusedHours    []time.Time `json:"refusedHours"`
	Counts          DayCounts   `json:"counts"`
}

// RoleHours is replica-hours per role; Prefill is absent where prefill was
// not priced.
type RoleHours struct {
	Prefill *float64 `json:"prefill,omitempty"`
	Decode  float64  `json:"decode"`
}

// DayCounts is how many buckets ended each way, and how many were sized for
// each statistic.
type DayCounts struct {
	Sized         int `json:"sized"`
	Unmet         int `json:"unmet"`
	Refused       int `json:"refused"`
	TooLittleData int `json:"tooLittleData"`
	NoData        int `json:"noData"`
	Under         int `json:"under"`
	Over          int `json:"over"`
	Match         int `json:"match"`
	SizedForMean  int `json:"sizedForMean"`
	SizedForP95   int `json:"sizedForP95"`
	SizedForMax   int `json:"sizedForMax"`
	// SizedForP95Modulation is how many were sized for the p95 less
	// counting noise.
	SizedForP95Modulation int `json:"sizedForP95Modulation,omitempty"`
	// PrefillNotPriced is how many sized buckets have no prefill figure.
	PrefillNotPriced int `json:"prefillNotPriced"`
	// MeasuredTTFT is how many buckets read a measured TTFT
	// (DayBucket.MeasuredTTFT), and MeasuredTTFTOver how many of those were
	// over the TTFT target: the SLO missed as measured, whatever the plan
	// priced.
	MeasuredTTFT     int `json:"measuredTTFT"`
	MeasuredTTFTOver int `json:"measuredTTFTOver"`
	// Untrusted and NotCovered are how many buckets' verdicts the
	// self-check does not trust, and does not cover (DayBucket.Trust).
	Untrusted  int `json:"untrusted,omitempty"`
	NotCovered int `json:"notCovered,omitempty"`
}

// handleDayPlan is POST /v1/dayplan.
func (s *Server) handleDayPlan(w http.ResponseWriter, r *http.Request) {
	var req DayPlanRequest
	if !s.readLongJSON(w, r, &req, maxBody) {
		return
	}
	if err := checkControllerSLOSource(req.ControllerReplaySLOSource); err != nil {
		writeErr(w, err)
		return
	}
	if err := checkControllerSet(req.ControllerReplay); err != nil {
		writeErr(w, err)
		return
	}
	body, err := s.dayPlan(r.Context(), req)
	if err == nil && req.ControllerReplay != "" {
		// After the cache: the plan is the same as the replay advances,
		// what the replayed controller has reached is not.
		if e, ok := s.inputs.get(req.InputsID); ok {
			body, err = s.withReplayedController(r.Context(), body, e, req.ControllerReplay, req.ControllerReplaySLOSource)
		}
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	writeBody(w, body)
}

// dayPlan answers req, from the cache when asked before, on one plan slot.
func (s *Server) dayPlan(ctx context.Context, req DayPlanRequest) ([]byte, error) {
	e, ok := s.inputs.get(req.InputsID)
	if !ok {
		return nil, errUnknownInputs
	}
	q, err := dayQuestionOf(e, req)
	if err != nil {
		return nil, err
	}
	id := contentID("dayplan", q.key())
	if b, ok := s.sizes.get(id); ok {
		return b, nil
	}
	return s.sizeFlight.doFor(ctx, id, func() ([]byte, error) {
		if b, ok := s.sizes.get(id); ok {
			return b, nil
		}
		if !acquire(s.planSlots) {
			return nil, errBusy
		}
		defer func() { <-s.planSlots }()
		bctx, cancel := context.WithTimeoutCause(ctx, s.planBudget, errPlanBudget)
		defer cancel()
		out, err := q.plan(bctx)
		if err != nil {
			if context.Cause(bctx) == errPlanBudget && ctx.Err() == nil {
				return nil, BudgetError{Budget: s.planBudget, Advice: budgetDayPlanAdvice}
			}
			return nil, err
		}
		out.SchemaVersion, out.WhatifSchema, out.DayPlanID, out.InputsID, out.Banner = SchemaVersion, s.whatifSchema, id, e.id, banner
		// The source's self-check was read before this plan stated anything.
		out.SelfCheck = e.doc.SelfCheck.RanWithout(q.stated(false))
		out.JudgeTrust()
		body, err := marshal(out)
		if err != nil || out.partial {
			return body, err
		}
		return s.sizes.add(id, body), nil
	})
}

// DayPlan answers req against a source resolved outside a server: the CLI's
// day-plan, on the same code path as POST /v1/dayplan. whatifSchema is the
// CLI schema the figures follow, as Config.WhatifSchema.
func DayPlan(ctx context.Context, res *Resolved, req DayPlanRequest, whatifSchema string) (*DayPlanResponse, error) {
	doc := res.Inputs
	doc.InputsID = contentID("inputs", res.Content)
	e := &inputsEntry{id: doc.InputsID, doc: doc, pricer: res.Pricer, series: res.Series, latency: res.Latency}
	if doc.Fleet.Prefill == nil {
		// A fleet with no prefill role is sized on the aggregated models,
		// fitted on the source's per-rank series (dayplan_agg.go).
		e.mixture, e.engine = res.Mixture, res.Engine
		e.agg = &aggOnce{}
	}
	if req.ExperimentalModels && doc.Fleet.Prefill != nil {
		// The models are fitted on the source as POST /v1/inputs fits them:
		// each one the source was resolved for (Resolved.Mixture, Decode),
		// and read each bucket's own shape from the same series.
		o := res.TTFTModel
		if o.Model == "" {
			o = TTFTModelOptions{Model: string(whatif.QueueRankMixture), Stratified: whatif.DefaultRankMixtureStratified}
		}
		withModels(e, res, o)
		e.mixture, e.decode, e.engine = res.Mixture, res.Decode, res.Engine
	}
	req.InputsID = e.id
	q, err := dayQuestionOf(e, req)
	if err != nil {
		return nil, err
	}
	out, err := q.plan(ctx)
	if err != nil {
		return nil, err
	}
	if res.Folds != nil {
		out.SelfCheck = SelfCheckOf(ctx, res, SelfCheckInfo{PlannerVersion: res.PlannerVersion, Stated: q.stated(true)})
		out.JudgeTrust()
	}
	out.SchemaVersion, out.WhatifSchema, out.DayPlanID, out.InputsID, out.Banner = SchemaVersion, whatifSchema,
		contentID("dayplan", q.key()), e.id, banner
	return out, nil
}

// modelNotes names the experimental models out was asked to price with,
// in out (TTFTModel, TPOTModel) and in words: how many sized buckets each
// priced, by the flag it puts on a bucket's limit, and why the rest are the
// planner's own. sized is the sized buckets' groups, by index. Nil where
// none was asked.
func (q *dayQuestion) modelNotes(out *DayPlanResponse, sized map[int]sizedBucket) []string {
	m := q.models
	if m == nil {
		return nil
	}
	note := func(label, model string, flag whatif.Flag, abstained string, whyNot func(*dayGroup) string) string {
		if abstained != "" {
			return fmt.Sprintf("%s (%s) asked: it abstained on this source (%s), so the planner's own prices every bucket.", label, model, abstained)
		}
		// Why each sized bucket the model did not price is the planner's.
		n, missed := 0, map[string]int{}
		for i, s := range sized {
			if b := out.Buckets[i]; b.Limit != nil && slices.Contains(b.Limit.Flags, string(flag)) {
				n++
				continue
			}
			missed[cmp.Or(whyNot(s.g), "it priced the fleet, but not the limit the bucket was sized on")]++
		}
		rest := ""
		if len(missed) > 0 {
			var why []string
			for _, w := range slices.Sorted(maps.Keys(missed)) {
				why = append(why, fmt.Sprintf("%s (%d)", w, missed[w]))
			}
			rest = " The rest are the planner's own: " + strings.Join(why, "; ") + "."
		}
		return fmt.Sprintf("%s (%s) priced %d of the %d sized buckets, flagged %s: where it prices TTFT or TPOT the planner refuses, the role is "+
			"sized on it.%s It prices the source's own traffic, so a bucket sized at a stated shape or term is the planner's own. Not validated: every figure it sets reads OUTSIDE VALIDATED REGION.",
			label, model, n, len(sized), flag, rest)
	}
	var notes []string
	if m.ttft != nil {
		info := m.ttft.info
		out.TTFTModel = &info
		notes = append(notes, note(info.Label, info.Model, whatif.RankMixtureTTFT, info.Abstained, func(g *dayGroup) string {
			if q.noTTFT {
				return "the plan prices no TTFT target"
			}
			return g.z.models.ttft.notPricedAt(probeKnobs(g))
		}))
	}
	if m.tpot != nil {
		info := m.tpot.info
		out.TPOTModel = &info
		notes = append(notes, note(TPOTModelLabel, info.Model, whatif.TPOTDistribution, info.Abstained, func(g *dayGroup) string {
			if g.z.sc.TPOT == nil {
				return "the plan prices no TPOT target"
			}
			return g.z.models.tpot.notPricedAt(probeKnobs(g))
		}))
	}
	return notes
}

// probeKnobs is g's knobs at one replica a role, as the plan probes each
// shape (group): what a model's notPricedAt reads for the group's buckets.
func probeKnobs(g *dayGroup) Knobs {
	k := g.z.k
	k.Prefill, k.Decode = 1, 1
	return k
}

// withModels fits on e the experimental models res was resolved for: the
// TTFT model where it carries each cycle's rank mixture, the TPOT model
// where it carries each cycle's decode, each as POST /v1/inputs fits it.
func withModels(e *inputsEntry, res *Resolved, o TTFTModelOptions) {
	if res.Mixture != nil {
		e.ttftModel = fitMainMixtureOf(&inputsEntry{doc: e.doc, series: res.Series, latency: res.Latency, mixture: res.Mixture, engine: res.Engine}, o)
	}
	if res.Decode != nil {
		e.tpotModel = fitMainTPOT(&inputsEntry{doc: e.doc, series: res.Series, latency: res.Latency, decode: res.Decode, engine: res.Engine}, res.TPOTModel, res.TPOTMinFitSteps)
	}
}

// dayQuestion is a day plan's request checked against its inputs.
type dayQuestion struct {
	// models is the experimental models the plan prices with, nil for the
	// planner's own (DayPlanRequest.ExperimentalModels).
	models      *experimentalModels
	e           *inputsEntry
	sc          Scenario
	k           Knobs
	step        time.Duration
	sizeFor     string
	sizeFromReq bool
	minRequests float64
	bound       FleetCounts
	// noTTFT says neither the request nor the policy sets a TTFT target:
	// prefill is not sized, and decode is sized alone.
	noTTFT bool
	// lead is each role's scale-up lead time.
	lead DayLeads
	// keep is DayPlanRequest.KeepSizing.
	keep bool
	// latest is DayPlanRequest.Latest.
	latest bool
	// agg is the aggregated models a fleet with no prefill role is sized
	// on (dayplan_agg.go); nil on a P/D fleet.
	agg *aggModels
}

// key is what names the day plan's answer.
func (q *dayQuestion) key() any {
	plain := struct {
		Scenario    Scenario
		Step        time.Duration
		SizeFor     string
		MinRequests float64
		Bound       FleetCounts
		NoTTFT      bool
		Lead        DayLeads
	}{q.sc, q.step, q.sizeFor, q.minRequests, q.bound, q.noTTFT, q.lead}
	var key any = plain
	if q.models != nil {
		// A plan priced with the experimental models is another plan; the
		// planner's own keeps the id it had.
		key = struct {
			Plain  any
			Models bool
		}{plain, true}
	}
	if q.latest {
		// The latest bucket alone is another answer; the whole window's
		// keeps its id.
		key = struct {
			Key    any
			Latest bool
		}{key, true}
	}
	return key
}

// stated is what the plan states in place of what its source gave, named
// as the CLI's flags or the API's keys.
func (q *dayQuestion) stated(cli bool) *Stated {
	return &Stated{Assume: q.k.Assume, ArrivalCV2: q.k.ArrivalCV2, PromptTokens: q.k.PromptTokens, OutputTokens: q.k.OutputTokens, CLI: cli,
		arrivalKey: "traffic.arrivalCV2"}
}

// CheckDayPlan checks what of req needs no source: the step, what a bucket
// is sized for, the request floor, the bound, the traffic, the targets'
// statistics and the headroom. The CLI checks its flags with it before the
// replay, which can take minutes; dayQuestionOf checks the rest against the
// inputs. A target left to the policy is taken as set: the stand-in policy
// sets both.
func CheckDayPlan(req DayPlanRequest) error {
	if _, err := dayQuestionOfRequest(req); err != nil {
		return err
	}
	stand := InputsResponse{Fleet: FleetInfo{Prefill: &RoleInfo{Replicas: 1}, Decode: RoleInfo{Replicas: 1}},
		Policy: PolicyInfo{Headroom: 1, TTFT: &PolicyObjective{Statistic: defaultTTFTStatistic, Seconds: 1},
			TPOT: &PolicyObjective{Statistic: statisticMean, Seconds: 1}}}
	_, _, err := dayScenarioOf(&stand, "", req)
	return err
}

// dayQuestionOfRequest is the day plan's question as far as req alone says
// it: every check that needs no inputs.
func dayQuestionOfRequest(req DayPlanRequest) (*dayQuestion, error) {
	if t := req.Traffic; t != nil && t.Classes != nil {
		return nil, InputErrorf("traffic.classes: a day plan sizes each bucket for its own observed rate; give the mix and arrivalCV2 only")
	}
	if t := req.Traffic; t != nil && t.Mix != nil && t.Mix.Latest {
		return nil, InputErrorf("traffic.mix: \"latest\" is a plan's or a size's; a day plan prices each bucket at its own mix")
	}
	if t := req.Traffic; t != nil && t.Mix != nil && t.Mix.Bucket != nil {
		return nil, InputErrorf("traffic.mix.bucket is a plan's or a size's; a day plan prices each bucket at its own mix")
	}
	if t := req.Traffic; t != nil && t.Mix != nil && t.Mix.PrefixHitRate != nil {
		return nil, InputErrorf("traffic.mix.prefixHitRate: a day plan prices each bucket's prompt as its own cycles read it; state a hit on a plan or a size")
	}
	q := &dayQuestion{step: DefaultDayPlanStep, minRequests: DefaultMinRequests, sizeFor: SizeForP95Modulation, keep: req.KeepSizing,
		latest: req.Latest}
	if req.Step != "" {
		d, err := time.ParseDuration(req.Step)
		if err != nil || d < minDayPlanStep || d > maxDayPlanStep {
			return nil, InputErrorf("step %q, want a duration from %s to %s", req.Step, minDayPlanStep, maxDayPlanStep)
		}
		q.step = d
	}
	if m := req.MinRequests; m != nil {
		if !(*m >= 0) || math.IsInf(*m, 1) {
			return nil, InputErrorf("minRequests %g, want 0 or more", *m)
		}
		q.minRequests = *m
	}
	var err error
	if q.bound, err = sizeBound(req.MaxReplicas); err != nil {
		return nil, err
	}
	switch req.SizeFor {
	case "":
	case SizeForMean, SizeForP95, SizeForP95Modulation, SizeForMax:
		q.sizeFor, q.sizeFromReq = req.SizeFor, true
	default:
		return nil, InputErrorf("sizeFor %q, want %s, %s, %s or %s", req.SizeFor, SizeForMean, SizeForP95, SizeForP95Modulation, SizeForMax)
	}
	if l := req.Lead; l != nil {
		for _, x := range []struct {
			name string
			v    *float64
			to   *RoleLead
		}{{"lead.prefill", l.Prefill, &q.lead.Prefill}, {"lead.decode", l.Decode, &q.lead.Decode}} {
			if x.v == nil {
				continue
			}
			if !(*x.v >= 0) || *x.v > maxDayPlanLead {
				return nil, InputErrorf("%s %g, want 0 to %g seconds", x.name, *x.v, maxDayPlanLead)
			}
			*x.to = RoleLead{Seconds: *x.v, Source: LeadFromRequest}
		}
	}
	return q, nil
}

// leadOf is a role's lead: the one asked, else the start time the source
// learned for the role, else none. Where the source read the lead's other
// terms (RoleInfo.StartLead), a lead from its start is the detection delay
// plus the start's p90 (never under the start) plus the warm-up
// (leadTermsOf).
func leadOf(asked RoleLead, role *RoleInfo) RoleLead {
	var l RoleLead
	switch {
	case asked.Source == LeadFromRequest:
		return asked
	case role != nil && role.StartSeconds != nil && *role.StartSeconds > 0 && role.StartSeeded:
		l = RoleLead{Seconds: *role.StartSeconds, Source: LeadSeeded}
	case role != nil && role.StartSeconds != nil && *role.StartSeconds > 0:
		l = RoleLead{Seconds: *role.StartSeconds, Source: LeadLearned}
	default:
		return RoleLead{Source: LeadNone}
	}
	if role.StartLead != nil {
		l.Terms = leadTermsOf(l.Seconds, role.StartLead)
		l.Seconds = l.Terms.DetectionSeconds + l.Terms.StartSeconds + l.Terms.WarmUpSeconds
	}
	return l
}

// leadTermsOf is the lead's terms on a start of start seconds: the larger
// of start and the p90 of the admitted starts, between the detection delay
// and the warm-up. A term that is not positive, NaN included, is 0.
func leadTermsOf(start float64, info *StartLeadInfo) *LeadTerms {
	positive := func(x float64) float64 {
		if !(x > 0) {
			return 0
		}
		return x
	}
	t := &LeadTerms{DetectionSeconds: positive(info.DetectionSeconds), StartSeconds: start, StartStatistic: leadStartEstimate,
		WarmUpSeconds: positive(info.WarmUpSeconds)}
	if p := info.StartP90Seconds; p != nil && *p > start {
		t.StartSeconds, t.StartStatistic = *p, leadStartP90
	}
	return t
}

// dayScenarioOf is the scenario a day plan prices on in: req's SLO, mix,
// arrivals, assumed terms and headroom, at one replica a role and no rate
// (each bucket's is its own). With no TTFT target, from req or the policy,
// the scenario carries none (noTTFT): decode is sized alone.
func dayScenarioOf(in *InputsResponse, id string, req DayPlanRequest) (sc Scenario, noTTFT bool, err error) {
	one := 1
	traffic := &Traffic{Classes: &Classes{Critical: &ClassRate{Rate: ptr(1)}}}
	if req.Traffic != nil {
		traffic.Mix, traffic.ArrivalCV2 = req.Traffic.Mix, req.Traffic.ArrivalCV2
	}
	slo := req.SLO
	noTTFT = in.Policy.TTFT == nil && (slo == nil || slo.TTFT == nil || slo.TTFT.Target == nil)
	if noTTFT {
		// A stand-in target, so that the scenario's checks of the rest run as
		// on any source; the plan never prices TTFT at it (group).
		s := SLORequest{TPOT: nil, TTFT: &Objective{Target: ptr(1.0)}}
		if slo != nil {
			s.TPOT = slo.TPOT
			if slo.TTFT != nil {
				s.TTFT.Statistic, s.TTFT.BucketTargets = slo.TTFT.Statistic, slo.TTFT.BucketTargets
			}
		}
		slo = &s
	}
	sc, err = scenarioOf(in, PlanRequest{InputsID: id, Fleet: &FleetKnob{Prefill: &one, Decode: &one},
		Traffic: traffic, SLO: slo, Assume: req.Assume, Headroom: req.Headroom})
	sc.Rate, sc.Concurrency = nil, nil
	return sc, noTTFT, err
}

// dayQuestionOf checks req against e.
func dayQuestionOf(e *inputsEntry, req DayPlanRequest) (*dayQuestion, error) {
	if len(e.series) == 0 {
		return nil, InputErrorf("the source carries no cycles to plan a day from")
	}
	q, err := dayQuestionOfRequest(req)
	if err != nil {
		return nil, err
	}
	q.e = e
	if e.doc.Fleet.Prefill == nil {
		// A fleet with no prefill role is sized on the aggregated models,
		// fitted on the inputs (dayplan_agg.go); the experimental models
		// asked of a P/D plan do not apply to it.
		q.agg = e.aggModels()
	}
	switch {
	case req.ExperimentalModels && req.ClassicModels:
		return nil, InputErrorf("experimentalModels and classicModels: ask for one")
	case req.ClassicModels, q.agg != nil:
	case !req.ExperimentalModels:
		// The models a plan and a size on these inputs price with
		// (sizer.models: e.models()), so the three agree.
		q.models = e.models()
	default:
		if q.models = e.models(); q.models == nil {
			return nil, InputErrorf("experimentalModels: the inputs were resolved with no experimental model; resolve them with ttftModel %q or %q "+
				"or tpotModel %q (or start the server with --experimental-ttft=v2 or =v2nl-line, or --experimental-tpot=v2)",
				whatif.QueueRankMixture, whatif.QueueRankMixtureNLLine, whatif.TPOTRenewalLognormal)
		}
	}
	q.lead = DayLeads{Prefill: leadOf(q.lead.Prefill, e.doc.Fleet.Prefill), Decode: leadOf(q.lead.Decode, &e.doc.Fleet.Decode)}
	if q.sc, q.noTTFT, err = dayScenarioOf(&e.doc, e.id, req); err != nil {
		return nil, err
	}
	if q.k, err = q.sc.knobs(); err != nil {
		return nil, err
	}
	if q.noTTFT {
		// The stand-in target priced nothing: no TTFT is asked.
		q.sc.TTFT.Target = 0
	}
	q.k.TTFTAnchor = e.ttftAnchor(q.k.TTFTPercentile, q.sc.TTFT.Target, q.k.Headroom)
	first, last := e.series[0].At, e.series[len(e.series)-1].At
	if n := int(last.Sub(first)/q.step) + 2; n > maxDayPlanBuckets {
		return nil, InputErrorf("step %s cuts the window into %d buckets, over the %d a day plan sizes: lengthen the step", q.step, n, maxDayPlanBuckets)
	}
	return q, nil
}

// dayBucket is one bucket's cycles.
type dayBucket struct {
	start   time.Time
	samples []SeriesSample
}

// bucketize cuts series into buckets of step, aligned to step in UTC (a
// step that divides a day starts a bucket at midnight UTC), from the first
// cycle's bucket to the last's: a bucket no cycle fell in is kept, empty. A
// clock change is no change in UTC: a day across one has the buckets of 24
// hours.
func bucketize(series []SeriesSample, step time.Duration) []dayBucket {
	if len(series) == 0 {
		return nil
	}
	sorted := slices.Clone(series)
	slices.SortStableFunc(sorted, func(a, b SeriesSample) int { return a.At.Compare(b.At) })
	first := sorted[0].At.UTC().Truncate(step)
	last := sorted[len(sorted)-1].At.UTC().Truncate(step)
	out := make([]dayBucket, int(last.Sub(first)/step)+1)
	for i := range out {
		out[i].start = first.Add(time.Duration(i) * step)
	}
	for _, x := range sorted {
		i := int(x.At.UTC().Truncate(step).Sub(first) / step)
		out[i].samples = append(out[i].samples, x)
	}
	return out
}

// latestComplete is the index of buckets' latest complete bucket, the one
// the panel reads its figures of now from (panelLastComplete): the latest
// that served traffic with at least 0.8 of the median cycles of the buckets
// that did, so a newest bucket only partly read is not it; else the latest
// that holds a cycle, else the last.
func latestComplete(buckets []dayBucket) int {
	var n []int
	last := len(buckets) - 1
	for i, b := range buckets {
		if len(b.samples) > 0 && rateOf(b.samples).Mean > 0 {
			n = append(n, len(b.samples))
		}
		if len(b.samples) > 0 {
			last = i
		}
	}
	if len(n) == 0 {
		return last
	}
	slices.Sort(n)
	med := float64(n[len(n)/2])
	for i := len(buckets) - 1; i >= 0; i-- {
		if b := buckets[i]; len(b.samples) > 0 && rateOf(b.samples).Mean > 0 && float64(len(b.samples)) >= 0.8*med {
			return i
		}
	}
	return last
}

// sampleStep is the series' cycle: the median gap between cycles, the step
// when there is one cycle.
func sampleStep(series []SeriesSample, step time.Duration) time.Duration {
	var gaps []time.Duration
	for i := 1; i < len(series); i++ {
		if d := series[i].At.Sub(series[i-1].At); d > 0 {
			gaps = append(gaps, d)
		}
	}
	if len(gaps) == 0 {
		return step
	}
	slices.Sort(gaps)
	return gaps[len(gaps)/2]
}

// rateOf is the rate over samples: the mean, the nearest-rank p95 and the
// most.
func rateOf(samples []SeriesSample) DayRate {
	r := make([]float64, len(samples))
	var sum float64
	for i, x := range samples {
		r[i] = x.Rate
		sum += x.Rate
	}
	slices.Sort(r)
	rank := int(math.Ceil(0.95*float64(len(r)))) - 1
	return DayRate{Mean: sum / float64(len(r)), P95: r[max(rank, 0)], Max: r[len(r)-1]}
}

// medianInt is the median of xs, the upper one of an even count.
func medianInt(xs []int) int {
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[len(s)/2]
}

// actualOf is the median serving pods of each role over samples.
func actualOf(samples []SeriesSample) FleetCounts {
	p, d := make([]int, len(samples)), make([]int, len(samples))
	for i, x := range samples {
		p[i], d[i] = x.Prefill, x.Decode
	}
	return FleetCounts{Prefill: medianInt(p), Decode: medianInt(d)}
}

// hourActual is each role's median of buckets' Actual; nil when none had
// one.
func hourActual(buckets []*DayBucket) *FleetCounts {
	if len(buckets) == 0 {
		return nil
	}
	p, d := make([]int, len(buckets)), make([]int, len(buckets))
	for i, b := range buckets {
		p[i], d[i] = b.Actual.Prefill, b.Actual.Decode
	}
	return &FleetCounts{Prefill: medianInt(p), Decode: medianInt(d)}
}

// hourNotServing is, for each role, the replicas asked for and not serving
// in a bucket that had the hour's Actual of the role serving (had, a bucket's
// count, as the median is), the most of those at a tie; nil when none.
func hourNotServing(had *FleetCounts, buckets []*DayBucket) *FleetCounts {
	if had == nil {
		return nil
	}
	var out FleetCounts
	for _, b := range buckets {
		if b.NotServing == nil || b.Actual == nil {
			continue
		}
		if b.Actual.Prefill == had.Prefill {
			out.Prefill = max(out.Prefill, b.NotServing.Prefill)
		}
		if b.Actual.Decode == had.Decode {
			out.Decode = max(out.Decode, b.NotServing.Decode)
		}
	}
	if out == (FleetCounts{}) {
		return nil
	}
	return &out
}

// countFunc is how many of xs f holds for.
func countFunc[T any](xs []T, f func(T) bool) int {
	n := 0
	for _, x := range xs {
		if f(x) {
			n++
		}
	}
	return n
}

// notServingOf is each role's replicas asked for and not serving over
// samples, beside actualOf's median serving: the median of serving plus
// not serving, less the median serving, floored at 0. Two medians taken
// apart could pair the serving of some cycles with the not serving of
// others, a fleet no cycle had.
func notServingOf(samples []SeriesSample) FleetCounts {
	p, d := make([]int, len(samples)), make([]int, len(samples))
	for i, x := range samples {
		p[i], d[i] = x.Prefill+x.PrefillNotServing, x.Decode+x.DecodeNotServing
	}
	had := actualOf(samples)
	return FleetCounts{Prefill: max(medianInt(p)-had.Prefill, 0), Decode: max(medianInt(d)-had.Decode, 0)}
}

// shapeKnob is x rounded onto the shape grid, a whole token.
func shapeKnob(x float64) float64 {
	g := math.Log(shapeGrid)
	return math.Round(math.Exp(math.Round(math.Log(x)/g) * g))
}

// readShape is k at lengths read from the source's own cycles, each on the
// shape grid (shapeKnob): the prompt is the source's, not stated, so on a
// P/D fleet the prefill pods' computed-token hit nets it
// (Knobs.PromptTokensRead).
func readShape(k Knobs, prompt, output float64) Knobs {
	k.PromptTokens, k.OutputTokens, k.PromptTokensRead = shapeKnob(prompt), shapeKnob(output), true
	return k
}

// withComputed is k with the prompt the prefill pods computed a request
// over samples (bucketComputed), held at k's prompt and on the shape grid, as
// a backtest's step prices it (Knobs.PrefillComputedTokens): the bucket's
// own, not the source's: the prefill pods are priced at it, as a step's
// are. k is returned as it
// is where no prompt was read or no sample read a computed prompt.
func withComputed(k Knobs, samples []SeriesSample) Knobs {
	if c, ok := bucketComputed(samples); ok && k.PromptTokens > 0 {
		k.PrefillComputedTokens = min(shapeKnob(c), k.PromptTokens)
	}
	return k
}

// bucketComputed is the prompt the prefill pods computed a request over
// samples, their computed prompt tokens over their requests, as a backtest's
// step reads it; false where none read a request.
func bucketComputed(samples []SeriesSample) (float64, bool) {
	var computed, requests float64
	for _, x := range samples {
		if x.PromptRequestRate > 0 && whatif.Finite(x.PromptComputedRate) && x.PromptComputedRate >= 0 {
			computed += x.PromptComputedRate
			requests += x.PromptRequestRate
		}
	}
	if !(requests > 0) {
		return 0, false
	}
	return computed / requests, true
}

// bucketShape is the lengths samples read, weighted by rate (equally where
// none carried one), and whether any read one.
func bucketShape(samples []SeriesSample) (prompt, output, hit float64, ok bool) {
	var w float64
	for _, x := range samples {
		if !x.HasShape {
			continue
		}
		wx := x.Rate
		if !(wx > 0) {
			wx = 1e-9
		}
		w += wx
		prompt += wx * x.PromptTokens
		output += wx * x.OutputTokens
		hit += wx * x.PrefixHitRate
	}
	if w == 0 {
		return 0, 0, 0, false
	}
	return prompt / w, output / w, hit / w, true
}

// sizedRate is the statistic a bucket of n cycles is sized for, and its
// rate: the one asked, but the mean in place of a p95 of fewer than
// MinPercentileCycles cycles (a nearest-rank p95 of so few is the highest
// cycle). The mean is the less conservative of the two: the bucket is
// flagged FewCyclesForP95.
func (q *dayQuestion) sizedRate(r *DayRate, samples []SeriesSample) (string, float64) {
	n := len(samples)
	switch {
	case q.sizeFor == SizeForP95 && n >= MinPercentileCycles:
		return SizeForP95, r.P95
	case q.sizeFor == SizeForP95Modulation && n >= MinPercentileCycles:
		rates := make([]float64, n)
		for i, x := range samples {
			rates[i] = x.Rate
		}
		// The bucket's readings overlap where they are closer than the
		// rate's window: only the share of the noise they hold comes out.
		m := ModulationP95Every(rates, r.Mean, r.P95, sampleStep(samples, 0).Seconds())
		r.P95Modulation = &m
		return SizeForP95Modulation, m
	case q.sizeFor == SizeForMax:
		return SizeForMax, r.Max
	}
	return SizeForMean, r.Mean
}

// The terms a DayRefusal names.
const (
	termTTFT       = "ttft"
	termTPOT       = "tpot"
	termDecodeKnee = "decodeKnee"
	// termFleet is a fleet's limit refused at more replicas than one, which
	// the probe at one replica a role did not see.
	termFleet = "fleet"
	// termWindow is the busiest bucket, refused beside a gap in the window
	// (refuseGapAtPeak).
	termWindow = "window"
	// termBudget is a bucket whose pricing ran past its share of the plan
	// budget (budgetSpent).
	termBudget = "budget"
)

// errBucketBudget is the cause a bucket's share of the plan budget ends
// with (budgetShare).
var errBucketBudget = errors.New("the bucket's share of the plan budget ran out")

// budgetShare is ctx with its share of the time ctx has left, ending with
// errBucketBudget: a bucket that runs past it is flagged and the plan goes
// on to the next (budgetSpent), so that one costly bucket does not cost the
// plan every other. left is the parts still to price, the last of them the
// hours' confirmation, which runs alone after the buckets; the buckets are
// priced atOnce at a time (priceDayWorks), so the time left is split evenly
// among the rounds they take, not among the buckets. Split among the
// buckets, the first of a recorded P/D hour's 16 got 17 s of a 5-minute
// budget, ran 17.0 s and was refused, in a plan that answered in 69 s. A
// share a part leaves unused falls to the parts after it. ctx with no
// deadline (the CLI's day plan) is not shared.
func budgetShare(ctx context.Context, left, atOnce int) (context.Context, context.CancelFunc) {
	d, ok := ctx.Deadline()
	if !ok || left < 1 {
		return ctx, func() {}
	}
	atOnce = max(atOnce, 1)
	// The confirmation's round, and the buckets' rounds before it.
	rounds := 1 + (left-1+atOnce-1)/atOnce
	// A twentieth is kept back, so that the plan's own budget never ends
	// first.
	return context.WithTimeoutCause(ctx, time.Until(d)*19/20/time.Duration(rounds), errBucketBudget)
}

// shareSpent reports whether err is share's own end: its share of the
// budget ran out while ctx, the plan's, had not.
func shareSpent(err error, share, ctx context.Context) bool {
	return err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) && context.Cause(share) == errBucketBudget
}

// budgetSpent flags db, whose pricing ran past its share of the plan budget,
// and refuses it once in refused: a bucket whose need was found keeps it
// and has no verdict; one whose need was not is refused.
func budgetSpent(db *DayBucket, refused *[]DayRefusal) {
	db.Flags = appendNew(db.Flags, FlagBucketBudgetExceeded)
	if db.Needed != nil {
		db.Verdict = ""
	} else {
		db.Status, db.Verdict, db.Limit, db.HadLimit, db.Unmet, db.UnmetRole = BucketRefused, DayVerdictRefused, nil, nil, nil, ""
	}
	addRefusal(refused, DayRefusal{Role: roleFleet, Term: termBudget, Reason: ReasonPlanBudgetExceeded,
		Detail: "Pricing these buckets ran past their share of the server's plan budget, so they were stopped and the rest were answered.",
		Hint: "Ask again with a longer bucket step or a shorter window, or start the server with a larger --plan-budget; " +
			"docs/guides/capacity-planner/troubleshooting.md lists every reason.",
		Effect: "These buckets are not sized (or, where the need was found first, have no verdict); every other bucket is."})
}

// addRefusal adds r to refused, once per role, term and reason.
func addRefusal(refused *[]DayRefusal, r DayRefusal) {
	for _, x := range *refused {
		if x.Role == r.Role && x.Term == r.Term && x.Reason == r.Reason {
			return
		}
	}
	*refused = append(*refused, r)
}

// dayGroup is one shape's sizing: the sizer of the terms that price, and
// whether decode is sized alone (prefill refused) or nothing is (decode's
// knee refused too).
type dayGroup struct {
	z *sizer
	// decodeOnly sizes decode alone, on decodeLimit; refused sizes nothing
	// the models price, and refusedFor is the reason its buckets are
	// answered for (answerRefusedBucket).
	decodeOnly, refused bool
	refusedFor          string
	// flags are the day plan's own flags every bucket of the group carries.
	flags []string
	// limits is decode's own limit by replica count, priced once.
	limits map[int]whatif.Result
	// noTTFTHow is how decode alone is sized with no TTFT target, in words;
	// "" with one.
	noTTFTHow string
	// agg is an aggregated bucket's sizing (dayplan_agg.go), whose z is
	// nil; nil on a P/D fleet.
	agg *aggGroup
}

// isRefusal reports whether r is a refusal.
func isRefusal(r whatif.Result) bool {
	_, ok := r.(whatif.Unanswerable)
	return ok
}

// dayRefusalOf is r's refusal as a DayRefusal of role and term, with the hint
// and the effect.
func dayRefusalOf(role, term string, r whatif.Result, effect string) DayRefusal {
	u, _ := r.(whatif.Unanswerable)
	hint := refusalHint(term, u.Reason)
	if u.Reason == whatif.NoPrefillCapacity && slices.Contains(u.Flags, whatif.VPLowerBound) {
		hint = NoPrefillCapacityLowerBoundHint
	}
	return DayRefusal{Role: role, Term: term, Reason: string(u.Reason), Detail: u.Detail, Hint: hint, Effect: effect}
}

// The words a NoPrefillCapacity refusal is said in, the same on the page and
// in the CLI: NoPrefillCapacityLowerBoundHint where the source learned V_P
// only as a lower bound (the prefill pods never queued, flag VPLowerBound),
// noPrefillCapacityHint where it learned none.
const (
	NoPrefillCapacityLowerBoundHint = "Prefill capacity unknown: the prefill pods never queued, so a prefill pod computes at least the V_P " +
		"in the detail (a lower bound), and its limit was not observed. Assume a prefill speed per pod to price it " +
		"(--assume-vp, or on the page Assume a term, V_P), or load a busier window."
	noPrefillCapacityHint = "Prefill capacity unknown: the source learned no prefill speed per pod V_P (it saw no prefill pod busy enough). " +
		"Assume one (--assume-vp, or on the page Assume a term, V_P), or load a busier window."
)

// refusalHint is what to do about a refusal, in words.
func refusalHint(term string, reason whatif.Reason) string {
	switch {
	case reason == whatif.NoPrefillCapacity:
		return noPrefillCapacityHint
	case reason == whatif.NoFixedLatency:
		return "The source learned no fixed prefill latency a (too few low-load minutes). Assume one: --assume-a, or on the page Assume a term, a."
	case reason == whatif.TargetNearFloor && term == termTTFT:
		return "The TTFT target is at the prefill TTFT floor for this prompt, inside the floor's band over V_P and f: no replica count is shown " +
			"to meet it, and more pods barely move the rate that does. Prefill is sized at the target in the detail instead; raise the TTFT target to it."
	case reason == whatif.TargetBelowFloor && term == termTTFT:
		return "The TTFT target is under the TTFT at zero load: no replica count meets it. Raise the TTFT target above the floor in the detail."
	case reason == whatif.TargetBelowFloor:
		return "The TPOT target is under decode's TPOT at zero load: no replica count meets it. Raise the TPOT target."
	case (term == termTPOT || term == termDecodeKnee) && reason == whatif.PinnedDefaultB:
		// The line prices decode's knee too: asking no TPOT does not help.
		return "The decode ITL line rests on the 6 ms default intercept B (PinnedDefaultB), so neither TPOT nor the decode knee is priced: " +
			"unless the detail says no stated B can price it, state B, flagged as assumed, as the detail says: --assume-itl-b floor " +
			"where the detail names the B the floor gives, else a duration at most the floor it names (in the API assume.itlBFromFloor or assume.itlB)."
	case (term == termTPOT || term == termDecodeKnee) && reason == whatif.NoLine:
		// The line prices decode's knee too: asking no TPOT does not help.
		return "The source fitted no decode ITL line it can price (" + string(reason) + "), so neither TPOT nor the decode knee is priced: " +
			"record a window with decode under varied load (docs/guides/record-for-capacity-planner)."
	case term == termDecodeKnee:
		// Whatever the reason, asking no TPOT does not price the knee.
		return "Decode's knee is not priced (" + string(reason) + "): supply the decode input the detail names, or record a window that " +
			"carries it (docs/guides/record-for-capacity-planner); docs/guides/capacity-planner/troubleshooting.md lists every reason."
	case term == termTPOT:
		return "The source fitted no decode ITL line it can price (" + string(reason) + "): record a window with decode under varied load, or ask no TPOT target (--tpot none)."
	}
	return "See the detail; docs/guides/capacity-planner/troubleshooting.md lists every reason."
}

// group probes k's fleet once, at one replica a role, and builds its
// sizing: a TPOT term that refuses is dropped, unless it refuses the target
// as at its floor at that count (atFloor), a TTFT term that refuses
// leaves decode sized alone, and a decode knee that refuses sizes nothing,
// since then no rule bounds decode. Each refusal is added to refused once.
func (q *dayQuestion) group(ctx context.Context, k Knobs, models *experimentalModels, refused *[]DayRefusal) (*dayGroup, error) {
	add := func(r DayRefusal) { addRefusal(refused, r) }
	sc := q.sc
	g := &dayGroup{limits: map[int]whatif.Result{}}
	// The sizer prices with the experimental models the plan was asked to
	// (q.models, or those at a bucket's own shape), as a size on the same
	// inputs does; nil is the planner's own, as decode's own limits are
	// then too (decodeLimit).
	newSizer := func() *sizer {
		return &sizer{e: q.e, sc: sc, k: k, bound: q.bound, models: models, seen: map[FleetCounts]sizeEval{}, plain: map[FleetCounts]sizeEval{}}
	}
	g.z = newSizer()
	if q.noTTFT {
		return q.decodeGroup(ctx, g, refused)
	}
	one := FleetCounts{Prefill: 1, Decode: 1}
	v, err := g.z.at(ctx, one)
	if err != nil {
		return nil, err
	}
	if near, ok := ttftNearFloor(v.prefill); ok {
		// The TTFT target is at the prefill TTFT floor for this prompt,
		// inside the floor's band: no count is shown to meet it, and the
		// rate that does barely grows with pods. Prefill is sized at the
		// least target clear of that band, and the plan says so; the
		// search never runs to the bound for a target no count reaches.
		at := sc
		at.TTFT.Target = near.Achievable
		asked := sc.TTFT
		sc = at
		g.z = newSizer()
		if v, err = g.z.at(ctx, one); err != nil {
			return nil, err
		}
		g.flags = append(g.flags, FlagTTFTAtFloor)
		r := dayRefusalOf(rolePrefill, termTTFT, near, fmt.Sprintf("Prefill is sized at a TTFT %s of %.4g s, the least target clear of the floor's band, "+
			"in place of %.4g s.", asked.Statistic, near.Achievable, asked.Target))
		add(r)
	}
	if sc.TPOT != nil && isRefusal(v.decode) && !atFloor(v.decode) {
		tpot := v.decode
		g.flags = append(g.flags, FlagTPOTNotPriced)
		sc.TPOT = nil
		g.z = newSizer()
		if v, err = g.z.at(ctx, one); err != nil {
			return nil, err
		}
		effect := "TPOT is not priced: decode is sized on the fleet limit, TTFT and its knee times headroom."
		if isRefusal(v.decode) {
			effect = "TPOT is not priced, and the decode knee is not priced either: decode is not sized."
		}
		add(dayRefusalOf(roleDecode, termTPOT, tpot, effect))
	}
	if !isRefusal(v.prefill) {
		if isRefusal(v.decode) && !atFloor(v.decode) {
			// With no TPOT, the sizer sets decode's limit only to the
			// decode knee's refusal: no rule bounds decode then, and a count
			// sized on prefill's limit alone would be unbounded. Nothing is
			// sized, as at-replicas refuses the fleet.
			add(dayRefusalOf(roleDecode, termDecodeKnee, v.decode, nothingBoundsEffect))
			g.refused, g.refusedFor = true, reasonOf(v.decode)
		}
		return g, nil
	}
	how := howKnee
	if sc.TPOT != nil {
		how = "its TPOT target and its knee times headroom"
	}
	add(dayRefusalOf(rolePrefill, termTTFT, v.prefill, "Prefill is not sized: decode is sized alone, on "+how+"."))
	g.decodeOnly = true
	g.flags = append(g.flags, FlagPrefillNotPriced)
	lim, err := q.decodeLimit(ctx, g, 1)
	if err != nil {
		return nil, err
	}
	if isRefusal(lim) && !atFloor(lim) {
		add(dayRefusalOf(roleDecode, termDecodeKnee, lim, nothingBoundsEffect))
		g.refused, g.refusedFor = true, reasonOf(lim)
	}
	return g, nil
}

// ttftNearFloor is r's refusal where it refuses a TTFT target as at the
// prefill TTFT floor, inside the floor's band (whatif.TargetNearFloor),
// with the least target clear of it (Unanswerable.Achievable); ok is false
// otherwise.
func ttftNearFloor(r whatif.Result) (whatif.Unanswerable, bool) {
	u, ok := r.(whatif.Unanswerable)
	return u, ok && u.Reason == whatif.TargetNearFloor && u.Achievable > 0
}

// atFloor reports whether r refuses a TPOT target as at or under decode's
// floor at the count priced (TargetNearFloor, TargetBelowFloor): a target
// the line prices that this count cannot meet, not one it cannot price.
// More decode replicas hold fewer sequences each, under a lower floor, so a
// larger count may meet it: the target stays, and the search goes on to the
// counts that meet it, or answers none does. Dropping it sized decode on
// its knee alone, under the count that met the target.
func atFloor(r whatif.Result) bool {
	u, ok := r.(whatif.Unanswerable)
	return ok && (u.Reason == whatif.TargetNearFloor || u.Reason == whatif.TargetBelowFloor)
}

// howKnee is decode sized alone on its knee, in words.
const howKnee = "its knee times headroom"

// decodeGroup is g with no TTFT target: prefill is not sized, and decode is
// sized alone on its own limit, as at-replicas judges decode alone with no
// TTFT target. That is no refusal (the plan says so in a note): nothing
// asked was refused. A TPOT target decode's line cannot price is dropped for
// the knee times headroom, and refused; a knee that refuses too sizes
// nothing. A target at its floor at one replica (atFloor) is priced, not
// dropped: more replicas may meet it.
func (q *dayQuestion) decodeGroup(ctx context.Context, g *dayGroup, refused *[]DayRefusal) (*dayGroup, error) {
	add := func(r DayRefusal) { addRefusal(refused, r) }
	how := howKnee
	if g.z.sc.TPOT != nil {
		how = "its TPOT target and its knee times headroom"
	}
	g.decodeOnly = true
	g.flags = append(g.flags, FlagPrefillNotPriced)
	lim, err := q.decodeLimit(ctx, g, 1)
	if err != nil {
		return nil, err
	}
	tpotRefused := false
	if g.z.sc.TPOT != nil && isRefusal(lim) && !atFloor(lim) {
		// The TPOT's own refusal drops it; decode's knee refused as the
		// fleet's limit holds it (heldDecodeLimit) is the knee's, refused
		// below with or without a TPOT.
		fl, err := q.decodeFleet(ctx, g, 1)
		if err != nil {
			return nil, err
		}
		tpotRefused = isRefusal(ownDecodeLimit(fl, g.z.sc, g.z.sc.Headroom))
	}
	if tpotRefused {
		tpot := lim
		g.flags = append(g.flags, FlagTPOTNotPriced)
		g.z.sc.TPOT = nil
		g.limits = map[int]whatif.Result{}
		if lim, err = q.decodeLimit(ctx, g, 1); err != nil {
			return nil, err
		}
		how = howKnee
		effect := "TPOT is not priced: decode is sized on its knee times headroom."
		if isRefusal(lim) {
			effect = "TPOT is not priced, and the decode knee is not priced either: decode is not sized."
		}
		add(dayRefusalOf(roleDecode, termTPOT, tpot, effect))
	}
	g.noTTFTHow = how
	if isRefusal(lim) && !atFloor(lim) {
		add(dayRefusalOf(roleDecode, termDecodeKnee, lim, nothingBoundsEffect))
		g.refused, g.refusedFor = true, reasonOf(lim)
	}
	return g, nil
}

// decodeLimit is decode's own limit at d replicas (ownDecodeLimit) held
// under decode's knee as the fleet's limit holds it (heldDecodeLimit).
// Priced once per count.
func (q *dayQuestion) decodeLimit(ctx context.Context, g *dayGroup, d int) (whatif.Result, error) {
	if r, ok := g.limits[d]; ok {
		return r, nil
	}
	fl, err := q.decodeFleet(ctx, g, d)
	if err != nil {
		return nil, err
	}
	r := heldDecodeLimit(fl, ownDecodeLimit(fl, g.z.sc, g.z.sc.Headroom), g.z.sc.TPOT != nil, g.z.sc.Headroom)
	g.limits[d] = r
	return r, nil
}

// decodeFleet is g's fleet at d decode replicas and one prefill replica.
func (q *dayQuestion) decodeFleet(ctx context.Context, g *dayGroup, d int) (Fleet, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	k := g.z.k
	k.Prefill, k.Decode = 1, d
	fl, err := q.e.pricer.Fleet(k)
	if err != nil {
		return nil, err
	}
	return g.z.models.fleet(fl, k), nil
}

// ownDecodeLimit is decode's rate on fl at headroom before decode's knee
// holds it: with a TPOT target, the TPOT rate under the operating-point cap
// (the size's decode limit); with none, decode's knee, read for its refusal
// alone (heldDecodeLimit).
func ownDecodeLimit(fl Fleet, sc Scenario, headroom float64) whatif.Result {
	if sc.TPOT != nil {
		d, _, _ := fl.PlainLimits(sc.TTFT.Target, sc.TPOT.Target, headroom)
		return d
	}
	return fl.DecodeKnee()
}

// heldDecodeLimit is decode's limit on fl at headroom as the capacity
// planner's fleet limit holds decode (fleetRate) and the plan's cap reads
// it (curveSet.capKnee): own, decode's rate (ownDecodeLimit), where it is
// refused; else the refusal of decode's knee as the fleet's limit holds it
// (Fleet.DecodeHold) where that reading holds no fleet under a rate above
// 0 (holdRefusal); else headroom times the reading's edge, the knee's safe
// edge or the answer's standing in for its refusal, never its point. With
// a TPOT target that edge caps own's rate, carrying the hold's flags where
// it binds or stands in for a refused knee; with none it is the limit,
// read off the answer it holds by.
func heldDecodeLimit(fl Fleet, own whatif.Result, tpotAsked bool, headroom float64) whatif.Result {
	if u, ok := own.(whatif.Unanswerable); ok {
		return u
	}
	h := fl.DecodeHold()
	if !h.HoldsRate() {
		return holdRefusal(h)
	}
	held := headroom * h.Edge
	a, ok := own.(whatif.Answer)
	if !tpotAsked || !ok {
		a = *h.Answer
		a.Flags = slices.Clone(a.Flags)
		a.Value = held
		return a
	}
	binds := held < a.Value
	if binds {
		a.Value = held
	}
	if binds || h.How == whatif.KneeHeldAsRefused {
		a.Flags = slices.Clone(a.Flags)
		for _, f := range h.Answer.Flags {
			if !slices.Contains(a.Flags, f) {
				a.Flags = append(a.Flags, f)
			}
		}
	}
	return a
}

// tpotFloorRefusal is the refusal a bucket's sizing ended on where decode's
// TPOT target is under the TPOT its replicas reach at any count
// (whatif.TargetBelowFloor; under the measured floor by more than the
// line's own error, whatif.TPOTFloorUnreachable), refused or answered at
// the bound; nil for any other sizing. Adding replicas does not reach
// such a target, so the bucket is unmet, not sized at the bound. A target
// within the line's own error over the floor (whatif.TargetNearFloor) is
// one no count is shown to meet either: answered at the bound it read as
// the bound's need (9q review m2), so it is unmet too.
func tpotFloorRefusal(res *SizeResponse) *Refusal {
	u := res.Unmet
	if u == nil && res.Answer != nil {
		u = res.Answer.Short
	}
	if u == nil || u.Role != roleDecode ||
		(u.Refused.Reason != string(whatif.TargetBelowFloor) && u.Refused.Reason != string(whatif.TargetNearFloor)) {
		return nil
	}
	r := u.Refused
	return &r
}

// floorUnmet's answers: a bucket unmet under the TPOT floor, unmet because
// the histogram cannot resolve its percentile target from that floor, or
// neither.
const (
	floorNone = iota
	floorUnreachable
	floorUnresolved
)

// floorUnmet is why b is unmet where it is the TPOT floor's: decode
// refused TargetBelowFloor, unresolved where the refusal carries
// whatif.TPOTPercentileUnresolvedFlag, or refused near the floor
// (whatif.TargetNearFloor: the rate that meets it cannot be read). floorNone
// for any other bucket.
func floorUnmet(b *DayBucket) int {
	if b.Status != BucketUnmet || b.UnmetRole != roleDecode || b.Unmet == nil {
		return floorNone
	}
	if b.Unmet.Reason == string(whatif.TargetNearFloor) {
		return floorUnresolved
	}
	if b.Unmet.Reason != string(whatif.TargetBelowFloor) {
		return floorNone
	}
	if slices.Contains(b.Unmet.Flags, string(whatif.TPOTPercentileUnresolvedFlag)) {
		return floorUnresolved
	}
	return floorUnreachable
}

// sizeBucket sizes db for rate on g, then judges the fleet it had: priced
// whole, at the same rate, targets and headroom (hadVerdict).
func (q *dayQuestion) sizeBucket(ctx context.Context, g *dayGroup, db *DayBucket, rate float64, refused *[]DayRefusal) error {
	if g.agg != nil {
		return q.sizeAggBucket(ctx, g, db, rate)
	}
	db.Flags = appendNew(db.Flags, g.flags...)
	switch {
	case g.refused:
		q.answerRefusedBucket(db, g.refusedFor, !g.decodeOnly)
		return nil
	case g.decodeOnly:
		d, ok, err := smallest(1, q.bound.Decode, func(d int) (bool, error) {
			r, err := q.decodeLimit(ctx, g, d)
			return err == nil && resultReaches(r, rate, false), err
		})
		if err != nil {
			return err
		}
		if !ok && alwaysAnswers(q.e.pricer) {
			// No count within the bound: the largest searched, flagged.
			d, ok = q.bound.Decode, true
			db.Flags = appendNew(db.Flags, FlagSLOUnmetAtMax)
			if _, err := q.decodeLimit(ctx, g, d); err != nil {
				return err
			}
		}
		if !ok {
			r, err := q.decodeLimit(ctx, g, q.bound.Decode)
			if err != nil {
				return err
			}
			x, _ := valueOf(r)
			db.Status, db.UnmetRole, db.Verdict, db.Scope = BucketUnmet, roleDecode, DayVerdictUnder, ScopeDecodeOnly
			db.Unmet = &Refusal{Reason: ReasonReplicaBound, Detail: fmt.Sprintf("At %d decode replicas, the bound, decode's limit is %.4g r/s, short of %.4g r/s",
				q.bound.Decode, x, rate)}
			if fig := figureOf(r, unitRate, false); fig.Refused != nil {
				// Refused at the bound too (a TPOT target at its floor
				// there): the refusal says why, not a rate of 0.
				db.Unmet = fig.Refused
			}
			return nil
		}
		lim := figureOf(g.limits[d], unitRate, false)
		if m := g.z.models; m != nil {
			// A decode limit the TPOT model set past the highest load served
			// says so, as a fleet's limit does (sizeBucket below).
			k := g.z.k
			k.Prefill, k.Decode = 1, d
			lim = m.tpot.mark(k, 0, lim)
		}
		db.Status, db.Needed, db.Limit = BucketSized, &DayNeeded{Decode: d, AtLeast: true}, &lim
		db.Flags = appendNew(db.Flags, lim.Flags...)
		q.markTPOTFloor(db, g.limits[d], g.z.sc.TPOT != nil)
		return q.hadVerdict(ctx, g, db, rate)
	}
	z := g.z
	z.rate = rate
	res, err := z.search(ctx)
	if err != nil {
		return err
	}
	if r := tpotFloorRefusal(res); r != nil {
		// No count reaches the target: none is published, not the bound
		// as a need. Answered at the bound, a target 0.05 ms under the
		// measured floor's edge read as 32 prefill and 32 decode.
		db.Status, db.Unmet, db.UnmetRole, db.Verdict = BucketUnmet, r, roleDecode, DayVerdictUnder
		return nil
	}
	if u := res.Unmet; u != nil {
		if u.Refused.Reason != ReasonReplicaBound {
			// A refusal the probe at one replica a role did not see: it
			// holds at more replicas, whatever the rate. It is the
			// source's, not the bucket's.
			hint := refusalHint(termFleet, whatif.Reason(u.Refused.Reason))
			if u.Refused.Reason == string(whatif.NoPrefillCapacity) && slices.Contains(u.Refused.Flags, string(whatif.VPLowerBound)) {
				hint = NoPrefillCapacityLowerBoundHint
			}
			addRefusal(refused, DayRefusal{Role: u.Role, Term: termFleet, Reason: u.Refused.Reason, Detail: u.Refused.Detail,
				Hint:   hint,
				Effect: "These buckets are answered at the largest count searched, flagged: the source refuses the fleet's limit at more replicas than one."})
			db.Flags = appendNew(db.Flags, FlagFleetRefused)
			q.answerRefusedBucket(db, u.Refused.Reason, !g.decodeOnly)
			return nil
		}
		db.Status, db.Unmet, db.UnmetRole, db.Verdict = BucketUnmet, &u.Refused, u.Role, DayVerdictUnder
		db.Flags = appendNew(db.Flags, u.AtBound.Limit.Flags...)
		return nil
	}
	n := res.Answer.Fleet
	p := n.Prefill
	db.Flags = appendNew(db.Flags, res.Answer.Flags...)
	lim := figureOf(z.seen[n].fleet, unitRate, false)
	// A limit an experimental model set past the highest load served says
	// so, as a size's step does.
	lim.Extrapolated = z.seen[n].extrapolated
	db.Status, db.Needed, db.Limit = BucketSized, &DayNeeded{Prefill: &p, Decode: n.Decode}, &lim
	db.Flags = appendNew(db.Flags, lim.Flags...)
	q.markTPOTFloor(db, z.seen[n].decode, z.sc.TPOT != nil)
	return q.hadVerdict(ctx, g, db, rate)
}

// hadVerdict judges the fleet a bucket had, as one fleet, at the bucket's
// rate: under when its limit does not reach the rate; over when it does and
// a fleet of one replica fewer of either role does too (as at-replicas
// judges over); else match. The cheapest fleet found (Needed) is one fleet
// that serves the rate: another mix may serve it as well,
// and the fleet it had is judged on its own mix, never role by role against
// Needed. With prefill not priced, decode is judged alone (Scope
// ScopeDecodeOnly). A whole fleet's over is withheld where the router
// measured the bucket's TTFT over its target: a fleet that missed it has
// nothing to spare. A decode-only over stands: it says decode has a replica
// to spare, never that the fleet does, and prefill sets the TTFT.
func (q *dayQuestion) hadVerdict(ctx context.Context, g *dayGroup, db *DayBucket, rate float64) error {
	a := *db.Actual
	if g.decodeOnly {
		db.Scope = ScopeDecodeOnly
	}
	serves := func(n FleetCounts) (bool, whatif.Result, error) {
		if n.Decode < 1 || (!g.decodeOnly && n.Prefill < 1) {
			return false, nil, nil
		}
		if g.decodeOnly {
			r, err := q.decodeLimit(ctx, g, n.Decode)
			return err == nil && resultReaches(r, rate, false), r, err
		}
		v, err := g.z.at(ctx, n)
		if err != nil {
			return false, nil, err
		}
		g.z.rate = rate
		return g.z.meets(v), v.fleet, nil
	}
	ok, r, err := serves(a)
	if err != nil {
		return err
	}
	if r != nil {
		f := figureOf(r, unitRate, false)
		db.HadLimit = &f
	}
	if !ok {
		db.Verdict = DayVerdictUnder
		return nil
	}
	fewer := []FleetCounts{{Prefill: a.Prefill, Decode: a.Decode - 1}}
	if !g.decodeOnly {
		fewer = append(fewer, FleetCounts{Prefill: a.Prefill - 1, Decode: a.Decode})
	}
	for _, n := range fewer {
		ok, _, err := serves(n)
		if err != nil {
			return err
		}
		if ok {
			if m := db.MeasuredTTFT; !g.decodeOnly && m != nil && !q.noTTFT && *m > q.sc.TTFT.Target {
				db.Verdict = ""
				db.Flags = appendNew(db.Flags, FlagMeasuredTTFTOverTarget)
				return nil
			}
			db.Verdict = DayVerdictOver
			return nil
		}
	}
	db.Verdict = DayVerdictMatch
	return nil
}

// measuredTTFT is the TTFT the router measured over a bucket at the TTFT
// target's statistic, seconds: read off the bucket's last cycle, whose
// window covers the bucket as a backtest step's does, when it read enough
// requests for the statistic (minRequestsFor). Nil with no TTFT target, no
// router histogram, or too few requests.
func (q *dayQuestion) measuredTTFT(last time.Time, lat map[time.Time]LatencySample) *float64 {
	if q.noTTFT || !(q.sc.TTFT.Target > 0) {
		return nil
	}
	l, ok := lat[last]
	if !ok || l.Router == nil {
		return nil
	}
	stat, err := parseStatistic("ttft.statistic", q.sc.TTFT.Statistic)
	if err != nil {
		return nil
	}
	h, ok := histOf(l.Router.TTFTBuckets)
	if !ok || h.Total*measureWindowOf(l, MeasuredRouter) < minRequestsFor(stat) {
		return nil
	}
	if stat == 0 {
		if !(l.Router.TTFTCountRate > 0) {
			return nil
		}
		return ptr(l.Router.TTFTSumRate / l.Router.TTFTCountRate)
	}
	v := h.Quantile(stat)
	if !whatif.Finite(v) {
		// Past the top bucket: the statistic is at least the top bound, which
		// says it is over a target under that bound, and nothing of one above.
		if t := h.Top(); t > q.sc.TTFT.Target {
			return ptr(t)
		}
		return nil
	}
	return ptr(v)
}

// plan sizes every bucket.
func (q *dayQuestion) plan(ctx context.Context) (*DayPlanResponse, error) {
	series := q.e.series
	buckets := bucketize(series, q.step)
	cycle := sampleStep(series, q.step).Seconds()
	out := &DayPlanResponse{Step: q.step.Seconds(), SizeFor: q.sizeFor, SizeForSource: "default", MinRequests: q.minRequests,
		TPOT: q.sc.TPOT, Headroom: q.sc.Headroom, MaxReplicas: q.bound, Refused: []DayRefusal{},
		From: buckets[0].start, To: buckets[len(buckets)-1].start.Add(q.step)}
	if q.sizeFromReq {
		out.SizeForSource = "request"
	}
	// only is the one bucket a plan of the latest sizes, else -1.
	only := -1
	if q.latest {
		only = latestComplete(buckets)
		out.From, out.To = buckets[only].start, buckets[only].start.Add(q.step)
		out.Notes = append(out.Notes, "LATEST: only the window's latest complete bucket is sized; the whole window's plan, asked without latest, sizes the rest.")
	}
	if !q.noTTFT {
		t := q.sc.TTFT
		out.TTFT = &t
	}
	stated := !q.sc.Mix.Observed
	// withModels prices each bucket with the experimental models, where a
	// model prices a target the plan asks: at the bucket's own shape, where
	// the TTFT model prices inside what its fit served (dayplan_shape.go),
	// else at the window's, the one it was fitted at (WindowShape).
	byTTFT, byTPOT := q.models.pricing(q.k, !q.noTTFT, q.sc.TPOT != nil)
	withModels := !stated && (byTTFT || byTPOT)
	// req is each bucket's requests, which a bucket's shape window is
	// grown to hold.
	var req []float64
	if withModels && byTTFT {
		req = bucketRequests(buckets, cycle)
	}
	var lo, hi [2]float64
	// A group is one shape's sizing, shared by the buckets at it. A bucket
	// the models price at its own shape is grouped by that shape too
	// (model, bucketHists.key): buckets whose histograms agree on the 5% grid
	// share the first one's, as buckets of nearly one observed shape share
	// their planner's fleets; zero where the window's shape is priced. A
	// bucket held to its own measurements is grouped by them too
	// (dayAnchorKey).
	type groupKey struct {
		shape    [2]float64
		computed float64
		model    [2]float64
		anchor   dayAnchorKey
	}
	groups := map[groupKey]*dayGroup{}
	// aggGroups is each aggregated bucket's sizing, one a bucket.
	var aggGroups []*aggGroup
	// works is each bucket that reached pricing, in bucket order: read
	// first, priced next (priceDayWorks), then taken back in order.
	var works []*dayWork
	workKey := map[*dayWork]groupKey{}
	// shapes counts the buckets with the models by where their shape came
	// from: their own, or the window's for a flag.
	shapes := map[string]int{}
	// sized is each sized bucket's group and rate, by its index: what the
	// fleet that holds an hour is priced again at.
	sized := map[int]sizedBucket{}
	// kept is, where the request asked to keep the sizing, every bucket
	// that reached a group, sized or refused (DayPlanResponse.PriceAt).
	var kept map[int]sizedBucket
	if q.keep {
		kept = map[int]sizedBucket{}
	}
	gpus := FleetCounts{}
	settled := settledSeries(series)
	for _, x := range series {
		gpus.Prefill, gpus.Decode = max(gpus.Prefill, x.PrefillGPUs), max(gpus.Decode, x.DecodeGPUs)
	}
	// lat is each cycle's latency by its time, for a bucket's measured TTFT.
	lat := make(map[time.Time]LatencySample, len(q.e.latency))
	if len(q.e.latency) == len(series) {
		for i, x := range series {
			lat[x.At] = q.e.latency[i]
		}
	}
	for bi, b := range buckets {
		if only >= 0 && bi != only {
			continue
		}
		db := DayBucket{Start: b.start, Samples: len(b.samples), Shape: DayShape{Source: "window"}}
		if len(b.samples) == 0 {
			db.Status = BucketNoData
			out.Buckets = append(out.Buckets, db)
			continue
		}
		r := rateOf(b.samples)
		db.Rate = &r
		db.Requests = r.Mean * cycle * float64(len(b.samples))
		a := actualOf(b.samples)
		db.Actual = &a
		if n := notServingOf(b.samples); n != (FleetCounts{}) {
			db.NotServing = &n
		}
		if s := settledOf(settled, b.samples, a); s != nil {
			db.Settled = s
			db.Flags = append(db.Flags, FlagBelowSettled)
		}
		db.Controller = controllerOf(b.samples)
		if slices.ContainsFunc(b.samples, func(x SeriesSample) bool { return !x.RateKnown }) {
			db.Flags = append(db.Flags, FlagRateFromDecodeRows)
		}
		if slices.ContainsFunc(b.samples, func(x SeriesSample) bool { return x.OtherPods > 0 }) {
			db.Flags = append(db.Flags, FlagOtherVariantsServed)
		}
		sr := q.bucketShapeOf(buckets, bi, req, db.Requests >= q.minRequests && r.Mean > 0, stated, withModels, byTTFT)
		k, models, model := sr.k, sr.models, sr.model
		if sr.shaped {
			for i, v := range []float64{sr.prompt, sr.output} {
				if lo[i] == 0 || v < lo[i] {
					lo[i] = v
				}
				hi[i] = max(hi[i], v)
			}
		}
		if sr.counted {
			shapes[sr.modelFlag]++
		}
		db.Shape = sr.shape
		db.Flags = append(db.Flags, sr.flags...)
		if stated {
			db.Shape.Source = dayShapeStated
			if k.PromptTokens > 0 {
				db.Shape.PromptTokens = ptr(k.PromptTokens)
			}
			if k.OutputTokens > 0 {
				db.Shape.OutputTokens = ptr(k.OutputTokens)
			}
		}
		if db.Requests < q.minRequests || !(r.Mean > 0) {
			db.Status = BucketTooLittleData
			out.Buckets = append(out.Buckets, db)
			continue
		}
		stat, rate := q.sizedRate(db.Rate, b.samples)
		if (q.sizeFor == SizeForP95 || q.sizeFor == SizeForP95Modulation) && stat == SizeForMean {
			db.Flags = append(db.Flags, FlagFewCyclesForP95)
		}
		db.SizedFor, db.SizedRate = stat, ptr(rate)
		db.MeasuredTTFT = q.measuredTTFT(b.samples[len(b.samples)-1].At, lat)
		if f := ttftSourceFlag(lat[b.samples[len(b.samples)-1].At]); db.MeasuredTTFT != nil && f != "" {
			db.Flags = appendNew(db.Flags, f)
		}
		k, anchor := q.bucketHeld(k, b.samples, lat, r.Mean, db.MeasuredTTFT, models)
		if s := anchor.tpotScale; s > 0 && s != 1 {
			// Held to its measured TPOT: say so, with the scale and the
			// decode count it was solved at.
			m := q.measuredTPOT(b.samples, lat)
			db.TPOTScaled = &TPOTScaled{Scale: s, Decode: actualOf(b.samples).Decode, Measured: m.seconds,
				Statistic: statisticName(m.statistic)}
			db.Flags = appendNew(db.Flags, FlagTPOTScaled)
		}
		if anchor.served.Replicas > 0 {
			db.Flags = appendNew(db.Flags, FlagDecodeServedFloor)
		}
		// The bucket is priced on its share of the budget left when it
		// starts (priceLane).
		w := &dayWork{at: len(out.Buckets), db: db, k: k, models: models, rate: rate}
		works = append(works, w)
		workKey[w] = groupKey{[2]float64{k.PromptTokens, k.OutputTokens}, k.PrefillComputedTokens, model, anchor}
		out.Buckets = append(out.Buckets, db)
	}
	// Each shape's group prices its buckets in order on one goroutine, as
	// the plan did one bucket after another; groups run side by side
	// (priceDayWorks). Each aggregated bucket is its own group, priced at its
	// own step; they run one after another.
	var lanes [][]*dayWork
	if q.agg != nil {
		lanes = append(lanes, works)
	} else {
		lane := map[groupKey]int{}
		for _, w := range works {
			key := workKey[w]
			i, ok := lane[key]
			if !ok {
				i = len(lanes)
				lane[key] = i
				lanes = append(lanes, nil)
			}
			lanes[i] = append(lanes[i], w)
		}
	}
	made := q.priceDayWorks(ctx, lanes)
	for i, g := range made {
		if g != nil && q.agg == nil {
			groups[workKey[lanes[i][0]]] = g
		}
	}
	// Taken back in bucket order: what each refused is added as it would
	// have been one bucket after another, and the first error stops the
	// plan, as it did.
	for _, w := range works {
		for _, r := range w.refused {
			addRefusal(&out.Refused, r)
		}
		if w.aggOK {
			aggGroups = append(aggGroups, w.g.agg)
		}
		if w.partial {
			out.partial = true
		}
		if w.err != nil {
			return nil, w.err
		}
		out.Buckets[w.at] = w.db
		if w.db.Needed != nil {
			sized[w.at] = sizedBucket{g: w.g, rate: w.rate}
		}
		if kept != nil {
			kept[w.at] = sizedBucket{g: w.g, rate: w.rate}
		}
	}
	if kept != nil {
		out.sizing = &daySizing{q: q, kept: kept}
	}
	switch {
	case withModels && byTTFT:
		out.Notes = append(out.Notes, modelShapeNote(shapes))
	case withModels:
		out.Notes = append(out.Notes, "With the experimental TPOT model, a bucket is priced at its own rate and its own request shape, the "+
			"model's ratio at the window's output lengths around the planner's mean TPOT at the bucket's own.")
	}
	times := make([]time.Time, len(series))
	for i, x := range series {
		times[i] = x.At
	}
	slices.SortFunc(times, time.Time.Compare)
	out.Gaps = WindowGapsOf(times)
	q.refuseGapAtPeak(out)
	// A bucket refused beside a gap is no longer sized: the hour's and the
	// peak's need neither hold it nor take its fleet (confirmHolding).
	for i := range out.Buckets {
		if out.Buckets[i].Needed == nil {
			delete(sized, i)
		}
	}
	q.countRefused(out)
	if stated {
		k := q.k
		outside := func(v float64, i int) bool { return v > 0 && hi[i] > 0 && (v < lo[i] || v > hi[i]) }
		if outside(k.PromptTokens, 0) || outside(k.OutputTokens, 1) {
			for i := range out.Buckets {
				out.Buckets[i].Flags = appendNew(out.Buckets[i].Flags, FlagExtrapolated)
			}
			out.Notes = append(out.Notes, fmt.Sprintf("EXTRAPOLATED: the stated lengths lie outside what the window's buckets observed "+
				"(prompt %.0f to %.0f tokens, output %.0f to %.0f): every bucket is priced at a shape the source never served.", lo[0], hi[0], lo[1], hi[1]))
		}
	}
	out.Hours = hoursOf(series, out.Buckets)
	if g := out.Gaps.Text(); g != "" {
		out.Notes = append(out.Notes, "Window gaps: "+g+". A bucket inside a gap has no data, and one a gap cuts into is sized "+
			"from the cycles present: a gap over the busiest hours sizes them low.")
	}
	out.Summary = summaryOf(out.Buckets, out.Hours, q.step, sampleStep(series, q.step), gpus)
	// The SLO as measured: how many buckets the router read a TTFT for, and
	// how many of those missed the target, whatever the plan priced.
	for _, b := range out.Buckets {
		if b.MeasuredTTFT == nil {
			continue
		}
		out.Summary.Counts.MeasuredTTFT++
		if *b.MeasuredTTFT > q.sc.TTFT.Target {
			out.Summary.Counts.MeasuredTTFTOver++
		}
	}
	if g := q.e.doc.Fleet.GPUsPerReplica(); WeighsGPUs(g) {
		out.Summary.SizedOnGPUs = &g
	}
	asked := q.lead.Prefill.Source == LeadFromRequest || q.lead.Decode.Source == LeadFromRequest
	if q.lead.any() || asked {
		l := q.lead
		out.Lead = &l
	}
	if q.lead.any() {
		heldOf(out, q.step, gpus)
	}
	share, done := budgetShare(ctx, 1, 1)
	err := q.confirmHolding(share, out, sized)
	done()
	if shareSpent(err, share, ctx) {
		// The hours keep each role's most over their buckets, not
		// confirmed: an answer, flagged, rather than none.
		out.partial, err = true, nil
		for i := range out.Hours {
			if out.Hours[i].Needed != nil {
				out.Hours[i].NotConfirmed = true
			}
		}
		if out.Summary.PeakNeeded != nil {
			out.Summary.PeakNotConfirmed = true
		}
		out.Notes = append(out.Notes, "Not every hour's need, nor the peak, was priced again within the plan budget: each is flagged "+
			"notConfirmed, and one not priced again is each role's most over its buckets.")
	}
	if err != nil {
		return nil, err
	}
	for _, g := range groups {
		out.Searched += g.z.searched() + len(g.limits)
	}
	for _, a := range aggGroups {
		out.Searched += len(a.limits)
	}
	steady := "Steady state: each bucket is sized as if its rate held. A replica must be Ready when its bucket starts, so it starts one lead time " +
		"before: no role's lead is known (none learned from the source, none asked), so nothing is held ahead; state one with --lead (API lead)."
	if asked && !q.lead.any() {
		steady = "Steady state: each bucket is sized as if its rate held. The lead asked is 0 for each role, so nothing is held ahead."
	}
	if q.lead.any() {
		steady = fmt.Sprintf("Steady state: each bucket is sized as if its rate held. A replica must be Ready when its bucket starts, so it starts "+
			"one lead time before (prefill %s, decode %s): held is each role's most need over the bucket and every bucket that starts within its lead "+
			"after it ends, and the held replica-hours count each scale-up's replicas from one lead before their bucket. The verdicts judge the need, "+
			"not the held fleet.", leadWords(q.lead.Prefill), leadWords(q.lead.Decode))
	}
	what := q.sizeFor
	if what == SizeForP95Modulation {
		what = "p95 less counting noise (the p95 less a steady one-minute rate's Poisson spread, var - share x mean/60, the share of it readings closer than a minute hold)"
	}
	out.Notes = append(out.Notes,
		steady,
		fmt.Sprintf("Each bucket is sized for the %s of its cycles' rates. A p95 needs %d cycles in the bucket; with fewer the bucket is sized for its mean, "+
			"which is less conservative (FewCyclesForP95).", what, MinPercentileCycles),
		fmt.Sprintf("Needed is the %s whose fleet limit, at the SLO and headroom %.2f, reaches the rate: %s "+
			"(POST /v1/size's search, whatifapi.SmallestFleet). Another mix may serve the rate too. The fleet the bucket had is judged as one fleet at the same rate: "+
			"under when its limit falls short, over when one replica fewer of either role would still serve it.", neededWhat(q.e.doc.Fleet.GPUsPerReplica()), q.sc.Headroom,
			neededOrder(q.e.doc.Fleet.GPUsPerReplica())),
		"An hour's need, and the peak, is a fleet that holds every sized bucket in it, priced again at each bucket's rate and shape: the cheapest of "+
			"the buckets' own fleets that holds them all, in the order a bucket's need is chosen, else each role's most over them. It is not searched for "+
			"the cheapest: a smaller mix may hold them too. The busiest bucket's own fleet is given beside it (busiest); it need not hold a bucket of a "+
			"lower rate but longer requests.",
		fmt.Sprintf("A bucket with fewer than %.0f requests is not sized (too little data); a bucket no cycle fell in has no data.", q.minRequests),
		"Had is the median serving pods of the priced prefill and decode variants over the bucket's cycles; the rate is the model's. "+
			"A bucket in which another variant also served is flagged OtherVariantsServed. The prefix hit rate is the decode rows', reported, not priced: "+
			"a bucket's whole prompt is netted by the prefill pods' computed-token hit, and with the replay's slo-ttft-prefix-attention switch on its "+
			"prefill work is the prompt those pods computed over the bucket's own cycles.")
	if n := countFunc(out.Buckets, func(b DayBucket) bool { return b.NotServing != nil }); n > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("Had counts the replicas serving. In %d bucket(s) more were asked for and not serving "+
			"(notServing: replicas that exist and are not ready, starting, unschedulable, held by an admission gate such as Kueue's, or a "+
			"rolling update's surge). An hour's had is each role's median over its buckets, and its (+n) is read off a bucket at that had; the verdict judges what served. A replica whose pod was never "+
			"created (a ResourceQuota refusing it) is not in the recording.", n))
	}
	if n := countFunc(out.Buckets, func(b DayBucket) bool { return b.Settled != nil }); n > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("In %d bucket(s) fewer replicas served than the fleet last settled at (settled, flagged %s): "+
			"replicas out of serving and their replacements still starting, as in a rolling update or a restart. Had is what served, and the "+
			"verdict judges it; settled is the count the fleet returns to, the serving count of the latest two minutes or more in which every "+
			"replica asked for was serving, capped at the most asked for (serving and not serving) in the bucket.", n, FlagBelowSettled))
	}
	if q.noTTFT && q.agg == nil {
		how := "its own limit"
		for _, g := range groups {
			how = g.noTTFTHow
			break
		}
		out.Notes = append(out.Notes, "No TTFT target: the request asks none and the policy sets none, so prefill is not sized "+
			"(PrefillNotPriced) and decode is sized alone, on "+how+". State one to size prefill: --ttft 2s@p90, or in the API slo.ttft.target.")
	}
	out.Notes = append(out.Notes, q.modelNotes(out, sized)...)
	if q.e != nil && q.e.doc.Models != nil {
		// The inputs' models, as this plan priced with them: a model that
		// abstained, or that the plan was not asked to price with, is
		// named as the classic one that priced.
		m := q.e.doc.Models.PricedBy(out.TTFTModel, out.TPOTModel)
		if q.models == nil {
			why := "the plan did not ask for experimentalModels"
			if q.agg != nil {
				why = "a fleet with no prefill role is priced on the aggregated models (aggregated)"
			}
			m = ModelSelections{TTFT: m.TTFT.NotUsed(why), TPOT: m.TPOT.NotUsed(why)}
		}
		out.Models = &m
	}
	if q.agg != nil {
		out.Aggregated = q.agg.info()
		out.Notes = append(out.Notes, q.aggNotes(out.Aggregated, aggGroups)...)
	}
	if q.agg == nil && (q.noTTFT || slices.ContainsFunc(out.Refused, func(r DayRefusal) bool { return r.Term == termTTFT })) {
		out.Notes = append(out.Notes, "Where prefill is not priced, decode is sized on its own limit alone: a lower bound (at least). "+
			"The fleet's limit, which decode admission can hold down, is not priced.")
	}
	return out, nil
}

// sizedBucket is a sized bucket's group and the rate it was sized for.
type sizedBucket struct {
	g    *dayGroup
	rate float64
}

// holdingFleet is a fleet that holds every one of bs, each a sized bucket's
// need: each role's most over them. Where any sized decode alone, the need
// is a lower bound (AtLeast), and its prefill the most of the buckets that
// priced it, absent where none did. Nil with none.
func holdingFleet(bs []*DayBucket) *DayNeeded {
	var out *DayNeeded
	var prefill *int
	for _, b := range bs {
		if b.Needed == nil {
			continue
		}
		if out == nil {
			out = &DayNeeded{}
		}
		out.Decode = max(out.Decode, b.Needed.Decode)
		out.AtLeast = out.AtLeast || b.Needed.AtLeast
		if p := b.Needed.Prefill; p != nil && (prefill == nil || *p > *prefill) {
			prefill = ptrInt(*p)
		}
	}
	if out != nil {
		out.Prefill = prefill
	}
	return out
}

// ptrInt is a pointer to n.
func ptrInt(n int) *int { return &n }

// holds reports whether a fleet of p prefill and d decode replicas serves
// every bucket of idx at its rate, priced again on its own group: decode
// alone on its limit where the group sized decode alone, else the fleet
// whole. A bucket not sized is skipped.
func (q *dayQuestion) holds(ctx context.Context, p, d int, idx []int, sized map[int]sizedBucket) (bool, error) {
	for _, i := range idx {
		s, ok := sized[i]
		if !ok {
			continue
		}
		if s.g.agg != nil {
			ok, _, err := q.aggServes(s.g.agg, d, s.rate)
			if err != nil || !ok {
				return false, err
			}
			continue
		}
		if s.g.decodeOnly {
			r, err := q.decodeLimit(ctx, s.g, d)
			if err != nil {
				return false, err
			}
			if !resultReaches(r, s.rate, false) {
				return false, nil
			}
			continue
		}
		v, err := s.g.z.at(ctx, FleetCounts{Prefill: p, Decode: d})
		if err != nil {
			return false, err
		}
		s.g.z.rate = s.rate
		if !s.g.z.decodeMeets(v) || !s.g.z.meets(v) {
			return false, nil
		}
	}
	return true, nil
}

// confirmHolding sets each hour's need, and the peak, to a fleet priced
// again at every sized bucket it is to hold (holding).
func (q *dayQuestion) confirmHolding(ctx context.Context, out *DayPlanResponse, sized map[int]sizedBucket) error {
	byHour := map[time.Time][]int{}
	var all []int
	for i := range out.Buckets {
		if _, ok := sized[i]; !ok {
			continue
		}
		h := out.Buckets[i].Start.Truncate(time.Hour)
		byHour[h] = append(byHour[h], i)
		all = append(all, i)
	}
	for i := range out.Hours {
		hr := &out.Hours[i]
		if hr.Needed == nil {
			continue
		}
		n, ok, err := q.holding(ctx, out.Buckets, byHour[hr.Start], sized)
		if err != nil {
			return err
		}
		hr.Needed, hr.NotConfirmed = n, !ok
	}
	if out.Summary.PeakNeeded != nil {
		n, ok, err := q.holding(ctx, out.Buckets, all, sized)
		if err != nil {
			return err
		}
		out.Summary.PeakNeeded, out.Summary.PeakNotConfirmed = n, !ok
	}
	return nil
}

// holding is a fleet that holds every sized bucket of idx, and whether it
// was confirmed to. The buckets' own fleets are tried first, cheapest first
// as a bucket's need is chosen (the fewest GPUs where the roles' GPUs per
// replica differ, ReplicaCost, then the fewest replicas) and the busiest
// bucket's first among equals: the search
// breaks a tie between mixes toward fewer decode, so two buckets of one
// shape can need 2+1 and 1+2, and the busier one's 1+2 holds both, where
// each role's most, 2+2, buys a replica no bucket needs. Only when none of
// them holds every bucket is each role's most taken (holdingFleet), which
// holds them where a fleet's limit rises with its replicas, and is not
// confirmed where it does not. A bucket sized decode alone is held on
// decode; where any was, the need is a lower bound (AtLeast).
func (q *dayQuestion) holding(ctx context.Context, buckets []DayBucket, idx []int, sized map[int]sizedBucket) (*DayNeeded, bool, error) {
	bs := make([]*DayBucket, 0, len(idx))
	for _, i := range idx {
		bs = append(bs, &buckets[i])
	}
	most := holdingFleet(bs)
	if most == nil {
		return nil, true, nil
	}
	priced := slices.ContainsFunc(bs, func(b *DayBucket) bool { return b.Needed.Prefill != nil })
	w, _ := ReplicaCost(q.e.doc.Fleet.GPUsPerReplica())
	cands := slices.Clone(bs)
	slices.SortStableFunc(cands, func(a, b *DayBucket) int {
		fa := FleetCounts{Prefill: valueOrZeroInt(a.Needed.Prefill), Decode: a.Needed.Decode}
		fb := FleetCounts{Prefill: valueOrZeroInt(b.Needed.Prefill), Decode: b.Needed.Decode}
		if ca, cb := fa.Cost(w), fb.Cost(w); ca != cb {
			return ca - cb
		}
		if ta, tb := fa.Prefill+fa.Decode, fb.Prefill+fb.Decode; ta != tb {
			return ta - tb
		}
		switch {
		case *a.SizedRate > *b.SizedRate:
			return -1
		case *a.SizedRate < *b.SizedRate:
			return 1
		}
		return 0
	})
	for _, c := range cands {
		n := c.Needed
		if priced && n.Prefill == nil {
			continue
		}
		ok, err := q.holds(ctx, valueOrZeroInt(n.Prefill), n.Decode, idx, sized)
		if err != nil {
			return nil, false, err
		}
		if ok {
			out := &DayNeeded{Decode: n.Decode, AtLeast: most.AtLeast}
			if n.Prefill != nil {
				out.Prefill = ptrInt(*n.Prefill)
			}
			return out, true, nil
		}
	}
	ok, err := q.holds(ctx, valueOrZeroInt(most.Prefill), most.Decode, idx, sized)
	return most, ok, err
}

// valueOrZeroInt is *p, or 0 when p is nil.
func valueOrZeroInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// countRefused counts, for each refusal, the buckets of its role and term
// that were sized or refused under it.
func (q *dayQuestion) countRefused(out *DayPlanResponse) {
	for i := range out.Refused {
		r := &out.Refused[i]
		flag := map[string]string{termTPOT: FlagTPOTNotPriced, termTTFT: FlagPrefillNotPriced, termFleet: FlagFleetRefused,
			termWindow: FlagWindowGapAtPeak, termBudget: FlagBucketBudgetExceeded}[r.Term]
		if q.agg != nil && r.Term == termTTFT {
			flag = FlagTTFTNotPriced
		}
		if r.Term == termTTFT && r.Reason == string(whatif.TargetNearFloor) {
			flag = FlagTTFTAtFloor
		}
		for _, b := range out.Buckets {
			if (flag != "" && slices.Contains(b.Flags, flag)) || (r.Term == termDecodeKnee && (b.Status == BucketRefused || slices.Contains(b.Flags, string(whatif.RefusedReason(whatif.Reason(r.Reason))))) && !slices.Contains(b.Flags, FlagWindowGapAtPeak) &&
				!slices.Contains(b.Flags, FlagBucketBudgetExceeded)) {
				r.Buckets++
			}
		}
	}
}

// refuseGapAtPeak refuses the busiest sized bucket, the one of the highest
// sized rate (the summary's peak), while a gap in the window borders it
// (WindowGaps.GapAt: a gap at least RollingWindow long with a cycle either
// side of it in the bucket, so that the gap cuts into the bucket or covers
// one beside it). The gap could hide minutes busier than the bucket read:
// its need is not given, and the next busiest takes its place.
func (q *dayQuestion) refuseGapAtPeak(out *DayPlanResponse) {
	var gaps []string
	for {
		var peak *DayBucket
		for i := range out.Buckets {
			if !slices.Contains(out.Buckets[i].Flags, FlagWindowGapAtPeak) && peakBucket(out.Buckets[i], peak, false) {
				peak = &out.Buckets[i]
			}
		}
		if peak == nil {
			break
		}
		gap := out.Gaps.GapAt(peak.Start, peak.Start.Add(q.step-time.Nanosecond))
		if gap == "" {
			break
		}
		peak.Flags = appendNew(peak.Flags, FlagWindowGapAtPeak)
		q.answerRefusedBucket(peak, ReasonWindowGapAtPeak, peak.Needed.Prefill != nil)
		gaps = appendNew(gaps, gap)
	}
	if len(gaps) == 0 {
		return
	}
	addRefusal(&out.Refused, DayRefusal{Role: roleFleet, Term: termWindow, Reason: ReasonWindowGapAtPeak,
		Detail: fmt.Sprintf("A gap in the window (%s) borders its busiest bucket: the load in the gap was not read and may have been higher.",
			strings.Join(gaps, "; ")),
		Hint: "Capture the window again so that it holds the gap's minutes, or, from Prometheus, plan a window without the gap " +
			"(--from and --to; in the API, the inputs request's source.from and source.to).",
		Effect: "Each busiest bucket a gap borders, down to the first that none borders, is answered with its need as a lower bound " +
			"(flagged): the busiest need may read low."})
}

// appendNew appends each of xs not already in s.
func appendNew(s []string, xs ...string) []string {
	for _, x := range xs {
		if !slices.Contains(s, x) {
			s = append(s, x)
		}
	}
	return s
}

// peakBucket reports whether b is a sized bucket of a higher sized rate than
// best (nil, none yet), or lower with low.
func peakBucket(b DayBucket, best *DayBucket, low bool) bool {
	if b.Needed == nil || b.SizedRate == nil {
		return false
	}
	if best == nil {
		return true
	}
	if low {
		return *b.SizedRate < *best.SizedRate
	}
	return *b.SizedRate > *best.SizedRate
}

// hoursOf is the buckets by UTC hour. An hour's need is a fleet that holds
// every sized bucket in it: here each role's most over them (holdingFleet),
// which the plan then replaces with the fewest of the buckets' own fleets
// that holds them all, priced again at each (confirmHolding). The fleet its
// busiest bucket needed need not hold a bucket of a lower rate and longer
// requests, which can need more of one role; it is kept beside the need
// (Busiest).
func hoursOf(series []SeriesSample, buckets []DayBucket) []DayHour {
	var out []DayHour
	byHour := map[time.Time][]SeriesSample{}
	for _, x := range series {
		h := x.At.UTC().Truncate(time.Hour)
		byHour[h] = append(byHour[h], x)
	}
	type tally struct {
		under, over, match, refused, withData int
		// decodeOnly is a bucket judged on decode alone, and fleetUnder a
		// whole fleet's bucket under or unmet: an hour under is decode's
		// alone only where no whole fleet's bucket was under.
		decodeOnly, fleetUnder bool
		peak                   *DayBucket
		sized, had             []*DayBucket
	}
	var t []tally
	for i := range buckets {
		b := &buckets[i]
		h := b.Start.Truncate(time.Hour)
		if len(out) == 0 || !out[len(out)-1].Start.Equal(h) {
			out = append(out, DayHour{Start: h})
			t = append(t, tally{})
			if s := byHour[h]; len(s) > 0 {
				r := rateOf(s)
				out[len(out)-1].Rate = &r
			}
		}
		hr, c := &out[len(out)-1], &t[len(t)-1]
		if b.Actual != nil {
			c.withData++
			c.had = append(c.had, b)
		}
		switch b.Status {
		case BucketUnmet:
			hr.Unmet++
			c.under++
		case BucketRefused:
			c.refused++
		}
		if b.Scope != ScopeDecodeOnly && (b.Status == BucketUnmet || (b.Needed != nil && b.Verdict == DayVerdictUnder)) {
			c.fleetUnder = true
		}
		if b.Needed == nil {
			continue
		}
		hr.Sized++
		switch b.Verdict {
		case DayVerdictUnder:
			c.under++
		case DayVerdictOver:
			c.over++
		case DayVerdictMatch:
			c.match++
		}
		if b.Verdict != "" && b.Scope == ScopeDecodeOnly {
			c.decodeOnly = true
		}
		if peakBucket(*b, c.peak, false) {
			c.peak = b
		}
		c.sized = append(c.sized, b)
	}
	for i := range out {
		c := t[i]
		out[i].Actual = hourActual(c.had)
		out[i].NotServing = hourNotServing(out[i].Actual, c.had)
		if c.peak != nil {
			n := *c.peak.Needed
			out[i].Busiest = &n
			out[i].Needed = holdingFleet(c.sized)
		}
		switch {
		case c.under > 0:
			out[i].Verdict = DayVerdictUnder
		case c.refused > 0 && c.refused == c.withData:
			out[i].Verdict = DayVerdictRefused
		case c.over > 0 && c.match == 0:
			out[i].Verdict = DayVerdictOver
		case c.match > 0 || c.over > 0:
			out[i].Verdict = DayVerdictMatch
		}
		if c.decodeOnly && out[i].Verdict != DayVerdictRefused && out[i].Verdict != "" &&
			(out[i].Verdict != DayVerdictUnder || !c.fleetUnder) {
			out[i].Scope = ScopeDecodeOnly
		}
	}
	return out
}

// summaryOf is the plan's summary. The peak need is a fleet that holds every
// sized bucket (holdingFleet); the busiest and the least are the fleets of
// the sized buckets of the highest and the lowest sized rate. Prefill's
// replica-hours, and the GPU-hours, are given only when every sized bucket
// priced prefill: over fewer, they would compare a subset under the label
// of the whole. A bucket's replicas count for the span its samples cover
// (bucketHours), so a bucket the window cuts into is not a whole step.
func summaryOf(buckets []DayBucket, hours []DayHour, step, cycle time.Duration, gpus FleetCounts) DaySummary {
	s := DaySummary{UnderHours: []time.Time{}, OverHours: []time.Time{}, DecodeOverHours: []time.Time{}, RefusedHours: []time.Time{}}
	var need, had RoleHours
	var needP, hadP float64
	var peak, least *DayBucket
	var all []*DayBucket
	for i := range buckets {
		b := &buckets[i]
		switch b.Status {
		case BucketNoData:
			s.Counts.NoData++
		case BucketTooLittleData:
			s.Counts.TooLittleData++
		case BucketUnmet:
			s.Counts.Unmet++
			switch floorUnmet(b) {
			case floorUnreachable:
				s.Unreachable = append(s.Unreachable, b.Start)
			case floorUnresolved:
				s.Unresolved = append(s.Unresolved, b.Start)
			}
		case BucketRefused:
			s.Counts.Refused++
		}
		h := bucketHours(*b, step, cycle)
		if b.Actual != nil {
			s.HadReplicaHoursAll.Prefill = ptr(valueOr(s.HadReplicaHoursAll.Prefill) + float64(b.Actual.Prefill)*h)
			s.HadReplicaHoursAll.Decode += float64(b.Actual.Decode) * h
		}
		if b.Needed == nil {
			continue
		}
		s.Counts.Sized++
		switch b.SizedFor {
		case SizeForMean:
			s.Counts.SizedForMean++
		case SizeForP95:
			s.Counts.SizedForP95++
		case SizeForMax:
			s.Counts.SizedForMax++
		case SizeForP95Modulation:
			s.Counts.SizedForP95Modulation++
		}
		switch b.Verdict {
		case DayVerdictUnder:
			s.Counts.Under++
		case DayVerdictOver:
			s.Counts.Over++
		case DayVerdictMatch:
			s.Counts.Match++
		}
		if peakBucket(*b, peak, false) {
			peak = b
		}
		if peakBucket(*b, least, true) {
			least = b
		}
		all = append(all, b)
		n := *b.Needed
		need.Decode += float64(n.Decode) * h
		had.Decode += float64(b.Actual.Decode) * h
		if n.Prefill == nil {
			s.Counts.PrefillNotPriced++
			continue
		}
		needP += float64(*n.Prefill) * h
		hadP += float64(b.Actual.Prefill) * h
	}
	if s.Counts.Sized > 0 {
		p, l := *peak.Needed, *least.Needed
		s.BusiestNeeded, s.MinNeeded = &p, &l
		s.PeakNeeded = holdingFleet(all)
		if s.Counts.PrefillNotPriced == 0 {
			need.Prefill, had.Prefill = ptr(needP), ptr(hadP)
		}
		s.NeededReplicaHours, s.HadReplicaHours = &need, &had
	}
	if gpus.Prefill > 0 && gpus.Decode > 0 {
		g := gpus
		s.GPUsPerReplica = &g
		gh := func(r RoleHours) *float64 {
			return ptr(valueOr(r.Prefill)*float64(g.Prefill) + r.Decode*float64(g.Decode))
		}
		s.HadGPUHoursAll = gh(s.HadReplicaHoursAll)
		// A need with prefill unpriced in any bucket has no GPU-hours: half
		// a fleet's GPUs set beside a whole fleet's would read as waste.
		if s.Counts.Sized > 0 && s.Counts.PrefillNotPriced == 0 {
			s.NeededGPUHours, s.HadGPUHours = gh(need), gh(had)
		}
	}
	for _, hr := range hours {
		switch hr.Verdict {
		case DayVerdictUnder:
			s.UnderHours = append(s.UnderHours, hr.Start)
		case DayVerdictOver:
			if hr.Scope == ScopeDecodeOnly {
				s.DecodeOverHours = append(s.DecodeOverHours, hr.Start)
				continue
			}
			s.OverHours = append(s.OverHours, hr.Start)
		case DayVerdictRefused:
			s.RefusedHours = append(s.RefusedHours, hr.Start)
		}
	}
	return s
}

// bucketHours is the hours bucket b counts for in the summary: the span its
// samples cover, each one cycle, and never more than the step. A window of
// 16:03:15 to 17:03:15 in 5-minute buckets has 7 cycles of 15 s in 16:00,
// which counts for 1m45s, not for 5 minutes.
func bucketHours(b DayBucket, step, cycle time.Duration) float64 {
	if cycle <= 0 || b.Samples <= 0 {
		return step.Hours()
	}
	return min(time.Duration(b.Samples)*cycle, step).Hours()
}

// valueOr is *p, or 0 when p is nil.
func valueOr(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

// leadWords is a role's lead in words.
func leadWords(l RoleLead) string {
	switch l.Source {
	case LeadFromRequest:
		return fmt.Sprintf("%.0f s asked", l.Seconds)
	case LeadLearned, LeadSeeded:
		start := "learned"
		if l.Source == LeadSeeded {
			start = "a ScaledObject's seed"
		}
		if t := l.Terms; t != nil {
			if t.StartStatistic == leadStartP90 {
				start = "the p90 of the starts learned"
			}
			return fmt.Sprintf("%.0f s: %.0f s to detect, %.0f s to start (%s), %.0f s before its readings count", l.Seconds,
				t.DetectionSeconds, t.StartSeconds, start, t.WarmUpSeconds)
		}
		if l.Source == LeadSeeded {
			return fmt.Sprintf("%.0f s, %s", l.Seconds, start)
		}
		return fmt.Sprintf("%.0f s %s", l.Seconds, start)
	}
	return "none known"
}

// leadBuckets is how many buckets after one a role's replicas start in it
// for: every bucket that starts within the lead after it ends.
func leadBuckets(lead float64, step time.Duration) int {
	if !(lead > 0) {
		return 0
	}
	return int(math.Ceil(lead / step.Seconds()))
}

// heldOf sets each bucket's and each hour's held fleet, and the summary's
// held replica-hours, at q's leads (DayBucket.Held).
func heldOf(out *DayPlanResponse, step time.Duration, gpus FleetCounts) {
	mp, md := leadBuckets(out.Lead.Prefill.Seconds, step), leadBuckets(out.Lead.Decode.Seconds, step)
	bs := out.Buckets
	for k := range bs {
		var h DayNeeded
		var any, prefill bool
		for j := k; j < len(bs) && j <= k+max(mp, md); j++ {
			n := bs[j].Needed
			if n == nil {
				continue
			}
			if j <= k+md {
				any = true
				h.Decode = max(h.Decode, n.Decode)
				h.AtLeast = h.AtLeast || n.AtLeast
			}
			if j <= k+mp {
				any = true
				if n.Prefill == nil {
					// Prefill held over a bucket it was not priced in is a
					// lower bound, past the decode lead too: AtLeast covers
					// both roles (DayNeeded).
					h.AtLeast = true
				} else {
					prefill = true
					h.Prefill = ptrInt(max(valueOrZeroInt(h.Prefill), *n.Prefill))
				}
			}
		}
		if any {
			if !prefill {
				h.Prefill = nil
			}
			bs[k].Held = &h
		}
	}
	for i := range out.Hours {
		hr := &out.Hours[i]
		var h *DayNeeded
		for _, b := range bs {
			if b.Held == nil || !b.Start.Truncate(time.Hour).Equal(hr.Start) {
				continue
			}
			if h == nil {
				c := *b.Held
				h = &c
				continue
			}
			h.Decode = max(h.Decode, b.Held.Decode)
			h.AtLeast = h.AtLeast || b.Held.AtLeast
			if b.Held.Prefill != nil {
				h.Prefill = ptrInt(max(valueOrZeroInt(h.Prefill), *b.Held.Prefill))
			}
		}
		hr.Held = h
	}
	s := &out.Summary
	if s.Counts.Sized == 0 {
		return
	}
	needP, needD := make([]float64, len(bs)), make([]float64, len(bs))
	for k, b := range bs {
		if b.Needed == nil {
			continue
		}
		needD[k] = float64(b.Needed.Decode)
		if b.Needed.Prefill != nil {
			needP[k] = float64(*b.Needed.Prefill)
		}
	}
	held := RoleHours{Decode: heldHours(needD, step.Seconds(), out.Lead.Decode.Seconds)}
	if s.Counts.PrefillNotPriced == 0 {
		held.Prefill = ptr(heldHours(needP, step.Seconds(), out.Lead.Prefill.Seconds))
		if gpus.Prefill > 0 && gpus.Decode > 0 {
			s.HeldGPUHours = ptr(*held.Prefill*float64(gpus.Prefill) + held.Decode*float64(gpus.Decode))
		}
	}
	s.HeldReplicaHours = &held
}

// heldHours is the replica-hours of a role held at every moment of the
// plan, where need is its need in each bucket of step seconds (0 where none
// was sized) and a replica starts lead seconds before the bucket that needs
// it: at a moment t the role holds its most need over the buckets that meet
// [t, t+lead]. With no lead it is the need's own replica-hours.
func heldHours(need []float64, step, lead float64) float64 {
	n := len(need)
	end := float64(n) * step
	pts := []float64{}
	for j := 0; j <= n; j++ {
		pts = append(pts, float64(j)*step)
		if p := float64(j)*step - lead; j < n && p > 0 {
			pts = append(pts, p)
		}
	}
	slices.Sort(pts)
	pts = slices.Compact(pts)
	var sum float64
	for i := 0; i+1 < len(pts); i++ {
		a, b := pts[i], min(pts[i+1], end)
		if !(b > a) {
			continue
		}
		mid := (a + b) / 2
		lo, hi := int(mid/step), min(int((mid+lead)/step), n-1)
		var m float64
		for j := lo; j <= hi; j++ {
			m = max(m, need[j])
		}
		sum += m * (b - a)
	}
	return sum / 3600
}
