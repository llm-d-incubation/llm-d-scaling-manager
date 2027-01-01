package prefill

import (
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/settle"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/settle/settlerow"
)

// SteadyFor is how long a replica must have been settled before its rows are
// admitted: the settle tracker's start, a return of load after an idle run,
// or a Ready row after one that was not, at least this long ago. The one-
// minute rates the rows carry cover a replica's warm-up for about that long,
// as for the ITL line (itl.DefaultSteadyFor).
const SteadyFor = 2 * time.Minute

// MaxPromptDrift is how far, relatively, a replica's effective prompt length
// may have moved within SteadyFor and its row still be steady for the fit of
// a: the steady gate.
const MaxPromptDrift = 0.10

// SampleSpacing is the spacing of the samples kept per replica. The rows are
// one-minute rates read every cycle, so two rows inside a minute share most
// of their window: a row within SampleSpacing of the replica's last sample
// rewrites it instead of adding one, as mu's samples do.
const SampleSpacing = time.Minute

// Retention is how long a sample is kept, and how long a key or a replica
// with no row is remembered.
const Retention = 6 * time.Hour

// maxSamples bounds a replica's samples whatever the cycle interval: six
// hours at one a minute.
const maxSamples = 360

// idleRows is how many idle rows make a return of load a settle, as for the
// ITL line.
const idleRows = 2

// Source is where V_P came from, in the order the TTFT page ranks them.
type Source string

const (
	// SourceBusyMinutes is the median computed-token rate over the last
	// BusyWindow's minutes in which the pod's queue was above zero on every
	// sample, its KV was not full and decode was not back-pressuring it. It
	// reads at or below V_P, at it when the pod truly ran flat out; a
	// data-parallel pod is flagged a lower bound (DataParallelRanks).
	SourceBusyMinutes Source = "busy-minutes"
	// SourcePeakUnderQueue is the highest computed-token rate sustained over
	// PeakRun minutes in each of which the pod held a queue on some sample. A
	// lower bound.
	SourcePeakUnderQueue Source = "peak-under-queue"
	// SourceBackPressureBound is the saturation analyzer's prefill lower-bound
	// window (prefill_bound.go). A lower bound.
	SourceBackPressureBound Source = "back-pressure-bound"
	// SourceServedPeak is the highest computed-token rate any pod sustained
	// over PeakRun minutes, queued or not, taken where no source above has
	// a reading (Cycle.VPServedUnqueued). A pod never computes faster than
	// V_P, so it is a lower bound (NeverQueued); with no queue it cannot
	// tell capacity from the offered load, so it is only that.
	SourceServedPeak Source = "served-peak"
)

// Refusal is why a figure was not learned.
type Refusal string

const (
	// NoPrefillCapacity is V_P with no source that cannot over-state it.
	NoPrefillCapacity Refusal = "NoPrefillCapacity"
	// SGLangRefused is V_P on SGLang, which publishes no per-stage computed-
	// token series (sgl-project/sglang#14303).
	SGLangRefused Refusal = "SGLangNoComputedTokens"
	// AggregatedRefused is a on an aggregated pod: its service time includes
	// decode, so the service time is not the prefill time.
	AggregatedRefused Refusal = "AggregatedServiceTimeIncludesDecode"
	// TooFewLowLoadMinutes is a with fewer than MinFixedSamples low-load
	// minutes.
	TooFewLowLoadMinutes Refusal = "TooFewLowLoadMinutes"
	// NoPromptSpread is a whose low-load minutes do not span MinPromptSpread
	// in prompt length with two minutes at each end, so the fixed cost and
	// the per-token cost cannot be told apart.
	NoPromptSpread Refusal = "NoPromptSpread"
	// NoPromptVariance is a fit whose low-load minutes all read one prompt
	// length, so no line can be drawn through them.
	NoPromptVariance Refusal = "NoPromptVariance"
	// NonPositiveSlope is a low-load fit whose per-token cost is not above
	// zero.
	NonPositiveSlope Refusal = "NonPositiveSlope"
	// NonPositiveIntercept is a low-load fit whose fixed cost is not above
	// zero.
	NonPositiveIntercept Refusal = "NonPositiveIntercept"
	// NoShortPrompts is a low-load fit whose shortest prompts are longer
	// than MaxAShortestPrompt, so its intercept is an extrapolation that
	// reads low (Estimate.AExtrapolated).
	NoShortPrompts Refusal = "NoShortPrompts"
	// AUncertain is a curve whose intercept's standard error is above
	// MaxAInterceptRelSE of it: a positive intercept noise could have put
	// at zero.
	AUncertain Refusal = "AUncertain"
	// OnePod is f on a variant with fewer than two prefill pods: there is no
	// share to compare.
	OnePod Refusal = "OnePod"
	// NoComputedTokens is f with no computed-token rate to share out.
	NoComputedTokens Refusal = "NoComputedTokens"
	// TooFewImbalanceMinutes is f with fewer than MinImbalanceMinutes minutes
	// carrying MinRequestsPerPodMinute requests per pod.
	TooFewImbalanceMinutes Refusal = "TooFewImbalanceMinutes"
)

// BoundReason is why a V_P from busy minutes is a lower bound.
type BoundReason string

// DataParallelRanks is busy minutes of which some came from a pod with more
// than one data-parallel rank: its queue minimum is the ranks' least summed,
// so the pod held work every sample of the minute but one rank may have
// idled, and the minute reads under the pod's capacity.
//
// One such minute flags the whole median, however many single-rank minutes
// stand beside it: the median cannot say which minutes it rests on, and
// for an observe-only signal flagging too often under-promises, the
// conservative side.
const DataParallelRanks BoundReason = "DataParallelRanks"

// NeverQueued is a V_P from the served peak alone (SourceServedPeak): no
// pod held a capacity queue long enough for a queued source, so V_P is
// only known to be at least what a pod was seen to compute.
const NeverQueued BoundReason = "NeverQueued"

// Row refusals, counted per cycle in Estimate.Refused.
const (
	rowNotReady = "not-ready"
	rowBridge   = "bridge"
	rowSettling = "settling"
)

// Bound is the saturation analyzer's back-pressure bound for the variant:
// the max computed-token rate of its prefill lower-bound window, and how many
// spaced readings the window holds. Zero when the bound is off or empty.
type Bound struct {
	Tokens  float64
	Samples int
}

// Settle is the settle tracker a replica's settle is read from, and the
// tracker's name for the model (the engine's namespaced key).
type Settle struct {
	View  settle.View
	Model string
}

// Cycle is one cycle of one variant's prefill rows.
type Cycle struct {
	// Key names the variant's state: its rows, from cycle to cycle, are
	// one key's. It must change with anything V_P is a property of, the
	// engine arguments included: V_P is a max over Retention, so a key that
	// outlives a change keeps the old engine's peak (the saturation analyzer
	// names it in prefillObserveKey).
	Key string
	// Engine is the inference engine the variant runs; empty when unknown.
	Engine inferenceengine.Engine
	// Disaggregated says the pods are the prefill role of a P/D split, where
	// the service time is the prefill time. False on an aggregated pod.
	Disaggregated bool
	// Rows is the variant's rows this cycle.
	Rows []domain.ReplicaMetrics
	// QueueMin is, per pod, the least waiting count over the minute
	// (min_over_time of num_requests_waiting), where one was read: the rows'
	// domain.ReplicaMetrics.QueueMin, by QueueMins. A pod it does not name
	// has no busy minute this cycle.
	QueueMin map[string]float64
	// KVFull names the pods whose KV cache was full this cycle (the
	// saturation analyzer's kvFull at the policy's KV threshold). A full
	// prefill pod can hold a queue it cannot schedule, so its minute is not
	// busy whatever its queue minimum.
	KVFull map[string]bool
	// DownstreamSaturated says decode is back-pressuring prefill this cycle:
	// the test computeK2 applies (k2ReasonObsDownstream).
	DownstreamSaturated bool
	// RouterHeld says the router's flow-control queue held requests of the
	// model this cycle (domain.AnalyzerInput.SchedulerQueue above zero).
	// Flow control moves the wait from the engine to the router: the gate
	// keeps a pod's in-flight count low, so a prefill pod serving flat out
	// behind a held queue reads no waiting request of its own. A minute the
	// router held is queued for V_P's peak under a queue (a lower bound, as
	// any peak under a queue is), and not busy: a busy minute needs the
	// engine's own least waiting count above zero (QueueMin).
	RouterHeld bool
	// Bound is the saturation analyzer's back-pressure bound.
	Bound Bound
	// Settle is the settle tracker; nil admits every Ready replica as
	// settled (a caller with no tracker, a test).
	Settle *Settle
	// ALineOnly fits a from the straight line alone, as P1 shipped: the
	// quadratic off (saturation.SwitchPrefillAQuadratic).
	ALineOnly bool
	// ALowLoadPerRank reads a row's occupancy for the low-load test per
	// engine rank: the row's request rate times its service time, over
	// domain.ReplicaMetrics.Ranks. A row of an LWS group or a data-parallel
	// pod sums its engines' requests, so the whole row reads the engines'
	// occupancies summed, and four engines at 0.08 each read 0.32 and are
	// refused. Off, the row is read whole, as P1 shipped
	// (saturation.SwitchPrefillALowLoadPerRank).
	ALowLoadPerRank bool
	// AFromTiming fits a from the engine's prefill timing where the
	// low-load fit has too few minutes (timing.go;
	// saturation.SwitchPrefillAEngineTiming).
	AFromTiming bool
	// QueueByCapacity reads a row as queued, for V_P's busy minutes and its
	// peak under a queue, by the part of its waiting count that waits for
	// scheduling capacity (domain.ReplicaMetrics.CapacityQueueLength) where
	// the engine publishes it, not by the whole count; by that part's least
	// over the minute (domain.ReplicaMetrics.CapacityQueueMin) where the key
	// reads it, not its peak (queuePeak, leastOf, keyState.queued;
	// saturation.SwitchPrefillQueueByCapacity).
	QueueByCapacity bool
	// FBusyMinutes takes f, and f at each pod count, from the busiest
	// minutes only (busiestMinutes), not from every minute
	// (saturation.SwitchPrefillFBusyMinutes).
	FBusyMinutes bool
	// FLoadCurve fits f against the load at each pod count
	// (Estimate.FCurveByPods, fLoadCurves;
	// saturation.SwitchPrefillFLoadCurve).
	FLoadCurve bool
	// FPooledMinutes pools consecutive minutes under MinRequestsPerPodMinute
	// requests a pod until they carry it, so a fleet of long prompts learns f
	// (imbalance_pool.go; saturation.SwitchPrefillFPooledMinutes).
	FPooledMinutes bool
	// VPFloorServed raises a lower-bound V_P to the highest computed-token
	// rate a pod was seen to sustain, queued or not (Estimate.floorAtServed;
	// saturation.SwitchPrefillVPFloorServed).
	VPFloorServed bool
	// VPServedUnqueued takes the served peak as a lower-bound V_P where no
	// other source has a reading (SourceServedPeak, NeverQueued), in place
	// of NoPrefillCapacity (saturation.SwitchPrefillVPServedUnqueued).
	VPServedUnqueued bool
	// VPWindowBest takes the best peak under a queue the key read since its
	// first cycle, where the samples kept (Retention) hold a lower one or
	// none (Estimate.VPLearnedAt; saturation.SwitchPrefillVPWindowBest): a
	// replay of a recording reads its whole window, where the controller
	// ages a reading out.
	VPWindowBest bool
	// VPOccupancyPlateau reads V_P from the plateau of the served computed
	// tokens against the prefill occupancy where V_P is refused for want of
	// a queue or is a lower bound under it (plateau.go;
	// saturation.SwitchPrefillVPOccupancyPlateau).
	VPOccupancyPlateau bool
	// VPPromptCoverage records the prompt lengths the minutes V_P rests on
	// cover (Estimate.VPPromptLow, VPPromptHigh), so a price at a prompt
	// outside them is flagged out of region and prices no TTFT
	// (whatif.Prefill.VPPromptLow; saturation.SwitchPrefillVPPromptCoverage).
	VPPromptCoverage bool
	// VPLoneRate reads V_P from light load, the lone rate: one request's
	// computed tokens over its prefill time at under LoneMaxOccupancy
	// requests in prefill per engine, at the prompt the cycle's rows carry,
	// where V_P is refused for want of a queue or is a lower bound
	// (lonerate.go; saturation.SwitchPrefillVPLoneRate).
	VPLoneRate bool
	// VPServiceLine reads V_P from the prefill service line: the engine's
	// prefill time, inverted for processor sharing, against its computed
	// tokens a request, S(x) = s0 + x/V, priced with s0 in the capacity at
	// the minutes' mean computed prompt, where V_P is refused for want of a
	// queue or is the served peak of a fleet that never queued, under it
	// (serviceline.go;
	// saturation.SwitchPrefillVPServiceLine).
	VPServiceLine bool
	// ALowLoadByRate reads a minute as low load, for the fit of a, by its
	// request rate against its prompt cluster's service time
	// (lowLoadByRate), not against its own: a minute whose prefill ran slow
	// is not cut for it (saturation.SwitchPrefillALowLoadByRate).
	ALowLoadByRate bool
	// AMedianOverhead adds the median overhead (AvgTTFT - AvgServiceTime) of
	// the low-load minutes to a, not the least
	// (saturation.SwitchPrefillAMedianOverhead).
	AMedianOverhead bool
	// LawShortGate reads the TTFT fallback's law, and only it, from
	// MinLawMinutesShort timed minutes, and from minutes of one prompt size
	// (law.go; saturation.SwitchPrefillLawShortGate).
	LawShortGate bool
	// Now is the cycle's time.
	Now time.Time
}

// Estimate is what one key has learned, after a cycle.
type Estimate struct {
	// VP is the prefill capacity in computed tokens/s, zero when refused;
	// VPSource where it came from and VPRefused why there is none.
	// VPSamples is how many minutes (or bound readings) it rests on.
	//
	// VPLowerBound says the source is a lower bound (sources 2 and 3, and
	// busy minutes of a data-parallel pod): the true V_P is at or above VP.
	// For the peak under a queue it is a bound only up to the noise of a
	// one-minute rate(): the peak is the max of many runs' least minutes,
	// so it can read above V_P by about that noise (capacity.go). The name
	// is kept, not softened, because the direction is what a reader acts
	// on: a lower bound under-promises, and the noise is a stated limit of
	// it, not a different kind of figure.
	VP           float64
	VPSource     Source
	VPLowerBound bool
	// VPLowerBoundReason says why busy minutes are a lower bound
	// (DataParallelRanks), or that V_P is the served peak alone
	// (NeverQueued). Empty otherwise: sources 2 and 3 are bounds by their
	// source, and single-rank busy minutes are not one.
	VPLowerBoundReason BoundReason
	VPRefused          Refusal
	VPSamples          int
	// VPServedPeak is the highest computed-token rate any pod sustained over
	// PeakRun minutes, queued or not, read beside a lower-bound V_P; zero
	// otherwise.
	VPServedPeak float64
	// VPFlooredAtServed says V_P is VPServedPeak, raised to it from a lower
	// source (Cycle.VPFloorServed): VPSamples is then PeakRun and
	// VPPromptTokens, VPWholePromptTokens and VPPromptHitRate the peak's, while VPSource and VPLowerBoundReason still
	// name the source that made V_P a lower bound.
	VPFlooredAtServed bool
	// VPLearnedAt is the last minute of the peak under a queue V_P rests on
	// where that peak is older than the samples kept (Cycle.VPWindowBest),
	// zero otherwise.
	VPLearnedAt time.Time
	// VPPlateau is the occupancy plateau's level (plateau.go), read with
	// Cycle.VPOccupancyPlateau, whether or not V_P is taken from it; zero
	// with no occupancy bin at or over PlateauMinOccupancy. VPPlateauFlat
	// says the curve flattened by the rule there, so the level is V_P, not a
	// lower bound. VPPlateauMinutes is the minutes of the plateau's run,
	// VPPlateauSpan the occupancy it spans, and VPPlateauMaxOccupancy the
	// highest occupancy a counted bin's minute reached.
	VPPlateau             float64
	VPPlateauFlat         bool
	VPPlateauMinutes      int
	VPPlateauSpan         float64
	VPPlateauMaxOccupancy float64
	// VPLone is the lone rate (lonerate.go), read with Cycle.VPLoneRate,
	// whether or not V_P is taken from it; zero with fewer than
	// MinLoneMinutes lone minutes at the prompt priced. VPLoneMinutes is how
	// many such minutes were read, and VPLoneIsVP says the served peak is at
	// most LoneServedTolerance over the lone rate, so it is V_P, not a lower
	// bound.
	VPLone        float64
	VPLoneMinutes int
	VPLoneIsVP    bool
	// VPLine is V_P from the service line (serviceline.go), read with
	// Cycle.VPServiceLine, whether or not V_P is taken from it; zero where
	// the line is refused (VPLineRefused). VPLineS0 and VPLineSlope are its
	// intercept, seconds, and slope, seconds a computed token on one engine,
	// and VPLineMinutes how many timed minutes it read.
	VPLine        float64
	VPLineS0      float64
	VPLineSlope   float64
	VPLineMinutes int
	VPLineRefused Refusal
	// Law is the TTFT fallback's per-rank request-time law (law.go), read
	// wherever the timed minutes are kept (Cycle.AFromTiming or
	// Cycle.VPServiceLine) on a P/D prefill pod; nil where they are not.
	// Nothing but the TTFT fallback reads it.
	Law *Law
	// VPQueuedMinutes, VPLongestQueuedRun and VPBusyMinutes say why V_P was
	// refused or where it stands: the samples kept that held a queue on
	// some sample, the longest run of them (a peak needs PeakRun), and the
	// busy minutes (which need Cycle.QueueMin; V_P from them needs
	// MinBusyMinutes). Read over every replica of the key.
	//
	// They are read over different windows: the queued minutes over every
	// sample kept (Retention), as the peak is; the busy minutes over the
	// last BusyWindow only. So a busy-minute count above the queued count
	// is impossible, but the two are not a ratio, and nothing compares them:
	// the only reader is the saturation analyzer's log line.
	VPQueuedMinutes    int
	VPLongestQueuedRun int
	VPBusyMinutes      int
	// VPQueueUnknownMinutes is how many of the samples kept, with a rate
	// read, were no evidence about the queue (keyState.queued): the
	// capacity part's least unread while the key reads it, or its query
	// failed. They neither count as queued minutes nor break a run.
	VPQueueUnknownMinutes int
	// VPLeastFailedLong says that, as of this cycle, the least's query has
	// failed with no row reading it for longer than LeastHorizon: set once
	// per such run, for the caller to tell the operator.
	VPLeastFailedLong bool
	// SlopeBound is an upper bound on V_P from the low-load fit of service
	// time against prompt length, a validation signal only: 1/slope of the
	// line, or, with the curve, 1/(b + c*I) at VPPromptTokens, the prompt
	// length V_P was read at (fixed.go). Zero with no fit, or with the curve
	// and no such length. VPAboveSlopeBound flags a V_P above it.
	SlopeBound        float64
	VPAboveSlopeBound bool
	// VPPromptTokens is the mean effective prompt length of the minutes V_P
	// rests on, zero when V_P is refused or the length is unknown (the
	// back-pressure bound records none, unless floored: VPFlooredAtServed).
	VPPromptTokens float64
	// VPWholePromptTokens is the mean whole prompt of the same minutes,
	// prefix hits included (AvgInputTokensRecent), and VPPromptHitRate their
	// mean prefix-cache hit rate: the shape V_P was read at beside
	// VPPromptTokens, so a question whose hit rate moved is seen
	// (whatif.Prefill.VPWholePromptTokens). Both zero where VPPromptTokens
	// is, or where one of the minutes read no whole prompt.
	VPWholePromptTokens, VPPromptHitRate float64
	// VPPromptLow and VPPromptHigh are the 10th and 90th percentiles of the
	// effective prompt lengths of the minutes V_P rests on (promptRange): the
	// prompts V_P was read over, where VPPromptTokens is their mean. Set only
	// with Cycle.VPPromptCoverage and a V_P whose minutes all read a prompt;
	// zero otherwise (the back-pressure bound records none). A V_P of busy
	// minutes speaks for the prompts it was read at: priced at a mean prompt
	// outside them it is not the capacity there, in either direction (issue
	// llm-d-incubation/llm-d-scaling-manager#405).
	VPPromptLow, VPPromptHigh float64
	// VPRequestSeconds is the part of a request's work on one pod that does
	// not grow with its prompt, in pod-seconds (an engine rank's
	// per-request occupancy over the pod's ranks), where the source V_P came
	// from measured it beside the per-token part: at VPPromptTokens the
	// request's work is VPPromptTokens/VP, and VPRequestSeconds of it is
	// paid whatever the prompt. Zero is not measured, and V_P is then priced
	// as one token rate at every prompt, as before
	// (whatif.Prefill.VPRequestSeconds). The service line sets it
	// (serviceline.go).
	VPRequestSeconds float64

	// A is the fixed latency in seconds: the low-load fit's intercept plus
	// the least overhead (AvgTTFT - AvgServiceTime) seen at low load, the
	// median with Cycle.AMedianOverhead. Zero
	// when refused. AOverheadKnown is false when no low-load minute carried a
	// TTFT, and then A is the intercept alone.
	A              float64
	AIntercept     float64
	AOverhead      float64
	AOverheadKnown bool
	ARefused       Refusal
	ASamples       int
	// APromptMin and APromptMax are the effective prompt lengths the fit
	// spans.
	APromptMin float64
	APromptMax float64
	// AModel is the curve the intercept was taken from (fixed.go): the
	// quadratic where the minutes carry three parameters, the line
	// otherwise, and ALineReason why the line (empty with the quadratic).
	// ASlope is the curve's per-token term b and ACurve its c, zero on the
	// line; AClusters is how many prompt-length clusters of
	// MinQuadraticClusterMinutes minutes the minutes held. AInterceptSE is
	// the curve's intercept's standard error, zero on the line.
	// AShortestPrompt is the shortest prompt the fit's intercept is
	// extrapolated from (the curve's shortest counted cluster's median, the
	// line's second shortest minute), and AExtrapolated says it is longer
	// than MaxAShortestPrompt, and a refused (NoShortPrompts). Set whenever
	// a curve was fitted with the quadratic on, the intercept refused or
	// not.
	AModel          AModel
	ALineReason     LineReason
	ASlope          float64
	ACurve          float64
	AClusters       int
	AInterceptSE    float64
	AShortestPrompt float64
	AExtrapolated   bool
	// ASource is where a came from: the low-load fit, or the engine's
	// prefill timing (timing.go); empty while a is refused.
	// ATimingMinutes is how many minutes the timing fit read (the quieter
	// half), ATimingOccupancy the per-engine occupancy that half is cut at,
	// and ATimingRefused why the timing fit refused a, where it was tried;
	// all zero where it was not (Cycle.AFromTiming off, or the low-load fit
	// had the minutes).
	ASource          ASource
	ATimingMinutes   int
	ATimingOccupancy float64
	ATimingRefused   Refusal

	// F is the de-biased imbalance, at least 1; zero when refused. It is
	// the median over every minute kept, whatever the pod count of each:
	// the figure the log reads.
	F         float64
	FRefused  Refusal
	FSamples  int
	FPodsLast int
	// FByPods is the de-biased imbalance at each pod count, the median of
	// the minutes taken at that count only, for a count with at least
	// MinImbalanceMinutes of them; FSamplesByPods is how many minutes each
	// count kept, whether or not it gives an f. An f learned at one count
	// is not an f at another (docs/proposals/slo-tiers.md, decision 1).
	// Nil when no minute was kept (one pod never keeps one). A reader looks
	// up its count (FByPods[n], ok) and never tests FByPods == nil: an empty
	// map (minutes kept, none at a count with enough) and nil both mean no
	// learned f at any count.
	FByPods        map[int]float64
	FSamplesByPods map[int]int
	// FLoad is the median computed tokens per second per pod over the minutes
	// F is the median of, and FLoadByPods the same for each count of
	// FByPods: the load of the minutes f was read from (a median of its own,
	// not the load of the median minute). Over V_P it is the mean pod
	// utilization f stands for (whatif.Prefill.ImbalanceUtilization). 0, and
	// no entry, where no f is given.
	FLoad       float64
	FLoadByPods map[int]float64
	// FCurveByPods is f against the load at each pod count, fitted over
	// every minute kept at that count (fLoadCurves), with
	// Cycle.FLoadCurve; nil without it. A count with too few minutes, or
	// whose fit is not identified, has an entry all the same: a reader asks
	// FLoadCurve.Identified.
	FCurveByPods map[int]FLoadCurve
	// FMultiRank is a kept minute with a row of more than one engine rank: a
	// data-parallel pod, or an LWS group whose every Pod runs an engine,
	// collapsed to one row. f is then the spread across rows; the spread
	// across the engines inside a row is not seen, and f reads low for it.
	FMultiRank bool

	// Admitted is how many rows were admitted this cycle, and Refused how
	// many were not, by reason.
	Admitted int
	Refused  map[string]int
}

// sample is one minute of one replica.
type sample struct {
	at time.Time
	// rate is the computed-token rate, valid when rateOK.
	rate   float64
	rateOK bool
	// The minute's queue facts, as read. Whether the minute counts as
	// queued is decided from them when an estimate is made
	// (keyState.queued), against the key's state then, not when the minute
	// is observed: a minute whose least went unread is read as no evidence
	// while the key reads the least, and by the peak only where it does
	// not, so a later read changes how the minutes still kept are read.
	//
	// peakQueued: the queue was above zero on some sample of the minute;
	// with Cycle.QueueByCapacity, its capacity part (queuePeak).
	peakQueued bool
	// least is how the capacity part's least over the minute read
	// (leastOf), and leastQueued whether it was above zero, valid when
	// least is leastRead.
	least       leastReading
	leastQueued bool
	// routerHeld: the router held requests of the model (Cycle.RouterHeld),
	// a queue whatever the engines read.
	routerHeld bool
	// decodeHeld: decode was back-pressuring prefill this cycle
	// (Cycle.DownstreamSaturated). Such a minute's queue is decode's, not
	// prefill capacity's, so it is no minute of a peak under a queue.
	decodeHeld bool
	// busyGate: the whole queue's least read above zero (Cycle.QueueMin),
	// decode not back-pressuring and the pod's KV not full: a busy minute
	// where the minute is also queued.
	busyGate bool
	// multiRank: the pod runs more than one data-parallel rank, so its
	// queue minimum is the ranks' summed and one rank may have idled.
	multiRank bool
	// prompt is the minute's effective prompt length, zero when not read:
	// what VPPromptTokens averages over the minutes V_P rests on.
	prompt float64
	// whole is the minute's whole prompt and hit its prefix-cache hit rate
	// (rowWholePrompt), read with prompt; whole is zero when not read.
	whole, hit float64
	// lowLoad: admitted to the fit of a, at ieff and svc, with the
	// overhead when overheadOK. With Cycle.ALowLoadByRate it is a candidate
	// the fit judges by rankRate, the request rate (per engine rank with
	// Cycle.ALowLoadPerRank).
	lowLoad    bool
	rankRate   float64
	ieff       float64
	svc        float64
	overhead   float64
	overheadOK bool
	// timed is the minute's engine prefill timing, for the fit of a from it
	// (timing.go), valid when timedOK.
	timed   timedSample
	timedOK bool
	// occ is the minute's requests in prefill per engine (rowOccupancy), for
	// the occupancy plateau, valid when occOK; read only with
	// Cycle.VPOccupancyPlateau.
	occ   float64
	occOK bool
	// lone is the minute's lone speed (loneSpeed), valid when loneOK; read
	// only with Cycle.VPLoneRate.
	lone   float64
	loneOK bool
}

// promptPoint is one row's effective prompt length, for the steady gate.
type promptPoint struct {
	at   time.Time
	ieff float64
}

// podState is what one key keeps of one replica.
type podState struct {
	samples  []sample
	prompts  []promptPoint
	lastSeen time.Time
}

// fSample is one minute's de-biased imbalance, and how many pods it was
// read over.
type fSample struct {
	at   time.Time
	f    float64
	pods int
	// load is the minute's computed tokens per second per pod, on average:
	// the prefill work the busiest minutes are chosen by (busiestMinutes).
	load float64
	// multiRank: a row of the minute ran more than one engine rank (a
	// data-parallel pod, or an LWS group collapsed to one row), so f is of
	// rows, not of engines.
	multiRank bool
}

// keyState is what one key keeps.
type keyState struct {
	pods     map[string]*podState
	f        []fSample
	lastSeen time.Time
	// pool is the minutes pooled toward the next f (Cycle.FPooledMinutes).
	pool fPool
	// bestQueued is the best peak under a queue the key has read since its
	// first cycle, with the last minute of its run, kept past Retention for
	// Cycle.VPWindowBest; bestQueuedOK says one was read.
	bestQueued   busy
	bestQueuedOK bool
	// bestServed is the highest served peak the key has read since its
	// first cycle, kept past Retention for Cycle.VPLoneRate: a lone rate is
	// V_P only where no pod was ever seen to serve more than
	// LoneServedTolerance over it (loneFill).
	bestServed float64
	// lastLaw is the last TTFT fallback law the key read (fitLaw), at
	// lastLawAt, kept past Retention; lastLawOK says one was read.
	lastLaw   Law
	lastLawAt time.Time
	lastLawOK bool
	// leastReadAt is the last cycle in which a row of the key read the
	// capacity part's least (leastRead); leastReadOK says one did. While it
	// is within LeastHorizon, a minute whose least went unread is no
	// evidence about the queue (keyState.queued).
	leastReadAt time.Time
	leastReadOK bool
	// leastFailingSince is the first cycle of the current run of cycles in
	// which the least's query failed for every row that issued it; zero
	// outside one. A cycle whose query answered, read or not, ends the run.
	// leastFailLogged says the run was already reported as lasting past
	// LeastHorizon (Estimate.VPLeastFailedLong).
	leastFailingSince time.Time
	leastFailLogged   bool
}

// Observer is the learned state of every key. Safe for concurrent use.
type Observer struct {
	mu   sync.Mutex
	keys map[string]*keyState
}

// NewObserver returns an Observer with nothing learned.
func NewObserver() *Observer {
	return &Observer{keys: map[string]*keyState{}}
}

// Len is how many keys the observer holds.
func (o *Observer) Len() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.keys)
}

// Sweep forgets the keys with no cycle for Retention as of now, and returns
// how many. Observe sweeps too, but only while some variant is observed: a
// caller's periodic eviction calls this so that keys outlive neither their
// variant nor every variant of the observer.
func (o *Observer) Sweep(now time.Time) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.sweep(now)
}

// Forget drops every key that begins with prefix, "" dropping them all, and
// returns how many it dropped. The caller ends a key's name with a separator
// so that one variant's prefix does not match another's ("v|" against
// "v2|").
func (o *Observer) Forget(prefix string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := 0
	for k := range o.keys {
		if strings.HasPrefix(k, prefix) {
			delete(o.keys, k)
			n++
		}
	}
	return n
}

// Observe admits one cycle of a variant's rows and returns what the key has
// learned. Keys and replicas with no row for Retention are forgotten here.
func (o *Observer) Observe(c Cycle) Estimate {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sweep(c.Now)
	ks, ok := o.keys[c.Key]
	if !ok {
		ks = &keyState{pods: map[string]*podState{}}
		o.keys[c.Key] = ks
	}
	ks.lastSeen = c.Now

	est := Estimate{Refused: map[string]int{}}
	sglang := c.Engine == inferenceengine.EngineSGLang
	// The f sample of this cycle: every serving replica's computed-token
	// rate and request rate, and whether each was admitted.
	var shares []share
	allAdmitted, serving := true, 0
	// cycleRead: a row read the capacity part's least this cycle;
	// cycleMissing: a row's least query answered without its series;
	// cycleFailed: a row's least query failed (keyState.noteLeast).
	cycleRead, cycleMissing, cycleFailed := false, false, false
	for _, rm := range c.Rows {
		if reason := refusalFor(rm); reason != "" {
			est.Refused[reason]++
			continue
		}
		serving++
		ps := ks.pods[rm.PodName]
		if ps == nil {
			ps = &podState{}
			ks.pods[rm.PodName] = ps
		}
		ps.lastSeen = c.Now
		ieff, ieffOK := effectivePrompt(rm, sglang)
		steady := ieffOK && ps.steady(ieff, c.Now)
		if ieffOK {
			ps.notePrompt(ieff, c.Now)
		}
		if !c.Settle.Settled(rm, c.Now) {
			est.Refused[rowSettling]++
			allAdmitted = false
			continue
		}
		est.Admitted++
		s := sample{at: c.Now}
		if ieffOK {
			s.prompt = ieff
			s.whole, s.hit = rowWholePrompt(rm)
		}
		s.rate, s.rateOK = computedRate(rm, sglang)
		s.peakQueued = queuePeak(rm, c.QueueByCapacity)
		s.least, s.leastQueued = leastOf(rm, c.QueueByCapacity)
		s.routerHeld = c.RouterHeld
		switch s.least {
		case leastRead:
			cycleRead = true
		case leastMissing:
			cycleMissing = true
		case leastFailed:
			cycleFailed = true
		}
		s.decodeHeld = c.DownstreamSaturated
		// A pod QueueMin does not name reads zero, which is not busy.
		qmin := c.QueueMin[rm.PodName]
		s.busyGate = finitePositive(qmin) && !c.DownstreamSaturated && !c.KVFull[rm.PodName]
		s.multiRank = rm.Ranks() > 1
		svc := rm.AvgServiceTime
		rr, rrOK := requestRate(rm)
		occupancy := rr * svc
		if c.ALowLoadPerRank {
			occupancy /= float64(rm.Ranks())
		}
		// By rate, the occupancy test waits for the fit: it reads the rate
		// against the prompt cluster's service time, not this minute's
		// (lowLoadByRate), so every quiet minute is kept as a candidate.
		if c.Disaggregated && steady && rm.QueueLength == 0 && rrOK && finitePositive(svc) &&
			(c.ALowLoadByRate || occupancy <= LowLoadOccupancy) {
			s.lowLoad, s.ieff, s.svc = true, ieff, svc
			s.rankRate = rr
			if c.ALowLoadPerRank {
				s.rankRate /= float64(rm.Ranks())
			}
			if finitePositive(rm.AvgTTFT) && rm.AvgTTFT >= svc {
				s.overhead, s.overheadOK = rm.AvgTTFT-svc, true
			}
		}
		if (c.AFromTiming || c.VPServiceLine) && c.Disaggregated && ieffOK && rrOK {
			s.timed, s.timedOK = timed(rowTiming{prefill: rm.AvgPrefillTime, prefillKnown: rm.AvgPrefillTimeKnown,
				ttft: rm.AvgTTFT, ttftKnown: rm.AvgTTFTKnown, queue: rm.AvgQueueTime, queueKnown: rm.AvgQueueTimeKnown,
				ranks: rm.Ranks()}, ieff, rr)
		}
		if (c.VPOccupancyPlateau || c.VPLoneRate) && c.Disaggregated {
			s.occ, s.occOK = rowOccupancy(rm)
		}
		if c.VPLoneRate && c.Disaggregated && ieffOK {
			s.lone, s.loneOK = loneSpeed(rm, ieff)
		}
		ps.add(s)
		shares = append(shares, share{pod: rm.PodName, rate: s.rate, rateOK: s.rateOK, requests: rr, requestsOK: rrOK, multiRank: s.multiRank})
	}
	ks.prune(c.Now)
	est.VPLeastFailedLong = ks.noteLeast(cycleRead, cycleMissing, cycleFailed, c.Now)

	ks.noteImbalance(shares, allAdmitted, c.FPooledMinutes, c.Now)
	est.capacity(ks, c, sglang)
	est.plateauFill(ks, c)
	if c.VPLoneRate {
		ref, _ := MeanEffectivePrompt(c.Rows, sglang)
		est.loneFill(ks, c, ref)
	}
	if c.VPServiceLine {
		est.lineFill(ks)
	}
	est.fixed(ks, c)
	if (c.AFromTiming || c.VPServiceLine) && c.Disaggregated {
		law := fitLaw(ks, c.Now, c.LawShortGate)
		est.Law = &law
	}
	if c.AFromTiming {
		switch est.ARefused {
		case "":
			est.ASource = ASourceLowLoad
		case TooFewLowLoadMinutes:
			est.fixedFromTiming(ks)
		}
	}
	est.curveBound()
	est.imbalance(ks, shares, serving, c.FBusyMinutes)
	if c.FLoadCurve {
		est.FCurveByPods = fLoadCurves(ks.f)
	}
	if !c.VPPromptCoverage || est.VPRefused != "" {
		est.VPPromptLow, est.VPPromptHigh = 0, 0
	}
	return est
}

// Serving reports whether rm is one of the variant's serving pods: Ready,
// and not a warm-pool bridge, which serves the variant's load on another
// engine. It is the pod rule behind every per-count figure (FPodsLast,
// FByPods), so a caller that reads f at a pod count (the slo analyzer's
// N_p, docs/proposals/slo-tiers.md decision 3) counts pods by it too.
func Serving(rm domain.ReplicaMetrics) bool {
	return refusalFor(rm) == ""
}

// refusalFor is why rm is not a serving pod, "" when it is: the one rule
// Serving and Observe both read, so the two cannot drift.
func refusalFor(rm domain.ReplicaMetrics) string {
	switch {
	case !rm.Ready:
		return rowNotReady
	case rm.FromWarmPool:
		// A bridge serves the variant's load on another engine.
		return rowBridge
	}
	return ""
}

// sweep forgets the keys with no cycle for Retention, and returns how many.
func (o *Observer) sweep(now time.Time) int {
	n := 0
	for k, ks := range o.keys {
		if now.Sub(ks.lastSeen) > Retention {
			delete(o.keys, k)
			n++
		}
	}
	return n
}

// Settled reports whether the replica of rm has been settled for SteadyFor
// at now. A nil Settle admits every replica; a replica the tracker does not
// know is not settled.
func (s *Settle) Settled(rm domain.ReplicaMetrics, now time.Time) bool {
	if s == nil || s.View == nil {
		return true
	}
	key := settlerow.Key(rm)
	r, ok := s.View.Replica(s.Model, key)
	if !ok {
		return false
	}
	start := r.Since
	if t, ok := r.ReturnedAfter(idleRows); ok && t.After(start) {
		start = t
	}
	if back := settlerow.ReadyAgain(s.View.Trace(s.Model, key)); back.After(start) {
		start = back
	}
	return !start.IsZero() && now.Sub(start) >= SteadyFor
}

// QueueMins is, per pod, the least waiting count each row read over the
// minute (domain.ReplicaMetrics.QueueMin), for Cycle.QueueMin: only a row
// whose QueueMinKnown is set, so a zero a row never read is not taken for a
// queue that emptied. A row of a pod with data-parallel ranks carries the
// ranks' least summed (the collector's pod collapse): above zero, the pod
// held work every sample of the minute, though one rank may not have, and
// that minute's rate reads under V_P, never over, and V_P from such minutes
// is flagged a lower bound (DataParallelRanks). Nil when no row read one.
func QueueMins(rows []domain.ReplicaMetrics) map[string]float64 {
	var out map[string]float64
	for _, rm := range rows {
		if !rm.QueueMinKnown {
			continue
		}
		if out == nil {
			out = map[string]float64{}
		}
		out[rm.PodName] = rm.QueueMin
	}
	return out
}

// computedRate is the row's computed-token rate, and whether it is a
// reading: known, finite and not negative, and never on SGLang.
func computedRate(rm domain.ReplicaMetrics, sglang bool) (float64, bool) {
	r := rm.PrefillComputedTokenRate
	if sglang || !rm.PrefillComputedTokenRateKnown || !(r >= 0) || math.IsInf(r, 1) {
		return 0, false
	}
	return r, true
}

// requestRate is the row's request rate, and whether it is a reading above
// zero.
func requestRate(rm domain.ReplicaMetrics) (float64, bool) {
	if !rm.RequestRateKnown || !finitePositive(rm.RequestRate) {
		return 0, false
	}
	return rm.RequestRate, true
}

// queuePeak is whether the row held requests waiting for the pod's compute
// on some sample of the minute, the reading V_P's busy minutes and peak rest
// on where the capacity part's least is not read (keyState.queued). With
// byCapacity and the engine's capacity series read (domain.ReplicaMetrics.
// CapacityQueueKnown), it is the capacity part of the waiting count only.
// The rest is deferred: requests skipped for a transient reason, such as a
// cached prefix still loading. On a prefill pod that loads long prefixes,
// deferred requests wait at almost any load, so a whole-count test reads the
// load the pod served as its capacity, and the knee priced from it follows
// the traffic. Otherwise, or without the series, it is the whole count, as
// before this switch.
//
// The capacity series is the minute's peak, while a busy minute's other test,
// Cycle.QueueMin, is the least whole count: so with byCapacity a busy minute
// is one whose capacity queue was above zero on some sample and whose whole
// count never emptied, a weaker test than a capacity queue on every sample.
// The peak under a queue, which needs no QueueMin, is not weakened. The test
// is per row: a pod without the series keeps its whole count. The low-load
// test of a keeps the whole count on purpose: a deferred wait is latency.
//
// The peak is the minute's busiest sample: one request that waited for one
// sample reads the minute queued, and such brief waits come and go on a pod
// run far under capacity, the more often the more ranks it has. Counted,
// the peak under a queue reads the load the pod served as its capacity, as
// the deferred wait did above. Where the capacity part's least is read
// (leastOf), a minute is queued only when it is above zero instead.
func queuePeak(rm domain.ReplicaMetrics, byCapacity bool) bool {
	if byCapacity && rm.CapacityQueueKnown {
		return rm.CapacityQueueLength > 0
	}
	return rm.QueueLength > 0
}

// leastReading is how a row's capacity part's least over the minute read.
type leastReading uint8

const (
	// leastNotApplicable: the least is not the test, because byCapacity is
	// off or the engine's capacity series was not read; the peak decides.
	leastNotApplicable leastReading = iota
	// leastRead: read; above zero, some rank of the pod waited for
	// capacity at every sample of the minute.
	leastRead
	// leastMissing: not read, though its query ran: the pod's series
	// missing, or a recording from before the query.
	leastMissing
	// leastFailed: its query failed this cycle (domain.ReplicaMetrics.
	// CapacityQueueMinFailed), evidence of a broken process, not of the
	// pod.
	leastFailed
)

// leastOf is how rm's capacity part's least over the minute read
// (domain.ReplicaMetrics.CapacityQueueMin), with byCapacity, and whether it
// was above zero. Above zero, the pod's summed capacity wait never emptied
// over the minute: at every sample some rank waited. That is the test of a
// queue, on a pod of one rank or many, wherever the least is read; the peak
// (queuePeak) is the test only where the key has not read it
// (keyState.queued).
func leastOf(rm domain.ReplicaMetrics, byCapacity bool) (leastReading, bool) {
	switch {
	case !byCapacity || !rm.CapacityQueueKnown:
		return leastNotApplicable, false
	case rm.CapacityQueueMinKnown:
		return leastRead, rm.CapacityQueueMin > 0
	case rm.CapacityQueueMinFailed:
		return leastFailed, false
	}
	return leastMissing, false
}

// LeastHorizon is how long a key that read the capacity part's least keeps
// reading a minute whose least went unread as no evidence about the queue,
// not as the peak's (keyState.queued), and how long a run of failed least
// queries lasts before it is reported (Estimate.VPLeastFailedLong). Data the
// key read stays the evidence: a missing minute here and there, or one pod
// unscraped while its siblings read, changes nothing. Only when no row of
// the key read the least for the whole horizon, missing across the board
// (the series gone, the engine changed), does the key fall back to the peak.
// Retention: as long as the key keeps a minute that read the least.
const LeastHorizon = Retention

// queued is whether the sample s counts as a queued minute when the key's
// estimate is made, and whether it is no evidence either way (unknown).
//
// The router's hold is a queue whatever the engines read. A read least
// decides. A failed least query is no evidence: a broken process says
// nothing of the pod. A missing least is no evidence while the key read the
// least within LeastHorizon of its last cycle; otherwise, and where the least
// is not the test, the peak decides (queuePeak), as before the least was
// read.
func (ks *keyState) queued(s sample) (queued, unknown bool) {
	if s.routerHeld {
		return true, false
	}
	switch s.least {
	case leastRead:
		return s.leastQueued, false
	case leastFailed:
		return false, true
	case leastMissing:
		if ks.leastReadOK && !ks.leastReadAt.Before(ks.lastSeen.Add(-LeastHorizon)) {
			return false, true
		}
	}
	return s.peakQueued, false
}

// noteLeast records this cycle's reading of the capacity part's least at
// now: read by some row (read), answered without a series for some row
// (missing), or its query failed for some row (failed). It reports whether
// a run of cycles in which the query failed for every row that issued it
// has just lasted past LeastHorizon: once per run, so the caller can tell
// the operator. A cycle that issued no least query leaves the run as it is.
func (ks *keyState) noteLeast(read, missing, failed bool, now time.Time) bool {
	switch {
	case read:
		ks.leastReadAt, ks.leastReadOK = now, true
		fallthrough
	case missing:
		ks.leastFailingSince, ks.leastFailLogged = time.Time{}, false
		return false
	case !failed:
		return false
	}
	if ks.leastFailingSince.IsZero() {
		ks.leastFailingSince = now
	}
	if ks.leastFailLogged || now.Sub(ks.leastFailingSince) <= LeastHorizon {
		return false
	}
	ks.leastFailLogged = true
	return true
}

// effectivePrompt is the row's effective prompt length over the minute the
// service time is taken over: the computed tokens over the requests, both
// one-minute rates over the same completed requests, so net of the prefix
// cache. Where no computed-token rate is read (SGLang), the one-minute
// prompt length net of the hit rate.
func effectivePrompt(rm domain.ReplicaMetrics, sglang bool) (float64, bool) {
	rr, rrOK := requestRate(rm)
	if rate, ok := computedRate(rm, sglang); ok && rrOK && rate > 0 {
		ieff := rate / rr
		return ieff, finitePositive(ieff)
	}
	hit := rm.PrefixCacheHitRate
	if !(hit >= 0 && hit < 1) {
		hit = 0
	}
	ieff := rm.AvgInputTokensRecent * (1 - hit)
	return ieff, finitePositive(ieff)
}

// rowWholePrompt is the row's whole prompt over the same minute, prefix hits
// included, and its prefix-cache hit rate, taken as 0 outside [0, 1) as
// effectivePrompt takes it; a whole prompt of 0 is not read.
//
// A row whose hit-rate series is absent reads a hit rate of 0 beside a read
// whole prompt: domain.ReplicaMetrics carries no presence for
// PrefixCacheHitRate (the collector leaves it 0), so absent and none look
// alike. That is the careful side: a V_P read at hit 0 is flagged
// VPShapeMoved against a question with hits (whatif.Prefill.prefixMoved),
// and with the planner's slo-ttft-prefix-attention on, its shorter span
// rescales V_P down, never up; an unknown whole prompt would instead price
// as if no hit had moved.
func rowWholePrompt(rm domain.ReplicaMetrics) (whole, hit float64) {
	hit = rm.PrefixCacheHitRate
	if !(hit >= 0 && hit < 1) {
		hit = 0
	}
	if !finitePositive(rm.AvgInputTokensRecent) {
		return 0, 0
	}
	return rm.AvgInputTokensRecent, hit
}

// MeanEffectivePrompt is E[I_eff] over the serving rows, each row's effective
// prompt as Observe reads it, weighted by its request rate; equal weights when
// no row read one. False when no row gives a prompt.
func MeanEffectivePrompt(rows []domain.ReplicaMetrics, sglang bool) (float64, bool) {
	var weighted, weight, sum float64
	n := 0
	for _, rm := range rows {
		if !Serving(rm) {
			continue
		}
		ieff, ok := effectivePrompt(rm, sglang)
		if !ok {
			continue
		}
		sum += ieff
		n++
		if rr, ok := requestRate(rm); ok {
			weighted += rr * ieff
			weight += rr
		}
	}
	switch {
	case weight > 0:
		return weighted / weight, true
	case n > 0:
		return sum / float64(n), true
	}
	return 0, false
}

// finitePositive reports whether x is finite and above zero; NaN is not.
func finitePositive(x float64) bool {
	return x > 0 && !math.IsInf(x, 1)
}

// isFinite reports whether x is neither NaN nor infinite.
func isFinite(x float64) bool {
	return !math.IsNaN(x) && !math.IsInf(x, 0)
}

// steady reports whether ieff is within MaxPromptDrift of every prompt length
// the replica read in the SteadyFor before now, and it read at least one: a
// row with no history to compare against is not shown steady, so a replica's
// first row, or its first after a gap of SteadyFor, is not fitted.
func (ps *podState) steady(ieff float64, now time.Time) bool {
	cutoff := now.Add(-SteadyFor)
	seen := false
	for _, p := range ps.prompts {
		if !p.at.Before(now) || p.at.Before(cutoff) {
			continue
		}
		if !(math.Abs(p.ieff-ieff) <= MaxPromptDrift*p.ieff) {
			return false
		}
		seen = true
	}
	return seen
}

// notePrompt records the row's prompt length and forgets what is older than
// SteadyFor.
func (ps *podState) notePrompt(ieff float64, now time.Time) {
	cutoff := now.Add(-SteadyFor)
	ps.prompts = slices.DeleteFunc(ps.prompts, func(p promptPoint) bool { return p.at.Before(cutoff) })
	ps.prompts = append(ps.prompts, promptPoint{at: now, ieff: ieff})
}

// add folds s into the replica's samples: it rewrites the last sample when
// that one is under SampleSpacing old, and is added after it otherwise.
func (ps *podState) add(s sample) {
	if n := len(ps.samples); n > 0 && s.at.Sub(ps.samples[n-1].at) < SampleSpacing {
		s.at = ps.samples[n-1].at
		ps.samples[n-1] = s
		return
	}
	ps.samples = append(ps.samples, s)
	if len(ps.samples) > maxSamples {
		ps.samples = slices.Delete(ps.samples, 0, len(ps.samples)-maxSamples)
	}
}

// prune forgets the samples older than Retention, and the replicas with no
// row for as long.
func (ks *keyState) prune(now time.Time) {
	cutoff := now.Add(-Retention)
	for pod, ps := range ks.pods {
		if ps.lastSeen.Before(cutoff) {
			delete(ks.pods, pod)
			continue
		}
		ps.samples = slices.DeleteFunc(ps.samples, func(s sample) bool { return s.at.Before(cutoff) })
	}
	ks.f = slices.DeleteFunc(ks.f, func(s fSample) bool { return s.at.Before(cutoff) })
}

// podNames is the key's replicas, sorted, so every estimator reads them in
// one order.
func (ks *keyState) podNames() []string {
	names := make([]string, 0, len(ks.pods))
	for n := range ks.pods {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}
