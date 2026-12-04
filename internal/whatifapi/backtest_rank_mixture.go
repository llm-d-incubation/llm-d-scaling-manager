package whatifapi

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// This file prices a backtest's TTFT with the experimental rank-mixture model
// (whatif.QueueRankMixture), where the request asks for it
// (BacktestRequest.TTFTModel). The model is fitted on the fit window's steps,
// each step's inputs and its router-measured mean and p90, and every test
// step is priced from its own inputs: its rate and its prefill pods'
// computed-token and prompt-length histograms. Nothing else in the answer
// moves: TPOT, the exclusions and the scoring are the planner's. Every TTFT
// it prices is flagged whatif.RankMixtureTTFT, and reads OUTSIDE VALIDATED
// REGION. With the prefix hit at count on (InputsRequest.PrefillHitAtCount),
// a test step on another prefill count than the fit's draws the fit
// window's computed-token histogram at that count's hit instead of its own
// (rankMixtureQ.computedAt).

// RankMixtureReport is the experimental model's fit, as a backtest's answer
// carries it (BacktestResponse.RankMixture): whatif.RankMixtureReport, the
// report the slo analyzer's v2 TTFT learner fills from the same fit.
type RankMixtureReport = whatif.RankMixtureReport

// RankMixtureKV is the fitted KV-deferral wait (whatif.RankMixtureKV).
type RankMixtureKV = whatif.RankMixtureKV

// RankMixtureCheck is what one step's data says of the model's assumptions
// (whatif.RankMixtureChecks): the busiest rank's utilization, its limited-PS
// admission, its relaxation time against the step, and whether the KV lines
// were read outside their fit.
type RankMixtureCheck struct {
	BusiestRho        float64 `json:"busiestRho"`
	RelaxationSeconds float64 `json:"relaxationSeconds"`
	KVOutside         bool    `json:"kvOutside,omitempty"`
	// AdmissionShare is the share of requests that wait for one of a
	// rank's K places (sum p_i rho_i^K); BusiestRhoK the busiest rank's
	// rho^K and AdmissionWait its mean wait, seconds; TailIndex its sojourn
	// tail index (Nair, Wierman and Zwart) from ServiceTailIndex, the
	// service's; HeavyTraffic a rank above whatif.MaxLPSRho
	// (whatif.RankMixtureChecks).
	AdmissionShare   float64 `json:"admissionShare"`
	BusiestRhoK      float64 `json:"busiestRhoK"`
	AdmissionWait    float64 `json:"admissionWait"`
	TailIndex        float64 `json:"tailIndex,omitempty"`
	ServiceTailIndex float64 `json:"serviceTailIndex,omitempty"`
	HeavyTraffic     bool    `json:"heavyTraffic,omitempty"`
	// Refused is why the model did not price the step, "" where it did;
	// Saturated says it refused the step's rate as past the knee
	// (whatif.Saturated). Abstained says the model abstained on the whole
	// backtest (RankMixtureReport.Abstained).
	Refused   string `json:"refused,omitempty"`
	Saturated bool   `json:"saturated,omitempty"`
	Abstained bool   `json:"abstained,omitempty"`
	// Arrival is the router's arrival rate the aggregated model priced the
	// step at, requests a second; absent on another model or where not read.
	Arrival float64 `json:"arrival,omitempty"`
	// QueuePrefill and MeasuredQueuePrefill are the engine's mean queue and
	// prefill time, seconds, as the aggregated model priced it and as the
	// pods measured it: the engine side, scored apart from the router's
	// remainder. Absent on another model.
	QueuePrefill         float64 `json:"queuePrefill,omitempty"`
	MeasuredQueuePrefill float64 `json:"measuredQueuePrefill,omitempty"`
}

// rankMixtureQ is a backtest's fitted rank mixture.
type rankMixtureQ struct {
	m      whatif.RankMixture
	report RankMixtureReport
	// levelOff is why the structural TTFT's level, on by its default, was
	// not fitted, v2 pricing alone; "" where it was, or was not on.
	levelOff string
	// fitPrefill is the prefill pods the fit window served (the median of
	// its cycles), the count the ranks' shares were read at; 0 unknown.
	fitPrefill int
	// hitAtCount is the fit source's PrefillHitAtCount: a test step on
	// another prefill count than fitPrefill draws the fit window's
	// computed-token histogram, fitPooled, moved to that count's prefix hit
	// (computedAt), with hitModel where the fit source gave one.
	hitAtCount bool
	hitModel   *prefill.HitModel
	fitPooled  whatif.MixtureStep
}

// withHitAtCount turns the prefix hit at the test step's count on, from the
// fit window of fit at fitIdx, where fit was read with PrefillHitAtCount.
func (rq *rankMixtureQ) withHitAtCount(fit *inputsEntry, fitIdx []int) *rankMixtureQ {
	if !fit.doc.PrefillHitAtCount || len(fitIdx) == 0 || len(fit.mixture) != len(fit.series) {
		return rq
	}
	first, last := fit.series[fitIdx[0]].At, fit.series[fitIdx[len(fitIdx)-1]].At
	rq.hitAtCount, rq.hitModel = true, fit.doc.PrefillHitModel
	rq.fitPooled = whatif.MixtureStepOf(mixtureWindow(fit, fitIdx, first.Add(-time.Nanosecond), last), last)
	return rq
}

// computedAt is the computed-token histogram a test step on testPrefill
// pods draws from: its own, unless the switch is on and the step is on
// another count than the fit's, where it is the fit window's at the step's
// prefix hit (whatif.ComputedAtCount), as the planner prices E[I_eff] and
// the main view its model there, its bounds then scaled by the step's mean
// prompt over the fit window's: the step's prompt is its load's, an input
// the step states, and the hit is the share of it the cache serves. The
// step's own histogram holds the hit it was measured at, which a count
// transfer is to predict.
func (rq *rankMixtureQ) computedAt(st whatif.MixtureStep, testPrefill int) map[float64]float64 {
	if !rq.hitAtCount || rq.fitPrefill <= 0 || testPrefill <= 0 || testPrefill == rq.fitPrefill {
		return st.Computed
	}
	_, moved, ok := whatif.ComputedAtCount(rq.fitPooled.Computed, rq.fitPooled.Prompt, rq.fitPrefill, testPrefill, rq.hitModel)
	if !ok {
		return st.Computed
	}
	if ep, okp := whatif.CumulativeMean(st.Prompt); okp {
		if fp, okf := whatif.CumulativeMean(rq.fitPooled.Prompt); okf && fp > 0 {
			moved = whatif.ComputedAtScale(moved, st.Prompt, ep/fp)
		}
	}
	return moved
}

// rateScale is what a test step's fleet rate is multiplied by before the
// fitted shares split it: the fit's prefill pods over the step's, so each
// fitted rank takes the rate one of the step's ranks takes, as the answer
// path prices another count (mixtureFleet.scale). The shares hold one entry
// per fitted rank, so a step on twice the pods split over them priced each
// rank at twice its rate. 1 where either count is unknown.
func (rq *rankMixtureQ) rateScale(testPrefill int) float64 {
	if rq.fitPrefill <= 0 || testPrefill <= 0 {
		return 1
	}
	return float64(rq.fitPrefill) / float64(testPrefill)
}

// arrivalOf is the router's mean arrival rate over the cycles of e at idx
// in (from, to] (whatif.ArrivalIn).
func arrivalOf(e *inputsEntry, idx []int, from, to time.Time) (float64, bool) {
	return whatif.ArrivalIn(fitCycles(e, idx), from, to)
}

// mixtureWindow is the cycles of e at idx whose time is in (from, to].
func mixtureWindow(e *inputsEntry, idx []int, from, to time.Time) []whatif.MixtureCycle {
	var out []whatif.MixtureCycle
	for _, i := range idx {
		if at := e.series[i].At; at.After(from) && !at.After(to) {
			out = append(out, e.mixture[i])
		}
	}
	return out
}

// fitCycles is the cycles of e at idx, in idx's order, as the experimental
// models' shared fits read them (whatif.FitCycle): each cycle's rates, its
// latency where e carries one, and its mixture and decode cycles where e
// carries those series.
func fitCycles(e *inputsEntry, idx []int) []whatif.FitCycle {
	out := make([]whatif.FitCycle, len(idx))
	for j, i := range idx {
		s := e.series[i]
		c := whatif.FitCycle{At: s.At, Rate: s.Rate, RateKnown: s.RateKnown, EngineRate: s.EngineRate}
		if len(e.mixture) == len(e.series) {
			c.Mixture = e.mixture[i]
		}
		if len(e.decode) == len(e.series) {
			c.Decode = e.decode[i]
		}
		if i < len(e.latency) {
			// The engines' TPOT histogram is the source's reading of the
			// cycle, however the source summed it.
			c.Latency, c.Router = true, e.latency[i].Router
			c.Decode.EngineTPOT = e.latency[i].EngineTPOT
		}
		out[j] = c
	}
	return out
}

// MaxMixtureBacklog is the largest backlog at which the rank mixture reads a
// step as stationary (whatif.MaxMixtureBacklog).
const MaxMixtureBacklog = whatif.MaxMixtureBacklog

// backlogged is why a step whose backlog is over MaxMixtureBacklog is not
// stationary, or "" where it is (or the rates are not read): the cycles of e
// at idx in (from, to], as whatif.MixtureBacklogged reads them.
func backlogged(e *inputsEntry, idx []int, from, to time.Time) string {
	return whatif.MixtureBacklogged(fitCycles(e, idx), from, to)
}

// fitRankMixture fits the model on the fit entry's cycles at fitIdx, cut into
// steps of step (whatif.FitRankMixtureCycles): each step's inputs pooled over
// its anchor's measurement window, its mean and p90 the router's at the
// anchor. A step that is not stationary (backlogged) is left out.
// With the structural TTFT's level on by its default (levelByDefault), a
// fit window it cannot be fitted on is fitted by v2 alone, and the answer
// says why (rankMixtureQ.levelOff).
func fitRankMixture(fit *inputsEntry, fitIdx []int, step time.Duration, slots int, sw rankMixtureSwitches) (*rankMixtureQ, error) {
	rq, _, err := fitRankMixtureLevelled(fit, fitIdx, step, slots, sw)
	return rq, err
}

// fitRankMixtureLevelled is fitRankMixture, and the steps the model it
// returns was fitted on (fitRankMixtureSteps).
func fitRankMixtureLevelled(fit *inputsEntry, fitIdx []int, step time.Duration, slots int, sw rankMixtureSwitches) (
	*rankMixtureQ, []whatif.MixtureStep, error) {
	rq, steps, err := fitRankMixtureSteps(fit, fitIdx, step, slots, sw)
	if err == nil || !sw.structuralLevel || !sw.levelByDefault {
		return rq, steps, err
	}
	alone := sw
	alone.structuralLevel, alone.levelByDefault = false, false
	rq, steps, aerr := fitRankMixtureSteps(fit, fitIdx, step, slots, alone)
	if aerr != nil {
		return nil, nil, aerr
	}
	rq.levelOff = err.Error()
	return rq, steps, nil
}

// levelAsked says req asks for the structural TTFT's level
// (BacktestRequest.RankMixtureStructuralLevel true), not by its default.
func levelAsked(req BacktestRequest) bool {
	return req.RankMixtureStructuralLevel != nil && *req.RankMixtureStructuralLevel
}

// structuralLevelOf is whether req prices with the structural TTFT's level,
// and whether by its default: the value where req names one; absent, on
// (whatif.DefaultPlannerStructuralLevel) with v2 (TTFTModel rank-mixture,
// the P/D model) where req asks for no tail switch but the slowest pod,
// each other changing or replacing the shape the level reads, and off
// otherwise.
func structuralLevelOf(req BacktestRequest) (on, byDefault bool) {
	if req.RankMixtureStructuralLevel != nil {
		return *req.RankMixtureStructuralLevel, false
	}
	if req.TTFTModel != string(whatif.QueueRankMixture) || req.RankMixtureMeasuredShape || req.RankMixtureFitP90Closure ||
		req.RankMixtureKVWaitMean || req.RankMixturePerRequestSlope || req.RankMixtureStructural {
		return false, false
	}
	return whatif.DefaultPlannerStructuralLevel, whatif.DefaultPlannerStructuralLevel
}

// rankMixtureSwitches are the rank mixture's switches, each independent of
// the other.
type rankMixtureSwitches struct {
	// fitSteps turns on the fit-step fixes (whatif.RankMixtureOptions
	// CleanFitSteps and SharesAtLoad): BacktestRequest.RankMixtureFitSteps,
	// off by default.
	fitSteps bool
	// stratified prices with the stratified service moments
	// (whatif.RankMixtureOptions.StratifiedMoments):
	// BacktestRequest.RankMixtureStratified, on by default.
	stratified bool
	// nlLine fits the variant whatif.QueueRankMixtureNLLine in place of v2
	// (BacktestRequest.TTFTModel); it fits with both switches above on.
	nlLine bool
	// kvHold and remainderSpread are the variant's modes
	// (whatif.RankMixtureOptions KVHold and RemainderSpread):
	// BacktestRequest RankMixtureKVHold and RankMixtureRemainderSpread.
	kvHold, remainderSpread bool
	// remainderServer is the variant's remainder server mode
	// (whatif.RankMixtureOptions.RemainderServer):
	// BacktestRequest.RankMixtureRemainderServer.
	remainderServer bool
	// coordinatorParts is the variant's coordinator parts
	// (whatif.RankMixtureOptions.CoordinatorParts):
	// BacktestRequest.RankMixtureCoordinatorParts.
	coordinatorParts bool
	// minFitWindow is the shortest fit window the model prices from
	// (BacktestRequest.RankMixtureMinFitWindow): 0 is
	// whatif.MinSpreadFitWindow, the default. A model priced from a window
	// under the default is flagged whatif.RankMixtureShortFitWindow.
	minFitWindow time.Duration
	// measuredShape and fitP90Closure are v2's tail switches
	// (whatif.RankMixtureSwitches MeasuredShape and FitP90Closure):
	// BacktestRequest RankMixtureMeasuredShape and RankMixtureFitP90Closure.
	measuredShape, fitP90Closure bool
	// kvWaitMean is v2's KV-wait switch (whatif.RankMixtureSwitches
	// KVWaitMean): BacktestRequest.RankMixtureKVWaitMean.
	kvWaitMean bool
	// perRequestSlope and slowestPod are v2's per-request slope and
	// slowest-pod switches (whatif.RankMixtureSwitches PerRequestSlope and
	// SlowestPod): BacktestRequest RankMixturePerRequestSlope and
	// RankMixtureSlowestPod.
	perRequestSlope, slowestPod bool
	// structural is v2's structural TTFT switch (whatif.RankMixtureSwitches
	// Structural): BacktestRequest.RankMixtureStructural.
	structural bool
	// structuralLevel is v2's switch for the structural TTFT's level with
	// v2's shape (whatif.RankMixtureSwitches StructuralLevel):
	// BacktestRequest.RankMixtureStructuralLevel. levelByDefault says it is
	// on by its default, not asked for: a fit window the structural TTFT
	// cannot be fitted on is then priced by v2 alone (fitRankMixture).
	structuralLevel, levelByDefault bool
	// identSpread is v2's identifiability rule for the spread
	// (whatif.RankMixtureSwitches.IdentSpread):
	// BacktestRequest.RankMixtureIdentSpread.
	identSpread bool
	// shareLoadCurve prices v2's share profile at the load asked
	// (whatif.RankMixtureSwitches.ShareLoadCurve):
	// BacktestRequest.RankMixtureShareLoadCurve, the planner's default
	// where absent (whatif.DefaultRankMixtureShareLoadCurve).
	shareLoadCurve bool
	// agg fits the aggregated model whatif.QueueRankMixtureAgg
	// (BacktestRequest.TTFTModel) on the aggregated pods' engine flags
	// aggEngine (BacktestRequest.AggregatedEngine).
	agg       bool
	aggEngine whatif.AggEngine
	// aggStructural is the aggregated model's structural level
	// (BacktestRequest.RankMixtureAggStructural), validated already.
	aggStructural whatif.AggStructuralMode
	// aggChunked is the aggregated model's chunked-prefill step form
	// (whatif.RankMixtureSwitches.AggChunked):
	// BacktestRequest.RankMixtureAggChunked, the planner's default where
	// absent (whatif.DefaultRankMixtureAggChunked).
	aggChunked bool
}

// aggChunkedDefault is the aggregated model's chunked form where no request
// states it: the planner's default, whatif.DefaultRankMixtureAggChunked. A
// variable so that a test of the aggregated model's own forms can turn it
// off for the main view and the day plan, which take no such request.
var aggChunkedDefault = whatif.DefaultRankMixtureAggChunked

// rankMixtureSwitchesOf is the switches req turns on. The server has set
// an absent rankMixtureStratified to its own default; the CLI's backtest
// always sets it.
func rankMixtureSwitchesOf(req BacktestRequest) rankMixtureSwitches {
	level, byDefault := structuralLevelOf(req)
	return rankMixtureSwitches{fitSteps: req.RankMixtureFitSteps,
		stratified:       stratifiedOf(req.RankMixtureStratified, whatif.DefaultRankMixtureStratified),
		nlLine:           req.TTFTModel == string(whatif.QueueRankMixtureNLLine),
		kvHold:           req.RankMixtureKVHold,
		remainderSpread:  req.RankMixtureRemainderSpread,
		remainderServer:  req.RankMixtureRemainderServer,
		coordinatorParts: req.RankMixtureCoordinatorParts,
		minFitWindow:     minFitWindowOf(req.RankMixtureMinFitWindow),
		measuredShape:    req.RankMixtureMeasuredShape,
		fitP90Closure:    req.RankMixtureFitP90Closure,
		kvWaitMean:       req.RankMixtureKVWaitMean,
		perRequestSlope:  req.RankMixturePerRequestSlope,
		slowestPod:       req.RankMixtureSlowestPod,
		structural:       req.RankMixtureStructural,
		structuralLevel:  level,
		levelByDefault:   byDefault,
		identSpread:      req.RankMixtureIdentSpread,
		shareLoadCurve:   stratifiedOf(req.RankMixtureShareLoadCurve, whatif.DefaultRankMixtureShareLoadCurve),
		agg:              req.TTFTModel == string(whatif.QueueRankMixtureAgg),
		aggEngine:        aggEngineOf(req.AggregatedEngine),
		aggStructural:    aggStructuralOf(req.RankMixtureAggStructural),
		aggChunked:       stratifiedOf(req.RankMixtureAggChunked, aggChunkedDefault)}
}

// aggStructuralOf is the structural level s names, off where it names
// none (the request is validated before it is read).
func aggStructuralOf(s string) whatif.AggStructuralMode {
	mode, err := whatif.ParseAggStructuralMode(s)
	if err != nil {
		return whatif.AggStructuralOff
	}
	return mode
}

// aggEngineOf is the aggregated engine flags e states, none read where nil.
func aggEngineOf(e *whatif.AggEngine) whatif.AggEngine {
	if e == nil {
		return whatif.AggEngine{}
	}
	return *e
}

// model is the model sw fits.
func (sw rankMixtureSwitches) model() whatif.QueueModel {
	if sw.agg {
		return whatif.QueueRankMixtureAgg
	}
	if sw.nlLine {
		return whatif.QueueRankMixtureNLLine
	}
	return whatif.QueueRankMixture
}

// options is the fit's options sw turns on, with slots the prefill
// engine's max-num-seqs: the backtest's fit and the main view's
// (fitMainMixture) read the same.
func (sw rankMixtureSwitches) options(slots int) whatif.RankMixtureOptions {
	return sw.shared().Options(slots)
}

// shared is sw as the shared fit reads it (whatif.RankMixtureSwitches): the
// slo analyzer's v2 TTFT learner fits with the same switches. The held-out
// folds' own spread is the planner's default
// (whatif.DefaultRankMixtureHeldOutFoldSpread), with no request flag.
func (sw rankMixtureSwitches) shared() whatif.RankMixtureSwitches {
	return whatif.RankMixtureSwitches{FitSteps: sw.fitSteps, Stratified: sw.stratified, NLLine: sw.nlLine,
		KVHold: sw.kvHold, RemainderSpread: sw.remainderSpread, RemainderServer: sw.remainderServer, MinFitWindow: sw.minFitWindow,
		CoordinatorParts: sw.coordinatorParts && sw.nlLine, Agg: sw.agg, Engine: sw.aggEngine, AggStructural: sw.aggStructural, AggChunked: sw.agg && sw.aggChunked, HeldOutFoldSpread: whatif.DefaultRankMixtureHeldOutFoldSpread,
		MeasuredShape: sw.measuredShape, FitP90Closure: sw.fitP90Closure,
		KVWaitMean: sw.kvWaitMean, PerRequestSlope: sw.perRequestSlope, SlowestPod: sw.slowestPod, Structural: sw.structural,
		StructuralLevel: sw.structuralLevel, IdentSpread: sw.identSpread, ShareLoadCurve: sw.shareLoadCurve}
}

// fallback is sw for the table's fallback model f, fitted in the place of
// a model that abstained: without the variant's modes (KV hold, the
// remainder's spread and server), and, for the variant or the aggregated
// model, without v2's tail switches, which neither takes.
func (sw rankMixtureSwitches) fallback(f string) rankMixtureSwitches {
	fw := sw
	fw.nlLine, fw.agg = f == string(whatif.QueueRankMixtureNLLine), f == string(whatif.QueueRankMixtureAgg)
	fw.kvHold, fw.remainderSpread, fw.remainderServer = false, false, false
	if fw.nlLine || fw.agg {
		fw.measuredShape, fw.fitP90Closure, fw.kvWaitMean, fw.perRequestSlope = false, false, false, false
		fw.slowestPod, fw.structural, fw.structuralLevel, fw.levelByDefault = false, false, false, false
	}
	return fw
}

// stratifiedOf is a request's rankMixtureStratified: the value where it
// names one, def where it is absent.
func stratifiedOf(asked *bool, def bool) bool {
	if asked == nil {
		return def
	}
	return *asked
}

// fitRankMixtureSteps is fitRankMixture, and the steps it fitted on.
func fitRankMixtureSteps(fit *inputsEntry, fitIdx []int, step time.Duration, slots int, sw rankMixtureSwitches) (
	*rankMixtureQ, []whatif.MixtureStep, error) {
	if len(fit.mixture) != len(fit.series) {
		return nil, nil, InputErrorf("the experimental TTFT model %s needs the recording's per-rank series, which this source did not give",
			sw.model())
	}
	f, steps, err := whatif.FitRankMixtureCycles(fitCycles(fit, fitIdx), step, slots, sw.shared())
	if err != nil {
		return nil, nil, InputError{Err: err}
	}
	return &rankMixtureQ{m: f.M, report: f.Report, fitPrefill: podsOf(f.M, actualOf(seriesAt(fit.series, fitIdx)))}, steps, nil
}

// podsOf is the pods the rank mixture's shares split a rate over: the
// prefill pods, or an aggregated model's (decode-role) pods.
func podsOf(m whatif.RankMixture, c FleetCounts) int {
	if m.Step != nil {
		return c.Decode
	}
	return c.Prefill
}

// abstainedMixture is the model abstaining for why.
func abstainedMixture(why string) *rankMixtureQ {
	f := whatif.AbstainedRankMixture(why)
	return &rankMixtureQ{m: f.M, report: f.Report}
}

// identified is rq, or rq abstaining where an identifiability check fails
// (whatif.RankMixtureFitted.Identified): the model prices only what its
// inputs identify.
func (rq *rankMixtureQ) identified() *rankMixtureQ {
	rq.report = (&whatif.RankMixtureFitted{M: rq.m, Report: rq.report}).Identified().Report
	return rq
}

// mixturePriced says the rank mixture priced the step's TTFT.
func (q *backtestQuestion) mixturePriced(out BacktestStep) bool {
	return q.mixture != nil && out.RankMixture != nil && out.RankMixture.Refused == "" && !out.RankMixture.Abstained
}

// assumedLines is the model's assumed lines for the answer.
func (rq *rankMixtureQ) assumedLines() []string {
	if rq.report.Abstained != "" {
		return []string{fmt.Sprintf("experimental TTFT model %s abstained (%s): every TTFT is the planner's own, flagged %s",
			rq.report.Model, rq.report.Abstained, whatif.RankMixtureAbstained)}
	}
	out := []string{rq.report.Assumed + "; spread fitted on the fit window's self-check folds so that their median p90 ratio is 1 " +
		"(p95 is not fitted); every TTFT is flagged " + string(whatif.RankMixtureTTFT) + " and is OUTSIDE VALIDATED REGION"}
	if rq.report.Structural != nil {
		out[0] = rq.report.Assumed + fmt.Sprintf("; nothing calibrated to the router's spread (the fit window prices its own "+
			"mean at %.3g of measured); every TTFT is flagged %s and %s and is OUTSIDE VALIDATED REGION",
			rq.report.Structural.FitMean, whatif.RankMixtureTTFT, whatif.RankMixtureStructural)
	}
	if rq.report.ZParts != nil {
		out[0] = rq.report.Assumed + fmt.Sprintf("; nothing calibrated to the router (the fit window prices its own mean at %.3g of "+
			"measured); every TTFT is flagged %s and is OUTSIDE VALIDATED REGION", rq.report.FitMean, whatif.RankMixtureTTFT)
	}
	if len(rq.report.BetaUnidentified) > 0 {
		out = append(out, fmt.Sprintf("the fit window's prompts did not spread: the prompt term's %s slope is 0, its cost held in a0 at the "+
			"prompts read", strings.Join(rq.report.BetaUnidentified, ", ")))
	}
	if rq.report.ServiceProportional {
		out = append(out, "the fit window's prompts did not spread: the prefill service is taken proportional to the computed prompt, "+
			"read at the prompts it was measured at")
	}
	if rq.report.SpreadDefaulted {
		out = append(out, fmt.Sprintf("the fit window is shorter than %s: the prompt term's spread is 1, not calibrated", rq.report.Window()))
	}
	switch {
	case rq.report.IdentSpread:
		out = append(out, identSpreadLine(rq.report))
	case rq.report.ShortFitWindow:
		out = append(out, fmt.Sprintf("the fit window is shorter than %s, priced all the same down to the %s asked: every TTFT the "+
			"model prices is also flagged %s", whatif.MinSpreadFitWindow, rq.report.Window(), whatif.RankMixtureShortFitWindow))
	}
	out = append(out, tailLines(rq.report)...)
	if rq.levelOff != "" {
		out = append(out, fmt.Sprintf("the structural TTFT's level, on by default for v2 (provisional: client CV), was not "+
			"fitted (%s): v2 prices alone, and no TTFT is flagged %s", rq.levelOff, whatif.RankMixtureStructuralLevel))
	}
	if rq.report.SpreadFloored {
		out = append(out, fmt.Sprintf("the folds fitted the prompt term's spread under %g: it is priced at %g", whatif.MinSpread, whatif.MinSpread))
	}
	if rq.report.EvenWithinRows > 0 {
		out = append(out, fmt.Sprintf("%d prefill ranks' own request rates are not in the recording: each row's rate is split evenly "+
			"between its ranks, so the share profile is flatter than the fleet's", rq.report.EvenWithinRows))
	}
	return out
}

// identSpreadLine is the assumed line for a fit made under v2's
// identifiability rule (whatif.RankMixtureReport.IdentSpread): the fit
// window's length, whether it is under the default minimum, whether the
// spread was fitted or priced at 1, and the rate above which a figure is
// extrapolated.
func identSpreadLine(r whatif.RankMixtureReport) string {
	line := fmt.Sprintf("v2's identifiability rule for the spread is on (--rank-mixture-ident-spread): the fit window is %s",
		r.Span().Round(time.Second))
	if r.ShortFitWindow {
		line += fmt.Sprintf(", shorter than %s, and is priced all the same: every TTFT the model prices is also flagged %s",
			whatif.MinSpreadFitWindow, whatif.RankMixtureShortFitWindow)
	}
	if r.SpreadUnidentified {
		line += fmt.Sprintf("; the self-check folds did not solve for the prompt term's spread, so it is priced at 1 and every TTFT "+
			"is also flagged %s", whatif.RankMixtureSpreadUnidentified)
	} else {
		line += fmt.Sprintf("; the prompt term's spread is fitted on it, floored at %g", whatif.MinSpread)
	}
	return line + fmt.Sprintf("; a TTFT priced above the fit window's highest step rate, %.3g requests a second, is flagged %s",
		r.FitTopRate, whatif.RankMixtureLoadExtrapolated)
}

// price prices one test step's TTFT at each of backtestStats from the
// cycles of its window, over a step of stepSeconds, on testPrefill prefill
// pods (rateScale). ok is false where the model refused.
func (rq *rankMixtureQ) price(cycles []whatif.MixtureCycle, at time.Time, stepSeconds float64, testPrefill int) ([]Figure, RankMixtureCheck, bool) {
	return rq.priceStep(whatif.MixtureStepOf(cycles, at), stepSeconds, testPrefill)
}

// priceStep is price on a step already pooled. The aggregated model prices
// it at its own load (whatif.RankMixture.AtStep) and at the router's
// arrivals where the step read them (MixtureStep.PriceRate), flagged
// whatif.AggregatedAtCompletions where it did not. The structural TTFT
// prices it at its own measured inputs and its own rate: it reads the
// step's pods, not the fitted ranks' shares, so the rate is not scaled to
// the fit's pods. The structural TTFT's level (StructuralLevel) is the
// step's own too, but v2's shape under it is drawn at the rate scaled to
// the fit's pods, as v2 alone is (whatif.RankMixture.AtScaledStep). The
// load-extrapolation flag reads the rate scaled to the fit's pods in
// either case, as the fit's top rate is.
func (rq *rankMixtureQ) priceStep(st whatif.MixtureStep, stepSeconds float64, testPrefill int) ([]Figure, RankMixtureCheck, bool) {
	m, rate := rq.m, st.Rate
	var extra []whatif.Flag
	if m.Step != nil {
		m = m.AtStep(st)
		var known bool
		if rate, known = st.PriceRate(); !known {
			extra = append(extra, whatif.AggregatedAtCompletions)
		}
	}
	scale := rq.rateScale(testPrefill)
	fitRate := rate * scale
	switch {
	case m.Structural != nil:
		m, scale = m.AtStep(st), 1
	case m.StructuralLevel != nil:
		m = m.AtScaledStep(st, scale)
	}
	d, u := m.Draws(rate*scale, rq.computedAt(st, testPrefill), st.Prompt, whatif.DefaultMixtureDraws)
	if u != nil {
		return nil, RankMixtureCheck{Refused: u.Error(), Saturated: u.Reason == whatif.Saturated}, false
	}
	c := d.Checks
	chk := RankMixtureCheck{RelaxationSeconds: c.Relaxation, KVOutside: c.KVOutside, AdmissionShare: c.AdmissionShare,
		BusiestRhoK: c.BusiestRhoK, AdmissionWait: c.AdmissionWait, TailIndex: c.TailIndex, ServiceTailIndex: c.ServiceTailIndex,
		HeavyTraffic: c.HeavyTraffic}
	if m.Step != nil {
		chk.QueuePrefill = d.QueuePrefillMean()
		chk.MeasuredQueuePrefill, _ = whatif.MeasuredQueuePrefill(st)
	}
	if len(c.Rho) > 0 {
		chk.BusiestRho = slices.Max(c.Rho)
	}
	flags := append(append(append([]whatif.Flag{whatif.RankMixtureTTFT}, rq.report.ShortFlags()...), c.Flags(stepSeconds)...), extra...)
	if rq.report.FitTopRate > 0 && fitRate > rq.report.FitTopRate*(1+1e-9) {
		flags = append(flags, whatif.RankMixtureLoadExtrapolated)
	}
	qs := []float64{}
	for _, q := range backtestStats {
		if q != 0 {
			qs = append(qs, q)
		}
	}
	f := m.AggChunkedStats(d, qs...)
	mean, quant := f.Mean, f.Quantiles
	if s := aggStructuralOfModel(m); s != nil {
		level, ok := s.Level(st)
		switch {
		case rq.rateScale(testPrefill) != 1:
			return nil, RankMixtureCheck{Refused: "the structural level reads the step's measured hop and queue: it prices the step at its own pods only"}, false
		case !ok || !(level > 0) || !(mean > 0):
			return nil, RankMixtureCheck{Refused: "the structural level has no serving pod to read at this step"}, false
		}
		if s.Mode.OwnSpread() {
			q, why := s.SpreadQuantiles(st, level, qs...)
			if why != "" {
				return nil, RankMixtureCheck{Refused: why}, false
			}
			quant = q
		} else {
			r := level / mean
			for i := range quant {
				quant[i] *= r
			}
		}
		mean = level
		flags = append(flags, whatif.RankMixtureAggStructural)
	}
	out := make([]Figure, len(backtestStats))
	j := 0
	for i, q := range backtestStats {
		v := mean
		if q != 0 {
			v = quant[j]
			j++
		}
		out[i] = figureOf(whatif.Answer{Value: v, Flags: flags}, unitSeconds, true)
	}
	return out, chk, true
}

// priceMixture sets a step's TTFT from the rank mixture: its figures in
// pred's place, no bound, and the step's relaxation and settling from the
// model's busiest rank. Where the model refused, the planner's figures
// stand, flagged with the experimental model. It refuses a step that is not
// stationary (backlogged): the model prices a steady state, and a step whose
// backlog grows has none.
func (q *backtestQuestion) priceMixture(pred *prediction, out *BacktestStep, st stepOf) {
	if q.mixture.report.Abstained != "" {
		out.RankMixture = &RankMixtureCheck{Abstained: true}
		for i := range pred.ttft {
			if !slices.Contains(pred.ttft[i].Flags, string(whatif.RankMixtureAbstained)) {
				pred.ttft[i].Flags = append(pred.ttft[i].Flags, string(whatif.RankMixtureAbstained))
			}
		}
		return
	}
	at := q.test.series[st.anchor].At
	var figs []Figure
	var chk RankMixtureCheck
	ok := false
	switch why := backlogged(q.test, st.window, st.windowStart, at); {
	case q.mixture.m.Step != nil:
		// The aggregated model is priced at the step's arrivals first: a
		// step past the knee is refused as saturated, which a backlog is
		// the sign of, and only a step it prices is then read for one.
		ms := whatif.MixtureStepOf(mixtureWindow(q.test, st.window, st.windowStart, at), at)
		ms.Arrival, ms.ArrivalKnown = arrivalOf(q.test, st.window, st.windowStart, at)
		figs, chk, ok = q.mixture.priceStep(ms, st.windowSeconds, podsOf(q.mixture.m, actualOf(seriesAt(q.test.series, st.window))))
		chk.Arrival = ms.Arrival
		if ok && why != "" {
			figs, chk.Refused, ok = nil, why, false
		}
	case why != "":
		chk.Refused = why
	default:
		testPrefill := actualOf(seriesAt(q.test.series, st.window)).Prefill
		figs, chk, ok = q.mixture.price(mixtureWindow(q.test, st.window, st.windowStart, at), at, st.windowSeconds, testPrefill)
	}
	out.RankMixture = &chk
	if !ok {
		for i := range pred.ttft {
			if !slices.Contains(pred.ttft[i].Flags, string(whatif.RankMixtureTTFT)) {
				pred.ttft[i].Flags = append(pred.ttft[i].Flags, string(whatif.RankMixtureTTFT))
			}
		}
		return
	}
	for i := range pred.ttft {
		pred.ttft[i] = validate(figs[i], whatif.FigureTTFT, backtestStats[i], whatif.FigureClass{}, 0)
		pred.ttftBound[i] = nil
	}
	out.RelaxationSeconds = ptr(chk.RelaxationSeconds)
	out.Unsettled = !settles(chk.RelaxationSeconds, st.windowSeconds)
}

// tailLines is the assumed lines of v2's tail switches
// (whatif.RankMixtureReport MeasuredShape to StructuralLevel): none where
// all are off.
func tailLines(r whatif.RankMixtureReport) []string {
	var out []string
	if r.MeasuredShape {
		out = append(out, fmt.Sprintf("the non-queue part's shape is drawn from its measured parts (the prefill engine's pre-queue "+
			"overhead, the decode engine's first token and the router's remainder, as v2nl-line draws them) at v2's fitted level, so "+
			"each step's mean is v2's (--rank-mixture-measured-shape), at scale %.3g: every TTFT is also flagged %s",
			r.ShapeScale, whatif.RankMixtureMeasuredShape))
	}
	if r.FitP90Closure && r.Structural != nil {
		line := fmt.Sprintf("the fit window's own p90 gap is closed by the shape's scale, which moves no mean "+
			"(--rank-mixture-fit-p90-closure): its median p90 ratio %.3g before, %.3g after, at scale %.3g; the structural "+
			"TTFT's level is its own costs, so a0 has no floor", r.FitP90Before, r.FitP90, r.ShapeScale)
		if r.ShapeScaleAtBound {
			line += "; the shape's scale did not close the p90 and is its bound"
		}
		out = append(out, line+": every TTFT is also flagged "+string(whatif.RankMixtureFitP90Closed))
	}
	if r.FitP90Closure && r.Structural == nil {
		line := fmt.Sprintf("the fit window's own p90 gap is closed after the spread's bisection (--rank-mixture-fit-p90-closure): "+
			"its median p90 ratio %.3g before, %.3g after; a0 is floored at the fixed latency the window measures outside the prefill "+
			"queue, the prefill engine's pre-queue overhead plus the router's hop, %.3g s", r.FitP90Before, r.FitP90, r.A0Floor)
		switch {
		case r.A0FloorAboveMean:
			line += ", which a0 was raised to; the spread reached its floor first, so the fit window's mean reads high"
		case r.A0Floored:
			line += ", which a0 was raised to, the spread re-solved to hold the fit window's mean"
		}
		if r.ShapeScaleAtBound {
			line += "; the measured shape's scale did not close the p90 and is its bound"
		}
		out = append(out, line+": every TTFT is also flagged "+string(whatif.RankMixtureFitP90Closed))
	}
	if r.KVWaitMean {
		out = append(out, "the KV-deferral wait is fitted to the engines' measured queue-time mean and P(q > 0.3 s) in place of "+
			"the 0.3 s and 1 s edges (--rank-mixture-kv-wait-mean): every TTFT is also flagged "+string(whatif.RankMixtureKVWaitMean))
	}
	if r.PerRequestSlope {
		line := fmt.Sprintf("each request's prompt moves its non-queue part at %.3g us a token about its step's mean, the slope the "+
			"fit window's steps show within them, in place of the between-step %.3g us, which sets the level only, so each "+
			"step's mean is v2's (--rank-mixture-per-request-slope)", 1e6*r.PerRequestSlopeValue, 1e6*r.PerRequestSlopeBetween)
		if r.PerRequestSlopeOff != "" {
			line += "; the relation was not read (" + r.PerRequestSlopeOff + "), so the slope is the between-step one"
		}
		out = append(out, line+": every TTFT is also flagged "+string(whatif.RankMixturePerRequestSlope))
	}
	switch {
	case r.SlowestPod:
		out = append(out, fmt.Sprintf("the TTFT's p90 and p95 are read at the slowest pod, %.3g of the router's mean above the pool "+
			"as the fit window's per-pod TTFT measures it, the mean the pool's (--rank-mixture-slowest-pod): every TTFT is also "+
			"flagged %s", r.SlowestPodExcess, whatif.RankMixtureSlowestPod))
	case r.SlowestPodOff != "":
		out = append(out, "the TTFT's quantiles stay pooled (--rank-mixture-slowest-pod): "+r.SlowestPodOff)
	}
	if s := r.Structural; s != nil {
		out = append(out, structuralLine(*s))
	}
	if s := r.StructuralLevel; s != nil {
		out = append(out, structuralLevelLine(*s))
	}
	return out
}

// structuralLine is the structural TTFT's assumed line: what it prices, and
// each cost's n_eff, fitted, held or not known.
func structuralLine(s whatif.RankMixtureStructuralReport) string {
	return costsLine(s, fmt.Sprintf("v2's a0, prompt slope, KV-deferral wait and prefill queue are replaced by the structural "+
		"TTFT (--rank-mixture-structural): %.3g s fixed, the router's hop (%.3g s where the step records none), the step's measured "+
		"engine queue and each token tier's cost, fitted across the prefill pods within each step (%d pod readings on %d steps)",
		s.Fixed, s.Hop, s.Rows, s.Steps), whatif.RankMixtureStructural)
}

// structuralLevelLine is the assumed line of the structural TTFT's level
// with v2's shape (--rank-mixture-structural-level): the level, each cost
// as structuralLine gives it, and the fit window's mean at that level.
func structuralLevelLine(s whatif.RankMixtureStructuralReport) string {
	return costsLine(s, fmt.Sprintf("each step's mean is moved onto the structural TTFT's level, and each quantile by the same "+
		"ratio, so every quantile over the mean is v2's (--rank-mixture-structural-level, on by default for v2, provisional: "+
		"client CV): %.3g s fixed, the router's hop (%.3g s "+
		"where the step records none), the step's measured engine queue and each token tier's cost, fitted across the prefill pods "+
		"within each step (%d pod readings on %d steps; the fit window prices its own mean at %.3g of measured)", s.Fixed, s.Hop,
		s.Rows, s.Steps, s.FitMean), whatif.RankMixtureStructuralLevel)
}

// costsLine is head, then each of s's costs with its n_eff, fitted, held or
// not known, then the flags every TTFT carries: flag, and
// RankMixtureStructuralHeld where a cost was held.
func costsLine(s whatif.RankMixtureStructuralReport, head string, flag whatif.Flag) string {
	parts := []string{head}
	held := false
	for _, c := range []struct {
		name string
		t    whatif.RankMixtureTokenCost
	}{{"uncached", s.Uncached}, {"device-cached", s.DeviceCached}, {"host-cached", s.HostCached}} {
		switch {
		case c.t.Fitted:
			parts = append(parts, fmt.Sprintf("%s %.3g us a token (n_eff %.0f)", c.name, 1e6*c.t.Cost, c.t.NEff))
		case c.t.Held:
			held = true
			parts = append(parts, fmt.Sprintf("%s %.3g us a token, held at its previous value (n_eff %.0f, under %g)", c.name,
				1e6*c.t.Cost, c.t.NEff, whatif.MinStructuralNEff))
		default:
			parts = append(parts, fmt.Sprintf("%s not known (%s): a step with such tokens is refused", c.name, c.t.Off))
		}
	}
	line := strings.Join(parts, "; ") + ": every TTFT is also flagged " + string(flag)
	if held {
		line += " and " + string(whatif.RankMixtureStructuralHeld)
	}
	return line
}

// aggStructuralOfModel is m's structural level where it was fitted and
// identified; nil where it is off (whatif.AggStructural).
func aggStructuralOfModel(m whatif.RankMixture) *whatif.AggStructural {
	if m.Step == nil || m.Step.Structural == nil || m.Step.Structural.Unidentified != "" {
		return nil
	}
	return m.Step.Structural
}
