package whatif

import (
	"fmt"
	"strings"
	"time"
)

// The rank-mixture TTFT model's fit on cycles (cycle_fits.go): the steps cut
// from the cycles, the fit, its identifiability checks, and the window it is
// priced on. The capacity planner calls it on a recording's cycles, the slo
// analyzer on the controller's own.

// RankMixtureReport is the experimental model's fit, as a backtest's answer
// carries it (whatifapi.BacktestResponse.RankMixture) and the slo analyzer
// logs it.
type RankMixtureReport struct {
	// Model is QueueRankMixture; Experimental is always true.
	Model        string `json:"model"`
	Experimental bool   `json:"experimental"`
	// Abstained is why the model prices nothing, "" where it prices: an
	// identifiability check failed (a prompt slope not identified, the
	// spread not calibrated, the service line not identified, the ranks'
	// own rates or K not read) or the fit failed. Every TTFT is then the
	// planner's own, flagged RankMixtureAbstained. The fitted figures
	// below, where there are any, are diagnostics.
	Abstained string `json:"abstained,omitempty"`
	// Assumed is the fitted parameters in words, also in the answer's
	// assumed lines.
	Assumed string `json:"assumed"`
	// S0 and V are the service line, seconds and tokens a second.
	S0 float64 `json:"s0"`
	V  float64 `json:"v"`
	// ServiceProportional says the prompts did not spread enough to fit
	// S0 and V apart: S0 is 0 and V the computed tokens over the service
	// time (FitPSInversion).
	ServiceProportional bool `json:"serviceProportional,omitempty"`
	// Shares is each rank's share of the requests, busiest first;
	// ShareCV the busiest share's coefficient of variation over the fit's
	// steps (the shares' stability); EvenWithinRows the ranks whose own
	// rate the recording does not carry, split evenly from their row.
	Shares         []float64 `json:"shares"`
	ShareCV        float64   `json:"shareCv"`
	EvenWithinRows int       `json:"evenWithinRows"`
	// KV is the fitted KV-deferral wait (fitted, not derived); nil where
	// the queue-time histograms did not read it.
	KV *RankMixtureKV `json:"kv,omitempty"`
	// A0, Beta and Spread are the non-queue part Z = A0 + Spread Beta L,
	// seconds and seconds per prompt token; Beta is the sum of the three
	// slopes beside it. Spread is a calibration: 1 is what the model
	// expects, and its distance from 1 is what Beta misses.
	A0            float64 `json:"a0"`
	Beta          float64 `json:"beta"`
	BetaOverhead  float64 `json:"betaOverhead"`
	BetaDecode    float64 `json:"betaDecode"`
	BetaRemainder float64 `json:"betaRemainder"`
	// BetaUnidentified names the slopes the fit window's prompts did not
	// spread enough to fit: each is 0 (FitBeta).
	BetaUnidentified []string `json:"betaUnidentified,omitempty"`
	Spread           float64  `json:"spread"`
	// FoldSpread is the spread each self-check fold fits alone;
	// SpreadAtBound says the folds could not reach a p90 ratio of 1;
	// FitP90 is the fit window's median p90 ratio at the spread; FitSteps
	// the fit's steps.
	FoldSpread    []float64 `json:"foldSpread"`
	SpreadAtBound bool      `json:"spreadAtBound,omitempty"`
	// SpreadDefaulted says the fit window is shorter than
	// MinSpreadFitWindow: the spread is 1, not calibrated.
	// SpreadFloored says the folds fitted a spread under MinSpread, and it
	// is priced at that floor.
	SpreadDefaulted bool    `json:"spreadDefaulted,omitempty"`
	SpreadFloored   bool    `json:"spreadFloored,omitempty"`
	FitP90          float64 `json:"fitP90"`
	FitSteps        int     `json:"fitSteps"`
	// FitStepsBacklogged is the fit window's steps left out because they
	// were not stationary: their arrivals ran ahead of their completions
	// by more than MaxMixtureBacklog (MixtureBacklog).
	FitStepsBacklogged int `json:"fitStepsBacklogged,omitempty"`
	// Queue is each rank's queue model (QueueLimitedProcessorSharing, or
	// processor sharing with Slots unknown); Slots its K, the prefill
	// engine's max-num-seqs (1 without chunked prefill), 0 not known.
	Queue string `json:"queue"`
	Slots int    `json:"slots"`
	// ZParts is Z measured part by part and FitMean the fit window's
	// median ratio of priced to measured mean: the variant's
	// (QueueRankMixtureNLLine) only, which calibrates nothing to the
	// router (identifiedNL).
	ZParts  *RankMixtureZParts `json:"zParts,omitempty"`
	FitMean float64            `json:"fitMean,omitempty"`
	// Aggregated is the aggregated model's step cost and the model classes
	// it detected (QueueRankMixtureAgg only).
	Aggregated *RankMixtureAgg `json:"aggregated,omitempty"`
	// Stratified says each rank's mean service and cs^2 were read from the
	// computed-token histogram itself, not from the rank's own draws
	// (RankMixtureSwitches.Stratified; the planner's
	// BacktestRequest.RankMixtureStratified, on by default).
	Stratified bool `json:"stratified,omitempty"`
	// MinFitWindow is the shortest fit window the model was allowed to
	// price from, where the switches set one (RankMixtureSwitches
	// MinFitWindow; the planner's BacktestRequest.RankMixtureMinFitWindow),
	// absent at the default (MinSpreadFitWindow). ShortFitWindow says the
	// fit window was under the default and the model was fitted on it all
	// the same: every figure it prices is flagged RankMixtureShortFitWindow.
	MinFitWindow   string `json:"minFitWindow,omitempty"`
	ShortFitWindow bool   `json:"shortFitWindow,omitempty"`
	// MeasuredShape says v2's non-queue part was drawn from its measured
	// parts at v2's level (RankMixtureSwitches.MeasuredShape), at the
	// shape's scale ShapeScale (1 unless the p90 closure set it).
	MeasuredShape bool    `json:"measuredShape,omitempty"`
	ShapeScale    float64 `json:"shapeScale,omitempty"`
	// FitP90Closure says the fit window's own p90 gap was closed after the
	// spread's bisection (RankMixtureSwitches.FitP90Closure): FitP90Before
	// is the window's median p90 ratio before it (FitP90 the one after),
	// A0Floor the measured floor on A0, seconds, A0Floored that A0 was
	// raised to it, A0FloorAboveMean that the spread could not then hold the
	// window's mean, and ShapeScaleAtBound that the shape's scale did not
	// close the p90 (FitP90Closure).
	FitP90Closure     bool    `json:"fitP90Closure,omitempty"`
	FitP90Before      float64 `json:"fitP90Before,omitempty"`
	A0Floor           float64 `json:"a0Floor,omitempty"`
	A0Floored         bool    `json:"a0Floored,omitempty"`
	A0FloorAboveMean  bool    `json:"a0FloorAboveMean,omitempty"`
	ShapeScaleAtBound bool    `json:"shapeScaleAtBound,omitempty"`
	// KVWaitMean says the KV-deferral wait was fitted to the measured
	// queue-time mean (RankMixtureSwitches.KVWaitMean).
	KVWaitMean bool `json:"kvWaitMean,omitempty"`
	// PerRequestSlope says each request's prompt moved its Z at the slope
	// read within steps, the between-step slope setting the level only
	// (RankMixtureSwitches.PerRequestSlope): PerRequestSlopeValue is that
	// slope, seconds a whole-prompt token, before the shape's scale
	// (ShapeScale); PerRequestSlopeBetween the between-step slope (Spread
	// Beta) it replaces per request; PerRequestSlopeMeasured the measured
	// relation, the router TTFT's p90 less mean on the step prompt's, seconds
	// a token; PerRequestSlopeUncached that the uncached tokens' spread was
	// held as a second regressor; PerRequestSlopeAtBound that the slope is
	// a bound of [0, PerRequestSlopeBetween]; PerRequestSlopeOff why the
	// relation was not read, the slope then the between-step one.
	PerRequestSlope         bool    `json:"perRequestSlope,omitempty"`
	PerRequestSlopeValue    float64 `json:"perRequestSlopeValue,omitempty"`
	PerRequestSlopeBetween  float64 `json:"perRequestSlopeBetween,omitempty"`
	PerRequestSlopeMeasured float64 `json:"perRequestSlopeMeasured,omitempty"`
	PerRequestSlopeUncached bool    `json:"perRequestSlopeUncached,omitempty"`
	PerRequestSlopeAtBound  bool    `json:"perRequestSlopeAtBound,omitempty"`
	PerRequestSlopeOff      string  `json:"perRequestSlopeOff,omitempty"`
	// SlowestPod says the TTFT's quantiles were read at the slowest pod
	// (RankMixtureSwitches.SlowestPod): SlowestPodExcess is the slowest
	// pod's engine TTFT over the pool the fit window's per-pod series
	// measure, a share of the router's mean, and SlowestPodOff why it was
	// not read (the quantiles then pooled).
	SlowestPod       bool    `json:"slowestPod,omitempty"`
	SlowestPodExcess float64 `json:"slowestPodExcess,omitempty"`
	SlowestPodOff    string  `json:"slowestPodOff,omitempty"`
	// Structural is the structural TTFT's fit (RankMixtureSwitches
	// Structural), absent where it is off; the shape's scale is ShapeScale
	// and Queue is "measured".
	Structural *RankMixtureStructuralReport `json:"structural,omitempty"`
	// StructuralLevel is the structural TTFT's fit where it sets the level
	// alone (RankMixtureSwitches.StructuralLevel), absent where that is off;
	// its FitMean is the fit window's at that level. The rest of the report
	// is v2's own.
	StructuralLevel *RankMixtureStructuralReport `json:"structuralLevel,omitempty"`
	// IdentSpread says the spread was fitted under the identifiability
	// rule (RankMixtureSwitches.IdentSpread): on any window, floored at 1,
	// and 1 where the folds did not solve for it (SpreadUnidentified).
	// FitTopRate is then the highest step rate the fit window fitted,
	// requests a second over the fit's prefill pods
	// (RankMixtureLoadExtrapolated).
	IdentSpread        bool    `json:"identSpread,omitempty"`
	SpreadUnidentified bool    `json:"spreadUnidentified,omitempty"`
	FitTopRate         float64 `json:"fitTopRate,omitempty"`
	// ShareLoadCurve is the busiest share's curve against the load per
	// rank, where the switch fitted one (RankMixtureSwitches.ShareLoadCurve);
	// absent without it.
	ShareLoadCurve *RankMixtureShareCurve `json:"shareLoadCurve,omitempty"`
	// FellFrom is the model the class table chose, which abstained on the
	// fit for FellWhy, before this one was fitted in its place without the
	// variant's modes (the table's chain); both absent otherwise.
	FellFrom string `json:"fellFrom,omitempty"`
	FellWhy  string `json:"fellWhy,omitempty"`
	// fitWindow is MinFitWindow as a duration, 0 the default.
	fitWindow time.Duration
	// span is the fit window's length, set under IdentSpread.
	span time.Duration
}

// Span is the fit window's length where the fit was made under the
// identifiability rule (IdentSpread), 0 otherwise.
func (r RankMixtureReport) Span() time.Duration {
	return r.span
}

// Window is the shortest fit window the model was allowed to price from.
func (r RankMixtureReport) Window() time.Duration {
	if r.fitWindow > 0 {
		return r.fitWindow
	}
	return MinSpreadFitWindow
}

// ShortFlags is the flags every figure the model prices carries for its fit:
// RankMixtureShortFitWindow where the window was under the default,
// RankMixtureSpreadUnidentified where the identifiability rule priced the
// spread at 1, and RankMixtureMeasuredShape, RankMixtureFitP90Closed,
// RankMixtureKVWaitMean, RankMixturePerRequestSlope, RankMixtureSlowestPod
// and RankMixtureStructural or RankMixtureStructuralLevel (with
// RankMixtureStructuralHeld where a cost was held) where those switches set
// the fit. None otherwise.
func (r RankMixtureReport) ShortFlags() []Flag {
	var out []Flag
	if r.ShortFitWindow {
		out = append(out, RankMixtureShortFitWindow)
	}
	if r.SpreadUnidentified {
		out = append(out, RankMixtureSpreadUnidentified)
	}
	if r.MeasuredShape {
		out = append(out, RankMixtureMeasuredShape)
	}
	if r.FitP90Closure {
		out = append(out, RankMixtureFitP90Closed)
	}
	if r.KVWaitMean {
		out = append(out, RankMixtureKVWaitMean)
	}
	if r.PerRequestSlope {
		out = append(out, RankMixturePerRequestSlope)
	}
	if r.SlowestPod {
		out = append(out, RankMixtureSlowestPod)
	}
	if r.Structural != nil {
		out = append(out, RankMixtureStructural)
		if r.Structural.held() {
			out = append(out, RankMixtureStructuralHeld)
		}
	}
	if r.StructuralLevel != nil {
		out = append(out, RankMixtureStructuralLevel)
		if r.StructuralLevel.held() {
			out = append(out, RankMixtureStructuralHeld)
		}
	}
	return out
}

// RankMixtureZParts is Z measured part by part, seconds and seconds a
// prompt token, and the parts' spreads (ZParts).
type RankMixtureZParts struct {
	OverheadA  float64 `json:"overheadA"`
	OverheadB  float64 `json:"overheadB"`
	DecodeA    float64 `json:"decodeA"`
	DecodeB    float64 `json:"decodeB"`
	RemainderA float64 `json:"remainderA"`
	RemainderB float64 `json:"remainderB"`
	// OverheadSigma and DecodeSigma are the parts' lognormal spreads
	// (ZPart.Sigma); 0 is none.
	OverheadSigma float64 `json:"overheadSigma"`
	DecodeSigma   float64 `json:"decodeSigma"`
	// RemainderShapeMean is the router's measured request-processing mean
	// the remainder is drawn from, seconds, and RemainderShapeP95 that
	// law's 95th percentile over its mean (RankMixtureSwitches
	// RemainderSpread); both absent where the remainder is its line.
	RemainderShapeMean float64 `json:"remainderShapeMean,omitempty"`
	RemainderShapeP95  float64 `json:"remainderShapeP95,omitempty"`
	// RemainderServer is the remainder drawn from the prefill pods' API
	// servers (RankMixtureSwitches.RemainderServer; the planner's
	// BacktestRequest.RankMixtureRemainderServer), absent where it was not
	// asked or not applied; RemainderServerOff is why it was asked and not
	// applied.
	RemainderServer    *RankMixtureServer `json:"remainderServer,omitempty"`
	RemainderServerOff string             `json:"remainderServerOff,omitempty"`
	// Coordinator is Z's steps behind a coordinator, each its own line
	// (RankMixtureSwitches.CoordinatorParts), with its prediction and its
	// measured median; absent where the switch is off or the window is not
	// wholly behind a coordinator.
	Coordinator *RankMixtureCoordinatorParts `json:"coordinator,omitempty"`
}

// RankMixtureServer is the remainder server's fit (ZServer), seconds and
// seconds a prompt token: the render handler's line, the generation
// frontend's (absent where the pods did not record it), the router's work
// outside its render call, the unmeasured rest's line and its share of the
// fit window's remainder, the fit window's top rate past which a figure is
// flagged where that share is over MaxRemainderRestShare, and what it was
// read on.
type RankMixtureServer struct {
	RenderA      float64 `json:"renderA"`
	RenderB      float64 `json:"renderB"`
	HasRender    bool    `json:"hasRender"`
	FrontendA    float64 `json:"frontendA"`
	FrontendB    float64 `json:"frontendB"`
	HasFrontend  bool    `json:"hasFrontend"`
	RouterOther  float64 `json:"routerOther"`
	RouterOtherB float64 `json:"routerOtherB,omitempty"`
	RestA        float64 `json:"restA"`
	RestB        float64 `json:"restB"`
	RestShare    float64 `json:"restShare"`
	TopRate      float64 `json:"topRate"`
	FitSteps     int     `json:"fitSteps"`
	PodSteps     int     `json:"podSteps"`
}

// remainderShape sets the remainder's measured law, where it has one.
func (z *RankMixtureZParts) remainderShape(r ZPart) {
	if r.Shape == nil {
		return
	}
	z.RemainderShapeMean, z.RemainderShapeP95 = r.ShapeMean, r.ShapeQuantile(0.95)
}

// remainderServer sets the remainder server's fit, or why it was not
// applied, where m was asked for it.
func (z *RankMixtureZParts) remainderServer(m RankMixture) {
	if !m.RemainderServer || m.Parts == nil {
		return
	}
	s := m.Parts.Remainder.Server
	if s == nil {
		z.RemainderServerOff = m.RemainderServerOff
		return
	}
	z.RemainderServer = &RankMixtureServer{RenderA: s.R0, RenderB: s.R1, HasRender: s.HasRender, FrontendA: s.F0, FrontendB: s.F1,
		HasFrontend: s.HasFrontend, RouterOther: s.Other, RouterOtherB: s.Other1, RestA: s.N0, RestB: s.N1, RestShare: s.RestShare,
		TopRate: s.TopRate, FitSteps: s.Steps, PodSteps: s.PodSteps}
}

// RankMixtureKV is the fitted KV-deferral wait.
type RankMixtureKV struct {
	P0    float64 `json:"p0"`
	P1    float64 `json:"p1"`
	M0    float64 `json:"m0"`
	M1    float64 `json:"m1"`
	RhoLo float64 `json:"rhoLo"`
	RhoHi float64 `json:"rhoHi"`
	// RhoHold is the utilization the lines are held at past it
	// (RankMixtureSwitches.KVHold); absent, not held.
	RhoHold float64 `json:"rhoHold,omitempty"`
}

// RankMixtureShareCurve is the fitted ShareLoadCurve: the busiest share
// over the mean 1 + c u^-k at u requests a second a rank, held to
// [uLo, uHi], from rows fit steps; refused says why it is not priced.
type RankMixtureShareCurve struct {
	C       float64 `json:"c"`
	K       float64 `json:"k"`
	ULo     float64 `json:"uLo"`
	UHi     float64 `json:"uHi"`
	Rows    int     `json:"rows"`
	Refused string  `json:"refused,omitempty"`
}

// RankMixtureSwitches are the rank mixture's fit switches, each independent
// of the others. The zero value is every switch off; the planner turns
// Stratified on unless asked not to (DefaultRankMixtureStratified).
type RankMixtureSwitches struct {
	// FitSteps turns on the fit-step fixes (RankMixtureOptions
	// CleanFitSteps and SharesAtLoad).
	FitSteps bool
	// Stratified turns on the stratified service moments
	// (RankMixtureOptions.StratifiedMoments).
	Stratified bool
	// NLLine fits the variant QueueRankMixtureNLLine (FitRankMixtureNL) in
	// place of v2; it fits with both switches above on.
	NLLine bool
	// KVHold and RemainderSpread are the variant's modes
	// (RankMixtureOptions KVHold and RemainderSpread); the planner's
	// BacktestRequest RankMixtureKVHold and RankMixtureRemainderSpread.
	KVHold, RemainderSpread bool
	// RemainderServer is the variant's remainder server mode
	// (RankMixtureOptions.RemainderServer); the planner's
	// BacktestRequest.RankMixtureRemainderServer.
	RemainderServer bool
	// CoordinatorParts is the variant's coordinator parts
	// (RankMixtureOptions.CoordinatorParts): the planner's
	// BacktestRequest.RankMixtureCoordinatorParts, the learner's
	// slo.SwitchV2CoordinatorParts, off from the constructor.
	CoordinatorParts bool
	// MinFitWindow is the shortest fit window the model prices from (the
	// planner's BacktestRequest.RankMixtureMinFitWindow): 0 is
	// MinSpreadFitWindow, the default. A model priced from a window under
	// the default is flagged RankMixtureShortFitWindow.
	MinFitWindow time.Duration
	// IdentSpread replaces v2's minimum fit window by an identifiability
	// rule (RankMixtureOptions.IdentSpread): the spread is fitted on any
	// window and floored at 1; where the folds do not solve for it, it is
	// 1, flagged RankMixtureSpreadUnidentified, and v2 does not abstain for
	// it. A window under MinSpreadFitWindow is flagged
	// RankMixtureShortFitWindow. Off by default; the variant and the
	// aggregated model (Agg) do not read it. The planner's
	// BacktestRequest.RankMixtureIdentSpread.
	IdentSpread bool
	// Agg fits the aggregated model QueueRankMixtureAgg
	// (FitRankMixtureAgg) in place of v2, on the aggregated pods' engine
	// flags Engine as read.
	Agg    bool
	Engine AggEngine
	// AggStructural is the aggregated model's structural level
	// (RankMixtureOptions.AggStructural): planner-only, off by default;
	// the slo analyzer never sets it. The planner's
	// BacktestRequest.RankMixtureAggStructural.
	AggStructural AggStructuralMode
	// AggChunked is the aggregated model's chunked-prefill step form
	// (RankMixtureOptions.AggChunked): the planner's
	// BacktestRequest.RankMixtureAggChunked (off by default,
	// DefaultRankMixtureAggChunked), the learner's slo.SwitchV2AggChunked,
	// off from the constructor. Read only with Agg.
	AggChunked bool
	// HeldOutFoldSpread scores v2's held-out folds each at a spread
	// calibrated on the fold's own training steps
	// (RankMixtureHeldOutFoldSpread), not at the window's, which was
	// calibrated on the very steps the folds score. The planner turns it on
	// (DefaultRankMixtureHeldOutFoldSpread); the slo analyzer's v2 learner
	// reads it from its switch (slo.SwitchV2HeldOutFoldSpread), off from the
	// constructor.
	HeldOutFoldSpread bool
	// MeasuredShape and FitP90Closure are v2's tail switches
	// (RankMixtureOptions MeasuredShape and FitP90Closure,
	// rank_mixture_tail.go): the planner's backtest
	// --rank-mixture-measured-shape and --rank-mixture-fit-p90-closure; the
	// slo analyzer's v2 learner reads them from its switches
	// (slo.SwitchV2MeasuredShape, slo.SwitchV2FitP90Closure), off from the
	// constructor. The variant does not read them.
	MeasuredShape, FitP90Closure bool
	// KVWaitMean is v2's KV-wait switch (RankMixtureOptions.KVWaitMean):
	// the planner's backtest --rank-mixture-kv-wait-mean, the learner's
	// slo.SwitchV2KVWaitMean, off from the constructor. The variant does not
	// read it.
	KVWaitMean bool
	// PerRequestSlope is v2's per-request slope switch
	// (RankMixtureOptions.PerRequestSlope): the planner's backtest
	// --rank-mixture-per-request-slope, the learner's
	// slo.SwitchV2PerRequestSlope, off from the constructor. The variant
	// does not read it.
	PerRequestSlope bool
	// SlowestPod is v2's slowest-pod switch (RankMixtureOptions.SlowestPod):
	// the planner's backtest --rank-mixture-slowest-pod, the learner's
	// slo.SwitchV2SlowestPod, off from the constructor. The variant does
	// not read it.
	SlowestPod bool
	// Structural is v2's structural TTFT switch (RankMixtureOptions
	// Structural): the planner's backtest --rank-mixture-structural, the
	// learner's slo.SwitchV2Structural, off from the constructor; with it on
	// MeasuredShape, KVWaitMean and PerRequestSlope are not read.
	// StructuralHeld is the costs the fit holds where the window does not
	// identify one (RankMixtureOptions.StructuralHeld): the learner's fit in
	// use; nil holds none. The variant does not read them.
	Structural     bool
	StructuralHeld *StructuralCosts
	// StructuralLevel is v2's switch for the structural TTFT's level with
	// v2's shape (RankMixtureOptions.StructuralLevel): the planner's
	// backtest --rank-mixture-structural-level, the learner's
	// slo.SwitchV2StructuralLevel, off from the constructor. It holds costs
	// by StructuralHeld as Structural does. The variant does not read it.
	StructuralLevel bool
	// ShareLoadCurve prices v2's share profile at the load asked, off the
	// fit window's busiest share against the load per rank
	// (RankMixtureOptions.ShareLoadCurve). v2 only: the variant reads its
	// shares at the load already (SharesAtLoad), and the aggregated model
	// does not read it. The planner's default is
	// DefaultRankMixtureShareLoadCurve; the slo analyzer's v2 learner reads
	// it from its switch (slo.SwitchV2ShareLoadCurve), off from the
	// constructor.
	ShareLoadCurve bool
}

// DefaultPlannerStructuralLevel is the planner's backtest
// RankMixtureSwitches.StructuralLevel for v2 (QueueRankMixture, the P/D
// model), where no other tail switch but SlowestPod is asked for: on,
// provisionally. On the client days' time, load and cross-day folds it
// beat v2 alone on every fold kind, with no p90 read under measured;
// confirmation on two new client days is pending, and it goes back off if
// that fails. It is a backtest default only. The level is a step's measured
// queue, so fleet pricing at another load refuses with it
// (MixtureWindowFit.Price), and the planner's replay
// (learnreplay.PlannerSwitches) and the slo analyzer's constructor leave it
// off: neither the fleets nor the controller price with it (#169).
const DefaultPlannerStructuralLevel = true

// DefaultRankMixtureShareLoadCurve is the planner's
// RankMixtureSwitches.ShareLoadCurve: on, provisional: client CV. On a
// pre-registered cross-validation of three day-long recordings of one P/D
// fleet (time, load and cross-day folds), it priced the mean TTFT within
// 20 % no worse than one profile in every fold kind, read no p90 newly
// under what was measured beyond 0.02, priced no fewer steps, and read
// better on the load folds (the share within 20 % at the median fold 0.958
// against 0.955) and across days (p90 plus p95 misses 0.997 against 1.028).
// One pod count only, so a count the recording did not run is not tested;
// held-out days confirm or reverse it. The controller keeps it off
// (slo.SwitchV2ShareLoadCurve, off from the constructor).
const DefaultRankMixtureShareLoadCurve = true

// DefaultRankMixtureHeldOutFoldSpread is the planner's
// RankMixtureSwitches.HeldOutFoldSpread: on. Off, the held-out mean is
// scored at a spread fitted on the scored steps' own p90s, so it reads
// closer to measured than a model fitted without those steps would.
const DefaultRankMixtureHeldOutFoldSpread = true

// FitWindow is the shortest fit window sw prices from.
func (sw RankMixtureSwitches) FitWindow() time.Duration {
	if sw.MinFitWindow > 0 {
		return sw.MinFitWindow
	}
	return MinSpreadFitWindow
}

// Options is the fit's options sw turns on, with slots the prefill engine's
// max-num-seqs: the backtest's fit, the main view's and the slo analyzer's
// read the same.
func (sw RankMixtureSwitches) Options(slots int) RankMixtureOptions {
	o := RankMixtureOptions{Slots: slots, MinSpreadSpan: sw.FitWindow(),
		SpreadFloor: MinSpread, CleanFitSteps: sw.FitSteps, SharesAtLoad: sw.FitSteps,
		StratifiedMoments: sw.Stratified, KVHold: sw.KVHold, RemainderSpread: sw.RemainderSpread,
		RemainderServer: sw.RemainderServer, CoordinatorParts: sw.CoordinatorParts, MeasuredShape: sw.MeasuredShape,
		FitP90Closure: sw.FitP90Closure,
		KVWaitMean:    sw.KVWaitMean, PerRequestSlope: sw.PerRequestSlope, SlowestPod: sw.SlowestPod,
		Structural: sw.Structural, StructuralHeld: sw.StructuralHeld, StructuralLevel: sw.StructuralLevel,
		ShareLoadCurve: sw.ShareLoadCurve && !sw.NLLine && !sw.Agg}
	if sw.IdentSpread && !sw.NLLine && !sw.Agg {
		o.MinSpreadSpan, o.IdentSpread = 0, true
	}
	if sw.Agg {
		e := sw.Engine
		o.Agg = &e
		o.AggStructural = sw.AggStructural
		o.AggChunked = sw.AggChunked
	}
	return o
}

// Model is the model sw fits.
func (sw RankMixtureSwitches) Model() QueueModel {
	if sw.Agg {
		return QueueRankMixtureAgg
	}
	if sw.NLLine {
		return QueueRankMixtureNLLine
	}
	return QueueRankMixture
}

// RankMixtureFitted is the model fitted on cycles, and its report.
type RankMixtureFitted struct {
	M      RankMixture
	Report RankMixtureReport
}

// FitRankMixtureCycles fits the model on cycles, cut into steps of step:
// each step's inputs pooled over its anchor's measurement window (the
// router's, RouterWindowOf), its mean and p90 the router's at the anchor
// (RouterTTFTOf). A step that is not stationary (MixtureBacklogged) is left
// out: no queue model's steady state is what it measured, and its TTFT would
// pass into the fit as cost. slots is the prefill engine's max-num-seqs (0
// not known). It returns the steps it fitted on.
func FitRankMixtureCycles(cycles []FitCycle, step time.Duration, slots int, sw RankMixtureSwitches) (*RankMixtureFitted, []MixtureStep, error) {
	cycles = sortedByTime(cycles)
	order, anchors := stepAnchors(cycles, step)
	var t mixtureStepTally
	for _, k := range order {
		st, skip, even := mixtureStepAt(cycles, anchors[k])
		if skip == MixtureStepFitted && sw.Agg && sw.AggChunked {
			st.NonStreamed, st.NonStreamedRead, st.RouterBounds = routerMixOf(cycles[anchors[k]].Router)
		}
		t.add(st, skip, even)
	}
	return fitRankMixtureSteps(t, len(order), slots, sw)
}

// MixtureSkip says why a step of a fit window is not fitted on by the rank
// mixture, MixtureStepFitted where it is.
type MixtureSkip uint8

// The steps the rank mixture leaves out, and why.
const (
	// MixtureStepFitted is a step fitted on.
	MixtureStepFitted MixtureSkip = iota
	// MixtureStepUnread is a step whose anchor carries no latency reading,
	// or whose window holds no cycle: left out, and not counted.
	MixtureStepUnread
	// MixtureStepBacklogged is a step that is not stationary
	// (MixtureBacklogged).
	MixtureStepBacklogged
	// MixtureStepNoRouter is a step whose anchor reads no router TTFT
	// (RouterTTFTOf).
	MixtureStepNoRouter
	// MixtureStepNoRanks is a step with no prefill rank's rate.
	MixtureStepNoRanks
)

// mixtureStepAt is the step anchored at cycles[a], cycles in time order, as
// the rank mixture fits it: its inputs pooled over the anchor's measurement
// window (RouterWindowOf), its mean and p90 the router's at the anchor; why
// it is left out where it is; and the ranks recorded with no rate of their
// own at the window's last cycle.
func mixtureStepAt(cycles []FitCycle, a int) (MixtureStep, MixtureSkip, int) {
	if !cycles[a].Latency {
		return MixtureStep{}, MixtureStepUnread, 0
	}
	at := cycles[a].At
	from := at.Add(-time.Duration(RouterWindowOf(cycles[a].Router) * float64(time.Second)))
	window := MixtureCyclesIn(cycles, from, at)
	if len(window) == 0 {
		return MixtureStep{}, MixtureStepUnread, 0
	}
	if MixtureBacklogged(cycles, from, at) != "" {
		return MixtureStep{}, MixtureStepBacklogged, 0
	}
	st := MixtureStepOf(window, at)
	st.Arrival, st.ArrivalKnown = ArrivalIn(cycles, from, at)
	mean, p90, ok := RouterTTFTOf(cycles[a].Router)
	switch {
	case !ok:
		return MixtureStep{}, MixtureStepNoRouter, 0
	case !(st.Rate > 0):
		return MixtureStep{}, MixtureStepNoRanks, 0
	}
	st.RouterMean, st.RouterP90 = mean, p90
	return st, MixtureStepFitted, window[len(window)-1].EvenWithinRows
}

// mixtureStepTally is the steps a window's fit is taken on, in time order,
// each with the ranks of its window's last cycle recorded with no rate of
// their own (evens), and the count of each reason the others were left out
// for. Whether a step's pods are the model's (MixtureStep.Aggregated against
// RankMixtureSwitches.Agg) is the fit's to judge (fitRankMixtureSteps).
type mixtureStepTally struct {
	steps                      []MixtureStep
	evens                      []int
	noRouter, noRanks, backlog int
}

// add files one step of the window, fitted on or left out by skip.
func (t *mixtureStepTally) add(st MixtureStep, skip MixtureSkip, even int) {
	switch skip {
	case MixtureStepFitted:
		t.steps = append(t.steps, st)
		t.evens = append(t.evens, even)
	case MixtureStepBacklogged:
		t.backlog++
	case MixtureStepNoRouter:
		t.noRouter++
	case MixtureStepNoRanks:
		t.noRanks++
	}
}

// fitRankMixtureSteps is FitRankMixtureCycles on the steps t tallied, of a
// window cut into buckets steps.
func fitRankMixtureSteps(t mixtureStepTally, buckets, slots int, sw RankMixtureSwitches) (*RankMixtureFitted, []MixtureStep, error) {
	noRouter, noRanks, backlog := t.noRouter, t.noRanks, t.backlog
	steps := make([]MixtureStep, 0, len(t.steps))
	even, mismatch := 0, 0
	for i, st := range t.steps {
		if st.Aggregated != sw.Agg {
			mismatch++
			continue
		}
		steps = append(steps, st)
		even = max(even, t.evens[i])
	}
	if len(steps) == 0 && mismatch > 0 {
		if sw.Agg {
			return nil, nil, fmt.Errorf("the experimental TTFT model %s prices an aggregated fleet: the fit window's %d steps are "+
				"a prefill pool's", sw.Model(), mismatch)
		}
		return nil, nil, fmt.Errorf("the experimental TTFT model %s prices a prefill pool: the fit window's %d steps are an "+
			"aggregated fleet's (ttftModel %s prices it)", sw.Model(), mismatch, QueueRankMixtureAgg)
	}
	if len(steps) == 0 {
		return nil, nil, fmt.Errorf("the experimental TTFT model %s fits against the router's measured TTFT mean and p90 and the prefill "+
			"ranks' own rates on stationary steps: of the fit window's %d steps, %d read no router TTFT, %d no prefill rank's rate "+
			"and %d were not stationary", sw.Model(), buckets, noRouter, noRanks, backlog)
	}
	fitter := FitRankMixture
	switch {
	case sw.Agg:
		fitter = FitRankMixtureAgg
	case sw.NLLine:
		fitter = FitRankMixtureNL
	}
	m, diag, err := fitter(steps, sw.Options(slots))
	if err != nil {
		return nil, nil, fmt.Errorf("the experimental TTFT model %s did not fit: %w", sw.Model(), err)
	}
	r := RankMixtureReport{Model: string(sw.Model()), Experimental: true, Assumed: m.Assumed(), S0: m.S0, V: m.V,
		ServiceProportional: m.ServiceProportional, Shares: m.Shares, ShareCV: diag.ShareCV, EvenWithinRows: even, A0: m.A0,
		Beta: m.Beta, BetaOverhead: m.BetaOverhead, BetaDecode: m.BetaDecode, BetaRemainder: m.BetaRemainder,
		BetaUnidentified: m.BetaUnidentified, Spread: m.Spread, FoldSpread: diag.FoldSpread, SpreadAtBound: diag.SpreadAtBound,
		SpreadDefaulted: diag.SpreadDefaulted, SpreadFloored: diag.SpreadFloored, FitP90: diag.FitP90, FitSteps: diag.Steps,
		Slots: slots, FitStepsBacklogged: backlog, Queue: string(QueueLimitedProcessorSharing), Stratified: sw.Stratified,
		Aggregated: m.aggReport()}
	if sw.Agg {
		// K is the flags' where read, else selected on the fit window.
		r.Slots, slots = m.Slots, m.Slots
	}
	if sw.MinFitWindow > 0 {
		r.fitWindow, r.MinFitWindow = sw.MinFitWindow, sw.MinFitWindow.String()
		r.ShortFitWindow = !diag.SpreadDefaulted && diag.Span < MinSpreadFitWindow
	}
	if sw.IdentSpread && !sw.NLLine {
		r.IdentSpread, r.SpreadUnidentified, r.span = true, diag.SpreadUnidentified, diag.Span
		r.ShortFitWindow = diag.Span < MinSpreadFitWindow
		for _, st := range steps {
			r.FitTopRate = max(r.FitTopRate, st.Rate)
		}
	}
	if c := m.ShareCurve; c.Rows > 0 || c.Refused != "" {
		r.ShareLoadCurve = &RankMixtureShareCurve{C: c.C, K: c.K, ULo: c.ULo, UHi: c.UHi, Rows: c.Rows, Refused: c.Refused}
	}
	if slots <= 0 {
		r.Queue = string(QueueProcessorSharing)
	}
	r.tail(m, diag)
	r.KVWaitMean = sw.KVWaitMean && !sw.NLLine && !sw.Agg && m.KV.Known
	if r.FoldSpread == nil {
		r.FoldSpread = []float64{}
	}
	if m.KV.Known {
		r.KV = &RankMixtureKV{P0: m.KV.P0, P1: m.KV.P1, M0: m.KV.M0, M1: m.KV.M1, RhoLo: m.KV.RhoLo, RhoHi: m.KV.RhoHi,
			RhoHold: m.KV.RhoHold}
	}
	if p := m.Parts; p != nil {
		r.FitMean = diag.FitMean
		r.ZParts = &RankMixtureZParts{OverheadA: p.Overhead.A, OverheadB: p.Overhead.B, DecodeA: p.Decode.A, DecodeB: p.Decode.B,
			RemainderA: p.Remainder.A, RemainderB: p.Remainder.B, OverheadSigma: p.Overhead.Sigma, DecodeSigma: p.Decode.Sigma}
		r.ZParts.remainderShape(p.Remainder)
		r.ZParts.remainderServer(m)
		r.ZParts.Coordinator = p.Coordinator.report()
	}
	return &RankMixtureFitted{M: m, Report: r}, steps, nil
}

// AbstainedRankMixture is the model abstaining for why.
func AbstainedRankMixture(why string) *RankMixtureFitted {
	return &RankMixtureFitted{Report: RankMixtureReport{Model: string(QueueRankMixture), Experimental: true, Abstained: why,
		Shares: []float64{}, FoldSpread: []float64{}}}
}

// Identified is rq, abstaining where an identifiability check fails: the
// model prices only what its inputs identify.
//
// Two of the checks are on the calibration itself. The spread solves an
// equation, the folds' median p90 ratio equal to 1, by bisection over
// [0, MaxSpread]; a spread, pooled or one fold's, that ends at the upper
// bound has not solved it, and is the bound, not an estimate; it abstains,
// but under the identifiability rule (IdentSpread) the spread is then priced
// at 1 and flagged (SpreadUnidentified), and it does not. A0 is refitted
// at each spread to hold the mean, so a spread that grows moves A0 down by as
// much as it moves the mean of Z up. A0 is Z at a prompt of no tokens, a
// time: a negative A0 is that counterweight, not a location.
func (rq *RankMixtureFitted) Identified() *RankMixtureFitted {
	switch rq.Report.Model {
	case string(QueueRankMixtureNLLine):
		return rq.identifiedNL()
	case string(QueueRankMixtureAgg):
		return rq.identifiedAgg()
	}
	if rq.Report.Structural != nil {
		return rq.identifiedStructural()
	}
	r := rq.Report
	var why []string
	if len(r.BetaUnidentified) > 0 {
		why = append(why, "prompt slope not identified ("+strings.Join(r.BetaUnidentified, ", ")+")")
	}
	if r.SpreadDefaulted {
		why = append(why, fmt.Sprintf("spread not calibrated (fit window under %s)", r.Window()))
	}
	if !r.SpreadUnidentified && spreadUnsolved(r.Spread, false, r.FoldSpread) {
		why = append(why, fmt.Sprintf("spread not identified (a self-check fold's p90 ratio does not reach 1 at any spread up to %g)",
			MaxSpread))
	}
	if r.A0 < 0 {
		why = append(why, fmt.Sprintf("non-queue constant negative (a0 %.3g s)", r.A0))
	}
	if r.ServiceProportional {
		why = append(why, "prefill service line not identified (one prompt length)")
	}
	if r.EvenWithinRows > 0 {
		why = append(why, "the prefill ranks' own rates not recorded")
	}
	if r.Slots <= 0 {
		why = append(why, "the prefill engine's max-num-seqs not read")
	}
	if len(why) == 0 {
		return rq
	}
	rq.Report.Abstained = strings.Join(why, "; ")
	return rq
}

// identifiedNL is Identified for the variant QueueRankMixtureNLLine. Its Z
// is measured, not calibrated, so v2's checks on the spread and on A0 do not
// apply (A0 is a sum of non-negative intercepts); in their place the fit
// window must price its own router mean within [MinNLFitMean, MaxNLFitMean]
// of measured and its own p90 within [MinNLFitP90, MaxNLFitMean], since
// nothing was calibrated to either: a model that misses the window it was
// fitted on is not extrapolated from it.
func (rq *RankMixtureFitted) identifiedNL() *RankMixtureFitted {
	r := rq.Report
	var why []string
	if r.ServiceProportional {
		why = append(why, "prefill service not identified (one prompt length)")
	}
	if r.EvenWithinRows > 0 {
		why = append(why, "the prefill ranks' own rates not recorded")
	}
	if r.Slots <= 0 {
		why = append(why, "the prefill engine's max-num-seqs not read")
	}
	if r.SpreadDefaulted {
		why = append(why, fmt.Sprintf("fit window under %s: too short for its own checks", r.Window()))
	}
	if !(r.FitMean >= MinNLFitMean && r.FitMean <= MaxNLFitMean) {
		why = append(why, fmt.Sprintf("the fit window's own mean not priced (median ratio %.3g, outside %g-%g)",
			r.FitMean, MinNLFitMean, MaxNLFitMean))
	}
	if !(r.FitP90 >= MinNLFitP90 && r.FitP90 <= MaxNLFitMean) {
		why = append(why, fmt.Sprintf("the fit window's own p90 not priced (median ratio %.3g, outside %g-%g)",
			r.FitP90, MinNLFitP90, MaxNLFitMean))
	}
	if len(why) == 0 {
		return rq
	}
	rq.Report.Abstained = strings.Join(why, "; ")
	return rq
}

// identifiedStructural is Identified for the structural TTFT. Its costs are
// gated one by one on their n_eff, and a step that needs a cost not known is
// refused on its own (StructuralTTFT.levelOf), so v2's checks on Beta, the
// spread, A0 and the service line do not apply; nor do the ranks' own rates
// or K, which no term of it reads. The shortest fit window holds as for v2:
// under it the model abstains.
func (rq *RankMixtureFitted) identifiedStructural() *RankMixtureFitted {
	if rq.Report.SpreadDefaulted {
		rq.Report.Abstained = fmt.Sprintf("fit window under %s: too short for its own checks", rq.Report.Window())
	}
	return rq
}

// MixtureWindowFit is the model fitted on a window of cycles for pricing at
// any load, as the capacity planner's main view prices it and the slo
// analyzer prices its current load.
type MixtureWindowFit struct {
	// Fitted is the fit, Identified; its Report.Abstained says why it
	// prices nothing, "" where it prices.
	Fitted *RankMixtureFitted
	// Steps is the steps fitted on; Pooled the window's cycles pooled into
	// one step: the computed-token and prompt histograms every rate is
	// priced at; Top the highest step rate fitted, requests a second.
	Steps  []MixtureStep
	Pooled MixtureStep
	Top    float64
	// HeldOut is the model's mean TTFT scored on the window's self-check
	// folds (RankMixtureHeldOut); zero Steps where nothing was scored.
	HeldOut HeldOutScore
	// FitErr is why the fit itself failed, nil where it fitted (and may
	// still abstain on an identifiability check).
	FitErr error
}

// Abstained is why the fit prices nothing, "" where it prices.
func (w MixtureWindowFit) Abstained() string {
	if w.Fitted == nil {
		return "not fitted"
	}
	return w.Fitted.Report.Abstained
}

// FitMixtureWindow fits the model sw names on cycles, cut into steps of
// step, with the prefill engine's max-num-seqs slots, and scores it on its
// self-check folds at tolerance (RankMixtureNLHeldOut for the variant,
// RankMixtureHeldOutFoldSpread with sw.HeldOutFoldSpread, RankMixtureHeldOut
// otherwise). A fit that fails, or fails an
// identifiability check, abstains.
func FitMixtureWindow(cycles []FitCycle, step time.Duration, slots int, tolerance float64, sw RankMixtureSwitches) MixtureWindowFit {
	rq, steps, err := FitRankMixtureCycles(cycles, step, slots, sw)
	return mixtureWindowOf(rq, steps, err, func() MixtureStep {
		sorted := sortedByTime(cycles)
		first, last := sorted[0].At, sorted[len(sorted)-1].At
		return MixtureStepOf(MixtureCyclesIn(cycles, first.Add(-time.Nanosecond), last), last)
	}, sw, tolerance)
}

// mixtureWindowOf is the window fit of the fit rq on steps (err why it did
// not fit), its every rate priced at the window pooled (pooled, read only
// where the fit prices).
func mixtureWindowOf(rq *RankMixtureFitted, steps []MixtureStep, err error, pooled func() MixtureStep, sw RankMixtureSwitches,
	tolerance float64) MixtureWindowFit {
	if err != nil {
		return MixtureWindowFit{Fitted: AbstainedRankMixture(err.Error()), FitErr: err}
	}
	w := MixtureWindowFit{Fitted: rq.Identified(), Steps: steps}
	if w.Fitted.Report.Abstained != "" {
		return w
	}
	for _, st := range steps {
		w.Top = max(w.Top, st.Rate)
	}
	w.Pooled = pooled()
	w.HeldOut = mixtureHeldOut(steps, rq, sw, tolerance)
	return w
}

// mixtureHeldOut is the held-out score FitMixtureWindow reads for the fit
// rq of steps under sw: the NL line's own folds (QueueRankMixtureNLLine),
// the folds' own spread (HeldOutFoldSpread) where the window's spread was
// calibrated, and otherwise the folds at the window's spread.
func mixtureHeldOut(steps []MixtureStep, rq *RankMixtureFitted, sw RankMixtureSwitches, tolerance float64) HeldOutScore {
	o := sw.Options(rq.M.Slots)
	switch {
	case sw.Agg:
		return RankMixtureAggHeldOut(steps, o, tolerance)
	case sw.NLLine:
		return RankMixtureNLHeldOut(steps, o, tolerance)
	case sw.Structural || sw.StructuralLevel:
		return RankMixtureStructuralHeldOut(steps, o, tolerance)
	case sw.HeldOutFoldSpread:
		calibrated := !o.NoSpread && rq.M.Beta > 0 && !rq.Report.SpreadDefaulted
		return RankMixtureHeldOutFoldSpread(steps, o, rq.M.Spread, calibrated, tolerance)
	default:
		return RankMixtureHeldOut(steps, o, rq.M.Spread, tolerance)
	}
}

// Price is the model's TTFT at rate requests a second over the fleet it was
// fitted at scaled by scale (the fitted prefill replicas over the priced
// fleet's), at the pooled window: the mean and each quantile of qs, from
// one set of draws. ok is false where the model abstained or refused the
// rate.
func (w MixtureWindowFit) Price(rate, scale float64, qs ...float64) (mean float64, quantiles []float64, ok bool) {
	if w.Abstained() != "" {
		return 0, nil, false
	}
	m := w.Fitted.M.atStep(w.Pooled)
	d, u := m.Draws(rate*scale, w.Pooled.Computed, w.Pooled.Prompt, DefaultMixtureDraws)
	if u != nil {
		return 0, nil, false
	}
	// The aggregated chunked form reads its percentiles off the router
	// histogram's bounds; any other model is DrawStats's.
	f := m.AggChunkedStats(d, qs...)
	mean, quantiles = f.Mean, f.Quantiles
	if !Finite(mean) {
		return 0, nil, false
	}
	for _, v := range quantiles {
		if !Finite(v) {
			return 0, nil, false
		}
	}
	return mean, quantiles, true
}

// tail sets r's tail switches' fields (rank_mixture_tail.go) from m and
// diag; each is absent where its switch is off.
func (r *RankMixtureReport) tail(m RankMixture, diag RankMixtureFit) {
	if m.Shape != nil && m.Parts == nil {
		r.MeasuredShape, r.ShapeScale = true, m.ShapeScale
	}
	if f := diag.PerRequestSlope; f != nil && m.PerRequestSlopeOn && m.Parts == nil {
		r.PerRequestSlope, r.ShapeScale = true, m.ShapeScale
		r.PerRequestSlopeValue, r.PerRequestSlopeBetween, r.PerRequestSlopeMeasured = f.Slope, f.Between, f.Measured
		r.PerRequestSlopeUncached, r.PerRequestSlopeAtBound, r.PerRequestSlopeOff = f.Uncached, f.AtBound, f.Off
	}
	if f := diag.SlowestPod; f != nil && m.Parts == nil {
		r.SlowestPod, r.SlowestPodExcess, r.SlowestPodOff = m.SlowestPodOn, f.Excess, f.Off
	}
	if c := diag.Closure; c != nil {
		r.FitP90Closure, r.FitP90Before, r.A0Floor = true, c.FitP90Before, c.A0Floor
		r.A0Floored, r.A0FloorAboveMean, r.ShapeScaleAtBound = c.A0Floored, c.A0FloorAboveMean, c.ScaleAtBound
	}
	if s, f := m.Structural, diag.Structural; s != nil && f != nil {
		r.Structural = structuralReportOf(*s, *f, diag.FitMean)
		r.ShapeScale = m.ShapeScale
		r.Queue = structuralQueue
	}
	if s, f := m.StructuralLevel, diag.Structural; s != nil && f != nil {
		r.StructuralLevel = structuralReportOf(*s, *f, diag.LevelFitMean)
	}
}

// structuralQueue is the report's Queue for the structural TTFT: the step's
// measured engine queue, no queue model.
const structuralQueue = "measured"

// RankMixtureStructuralReport is the structural TTFT's fit, as the report carries
// it (RankMixtureSwitches.Structural): Fixed the fixed latency, seconds; Hop
// the fit window's median router hop, seconds, priced on a step that
// records none; each tier's cost; the pod rows and steps the within-step
// regression read (Rows, Steps), and the fit steps F was read on
// (FixedFrom); FitMean the fit window's median ratio of the priced mean to
// the router's.
type RankMixtureStructuralReport struct {
	Fixed        float64              `json:"fixed"`
	Hop          float64              `json:"hop"`
	Uncached     RankMixtureTokenCost `json:"uncached"`
	DeviceCached RankMixtureTokenCost `json:"deviceCached"`
	HostCached   RankMixtureTokenCost `json:"hostCached"`
	Rows         int                  `json:"rows"`
	Steps        int                  `json:"steps"`
	FixedFrom    int                  `json:"fixedFrom"`
	FitMean      float64              `json:"fitMean"`
}

// RankMixtureTokenCost is one token tier's cost in the structural TTFT:
// Cost its seconds a token, NEff its n_eff over the fit window, Fitted that
// it was fitted (n_eff at least MinStructuralNEff), Held that it was held at
// the previous value, and Off why it is neither ("" where it is one).
type RankMixtureTokenCost struct {
	Cost   float64 `json:"cost"`
	NEff   float64 `json:"nEff"`
	Fitted bool    `json:"fitted,omitempty"`
	Held   bool    `json:"held,omitempty"`
	Off    string  `json:"off,omitempty"`
}

// structuralReportOf is s and its fit f as the report carries them.
func structuralReportOf(s StructuralTTFT, f StructuralFit, fitMean float64) *RankMixtureStructuralReport {
	c := func(j int) RankMixtureTokenCost {
		return RankMixtureTokenCost{Cost: s.Costs.Cost[j], NEff: f.NEff[j], Fitted: f.Fitted[j], Held: s.Held[j], Off: s.Off[j]}
	}
	return &RankMixtureStructuralReport{Fixed: s.Fixed, Hop: s.Hop, Uncached: c(TierUncached), DeviceCached: c(TierDevice),
		HostCached: c(TierHost), Rows: f.Rows, Steps: f.Steps, FixedFrom: f.FixedFrom, FitMean: fitMean}
}

// held says a cost was held at its previous value.
func (s RankMixtureStructuralReport) held() bool {
	return s.Uncached.Held || s.DeviceCached.Held || s.HostCached.Held
}
