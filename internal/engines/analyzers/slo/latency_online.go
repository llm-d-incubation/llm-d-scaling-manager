package slo

import (
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/go-logr/logr"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/logging"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/metrics"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils"
)

// SwitchOnlineLatency is the replay switch for the online latency learner
// (llm-d-incubation/llm-d-scaling-manager#169): on, the analyzer publishes a
// TTFT and a TPOT for every model it judges, every cycle a recent router (or,
// with none, engine) reading stands, whether or not a model of its own priced
// one, and may size a variant its own model left with no data.
//
//   - The figure at the running fleet is the anchor: an exponentially
//     weighted mean (onlineAnchorTau) of ln of the measured figure, per
//     statistic, with a band from the recent dispersion of the readings
//     about it (whatif.OnlineAnchor), published under learner "online" with
//     reason "anchored". It needs no fitted line, so a light load, where
//     every pod sits below the ITL band, publishes too.
//   - The load-invariant parameters are learned online from the same rows
//     (whatif.OnlineLine, recursive least squares with forgetting,
//     onlineParamTau): the decode batch's ITL line, ITL = α + β·n, n the
//     batch per decode pod (prefill.DecodeBatch); and the prefill pod's
//     unshared work on its effective prompt, S = s0 + c·P, read where its
//     engine queue was empty (prefill.QueueFreeWork). The request mix (P)
//     is an input, not a parameter.
//   - A figure at another pod count is the anchor plus the model's delta: β
//     times the change in the batch per pod for a TPOT, the processor-sharing
//     sojourn S/(1 − λS) at the new load per pod less at the current one for
//     a TTFT. A slope not identified (too few readings, too little batch
//     spread) is the last identified one within onlineParamTau, as a prior
//     whose standard error is the slope itself (reason slope-prior); with
//     none, no slope is assumed: more pods read at most the anchor, fewer
//     pods have no upper bound.
//   - Sizing, only where the analyzer's own model left a variant no-data:
//     the least pod count whose band's upper bound meets the target. A count
//     below the running one only on the model: for a TPOT an identified ITL
//     slope, for a TTFT the measured mean work (on the effective prompt
//     where its slope is identified, its mean otherwise), and in both the
//     load per pod asked inside the range learned; otherwise a variant the
//     upper bound meets the target at its running count stays no-data, so
//     an anchored or prior-only figure never holds or shrinks a fleet. An
//     ask stands only on the anchor it reads having been read on the fleet
//     running now, that fleet unchanged for a router window and an anchor
//     time constant (onlineFleetSettle), in a window no transient excludes;
//     a count below it only on an operating point read within a minute;
//     an aggregated variant both objectives judge is held or shrunk only
//     where both ask it (jointAsk).
//
// Off from the constructor; the planner's replay turns it on
// (learnreplay.PlannerSwitches), so a replay of a recording runs the same
// learner over the same cycles. The analyzer only observes (the engine
// excludes slo from the composite), so on it moves this analyzer's series
// and its own demand and target series, never a replica count.
const SwitchOnlineLatency = "slo-online-latency"

const (
	// onlineAnchorTau is the anchor's forgetting time constant: four 15 s
	// cycles, over router readings that are themselves 5-minute windows.
	onlineAnchorTau = time.Minute
	// onlineParamTau is the parameters' forgetting time constant, the joint
	// window's retention (prefill.JointWindow).
	onlineParamTau = time.Hour
	// onlineAnchorMaxAge is how long an anchor not read again is published:
	// two router windows.
	onlineAnchorMaxAge = 10 * time.Minute
	// onlineBandLag is how far ahead a figure's band is calibrated, its
	// readings scored against the anchor as it stood one router window
	// before (whatif.OnlineAnchor.Lag): the router's windows of 15 s cycles
	// overlap, so a band read cycle on cycle holds the next cycle and not
	// the next window (on the client day 41 % of TTFT p90 figures five
	// minutes on, where it reads 80 % at this lag). onlineBandTau is the
	// forgetting of that spread: half an hour of windows.
	onlineBandLag = time.Duration(defaultRouterWindowSeconds) * time.Second
	onlineBandTau = 30 * time.Minute
	// onlineBandFloor is the least anchor band, in log units: 5 %.
	onlineBandFloor = 0.05
	// onlineMinEff is the fewest effective readings a slope is identified
	// from, and onlineMinSpread the least relative spread of x
	// (prefill.JointWindow's spread rule). An effective reading is one
	// independent minute (onlineCycleShare), whatever the pods and cycles
	// in it.
	onlineMinEff    = 10
	onlineMinSpread = 0.1
	// onlinePointMaxAge is how old the operating point (the batch per
	// decode pod, the rate and prompt per prefill pod) may be for a figure
	// at fewer pods: one reading window. The batch and the rate are read
	// only from a pod at its batch and with an empty queue, so as load
	// rises they stop being read and freeze at the light load; a shrink
	// priced from them would understate the load per pod it asks.
	onlinePointMaxAge = onlineReadingWindow
	// onlineMaxAskFactor bounds the pod counts searched, as the prefill ask
	// does (maxPrefillAskFactor).
	onlineMaxAskFactor = maxPrefillAskFactor
)

// The reasons of an online figure: the published one is anchored; a sized
// one names what its delta rests on.
const (
	onlineReasonAnchored   = "anchored"
	onlineReasonModel      = string(whatif.EstimateModel)
	onlineReasonSlopePrior = "slope-prior"
	onlineReasonBound      = "bound"
	// onlineReasonUnmetAtMax is an ask over the target at every count
	// searched, answered at the largest (SwitchAlwaysAnswer).
	onlineReasonUnmetAtMax = string(whatif.SLOUnmetAtMax)
)

// reasonOnlineSized is the Reason of a variant sized by the online learner.
const reasonOnlineSized = "slo-online"

// onlineModel is one model's online latency state, keyed namespace|model.
type onlineModel struct {
	// always is SwitchAlwaysAnswer as the analyzer holds it this cycle: an
	// ask over the target at every count searched answers the largest.
	always bool
	// anchors is each measured figure's anchor, by objective|statistic.
	anchors map[string]*whatif.OnlineAnchor
	// itl is the decode batch's ITL line, x the batch per pod; work the
	// prefill pod's unshared work on its effective prompt; load the same
	// work on the load per prefill pod, read only for the range of loads
	// learned.
	itl, work, load whatif.OnlineLine
	// batch and lambda are the operating point's batch per decode pod and
	// request rate per prefill pod, anchors of their own.
	batch, lambda whatif.OnlineAnchor
	// prompt is the operating point's effective prompt.
	prompt whatif.OnlineAnchor
	// slopePrior is the last identified β and when; it expires
	// onlineParamTau after.
	slopePrior   float64
	slopePriorAt time.Time
	// ttftTag and tpotTag are the engines each role's parameters were
	// learned on: a change of one forgets that role's (the work, or the
	// ITL line and its prior). A cycle that resolves no variant of a role
	// (a rollout, a second variant serving briefly) leaves its tag as it
	// was.
	ttftTag, tpotTag string
	// source is the cycle's reading (onlineSourceRouter, or
	// onlineSourceEngine with none): the anchors are kept per source, so
	// an engine's mean never folds into a router's figure, nor the spread
	// between them into the band.
	source string
	// anchorFleet is the running count of the objective's variant when
	// each anchor last read, by anchor key: an ask stands only where the
	// anchor it reads was read on the running count, never on a figure
	// measured on another fleet.
	anchorFleet map[string]int
	// fleets is each objective's running count and since when it has
	// stood: an ask waits a router window and an anchor time constant
	// after any change, up or down, so the router's window no longer
	// holds the fleet before it.
	fleets map[string]onlineFleet
	seen   time.Time
}

// onlineFleet is a running count and since when it has stood.
type onlineFleet struct {
	n     int
	since time.Time
}

// onlineFleetSettle is how long a running count stands before an ask reads
// it: a router window, whose readings then hold no other fleet, and the
// anchor's time constant, by which its mean has moved to them.
const onlineFleetSettle = onlineBandLag + onlineAnchorTau

func newOnlineModel() *onlineModel {
	m := &onlineModel{anchors: map[string]*whatif.OnlineAnchor{}, anchorFleet: map[string]int{},
		fleets: map[string]onlineFleet{}, source: onlineSourceRouter}
	m.resetParams()
	m.batch.Tau, m.lambda.Tau, m.prompt.Tau = onlineAnchorTau, onlineAnchorTau, onlineAnchorTau
	return m
}

func (m *onlineModel) resetParams() {
	m.resetTPOTParams()
	m.resetTTFTParams()
}

// resetTPOTParams forgets the decode side's parameters: the ITL line and
// its prior.
func (m *onlineModel) resetTPOTParams() {
	m.itl = whatif.OnlineLine{Tau: onlineParamTau}
	m.slopePrior, m.slopePriorAt = 0, time.Time{}
}

// resetTTFTParams forgets the prefill side's: its work, on prompt and on
// load.
func (m *onlineModel) resetTTFTParams() {
	m.work = whatif.OnlineLine{Tau: onlineParamTau}
	m.load = whatif.OnlineLine{Tau: onlineParamTau}
}

// retag files t, the engines a role's variant runs this cycle, under have,
// and reports whether it differs from the ones the role's parameters were
// learned on; an empty t (no variant resolved) changes nothing.
func retag(have *string, t string) bool {
	if t == "" || t == *have {
		return false
	}
	changed := *have != ""
	*have = t
	return changed
}

// The sources an anchor reads.
const (
	onlineSourceRouter = "router"
	onlineSourceEngine = "engine"
)

// anchorKey is the key of the anchor of objective at statistic under the
// cycle's source: the router's under objective|statistic, the engines'
// with the source appended.
func (m *onlineModel) anchorKey(objective, statistic string) string {
	k := objective + "|" + statistic
	if m.source != onlineSourceRouter {
		k += "|" + m.source
	}
	return k
}

func (m *onlineModel) anchor(objective, statistic string) *whatif.OnlineAnchor {
	k := m.anchorKey(objective, statistic)
	a := m.anchors[k]
	if a == nil {
		a = &whatif.OnlineAnchor{Tau: onlineAnchorTau, Lag: onlineBandLag, VarTau: onlineBandTau}
		m.anchors[k] = a
	}
	return a
}

// onlineCycle is what one cycle's online pass read and gave, for its log
// line and the sizing.
type onlineCycle struct {
	ttftVariant, tpotVariant string
	source                   string
	predicted                []metrics.SLOPrediction
	tpotAsk, ttftAsk         int
	tpotReason, ttftReason   string
	// tpotTarget and ttftTarget say each objective has a target, and
	// tpotRunning and ttftRunning are its variant's running count: an
	// aggregated variant both objectives judge is held or shrunk only where
	// both ask it (sizeOnline).
	tpotTarget, ttftTarget   bool
	tpotRunning, ttftRunning int
}

// onlineStat is a statistic the online learner anchors: its name and
// quantile (0 the mean).
type onlineStat struct {
	name string
	q    float64
}

// onlineStats is the statistics anchored for an objective: the published
// ones, and the TTFT objective's own percentile where it is another.
func onlineStats(objective string, slo *config.SLOPolicy) []onlineStat {
	out := []onlineStat{{constants.SLOStatisticMean, 0}, {constants.SLOStatisticP90, 0.9}, {constants.SLOStatisticP95, 0.95}}
	if objective == constants.SLOObjectiveTTFT && slo != nil && slo.TTFT != nil {
		if p := slo.TTFTPercentile(); p != 90 && p != 95 && p > 0 && p < 100 {
			out = append(out, onlineStat{"p" + strconv.Itoa(p), float64(p) / 100})
		}
	}
	return out
}

// routerFigure is the router's measured figure of objective at statistic s
// over its window, as the planner reads a step's (whatif.LatencyHistOf): the
// mean from the histogram's sum and count, a percentile from its buckets,
// each from at least minSamples requests.
func routerFigure(rl *domain.RouterLatency, objective string, s onlineStat) (float64, bool) {
	if rl == nil || !(rl.WindowSeconds > 0) {
		return 0, false
	}
	buckets, sum, count := rl.TTFTBuckets, rl.TTFTSumRate, rl.TTFTCountRate
	if objective == constants.SLOObjectiveTPOT {
		buckets, sum, count = rl.TPOTBuckets, rl.TPOTSumRate, rl.TPOTCountRate
	}
	if s.q == 0 {
		if count*rl.WindowSeconds < minSamples(0) || !(sum > 0) {
			return 0, false
		}
		return sum / count, true
	}
	h, ok := whatif.LatencyHistOf(buckets)
	if !ok || h.Total*rl.WindowSeconds < minSamples(int(math.Round(s.q*100))) {
		return 0, false
	}
	v := h.Quantile(s.q)
	return v, v > 0 && !math.IsInf(v, 0)
}

// onlineVariants is the model's TTFT variant (its one serving prefill
// variant on P/D, its one serving variant otherwise) and its TPOT variant
// (its one serving generating variant), "" where not exactly one serves.
func onlineVariants(fleet fleetReading) (ttft, tpot string) {
	var prefills, generating []string
	for _, vs := range fleet.variants {
		if fleet.ready[vs.VariantName] == 0 {
			continue
		}
		if domain.CanonicalRole(vs.Role) == domain.RolePrefill {
			prefills = append(prefills, vs.VariantName)
		} else {
			generating = append(generating, vs.VariantName)
		}
	}
	if len(generating) == 1 {
		tpot = generating[0]
	}
	switch {
	case fleet.disaggregated && len(prefills) == 1:
		ttft = prefills[0]
	case !fleet.disaggregated:
		ttft = tpot
	}
	return ttft, tpot
}

// servingRows is the Ready, non-pool rows of variant.
func servingRows(input domain.AnalyzerInput, variant string) []domain.ReplicaMetrics {
	var out []domain.ReplicaMetrics
	for _, rm := range input.ReplicaMetrics {
		if rm.VariantName == variant && rm.Ready && !rm.FromWarmPool {
			out = append(out, rm)
		}
	}
	return out
}

// observeOnline folds the cycle into the model's online state and returns
// the cycle's figures at the running fleet, and the asks the sizing reads;
// nil with the switch off. excluded names the objectives whose window a
// transient excludes: their anchors are not read this cycle.
func (a *Analyzer) observeOnline(input domain.AnalyzerInput, fleet fleetReading, rl *domain.RouterLatency,
	slo *config.SLOPolicy, excluded map[string]bool, now time.Time) *onlineCycle {
	if !a.onlineLatency {
		return nil
	}
	out := &onlineCycle{source: onlineSourceRouter}
	out.ttftVariant, out.tpotVariant = onlineVariants(fleet)
	var ttftRows, tpotRows []domain.ReplicaMetrics
	if out.ttftVariant != "" {
		ttftRows = servingRows(input, out.ttftVariant)
	}
	if out.tpotVariant != "" {
		// Per token, as the router's TPOT the anchors read (itl_per_token.go).
		tpotRows = perTokenRows(servingRows(input, out.tpotVariant), out.tpotVariant,
			a.engineParams(input.Namespace, input.ModelID, out.tpotVariant))
	}
	st := &prefill.Settle{View: a.settleView(), Model: utils.GetNamespacedKey(input.Namespace, input.ModelID)}
	sglang := out.ttftVariant != "" && a.sglang(input, []string{out.ttftVariant})
	tagOf := func(v string) string {
		for _, vs := range fleet.variants {
			if v != "" && vs.VariantName == v {
				return vs.AcceleratorName + "|" + a.engineParams(input.Namespace, input.ModelID, v).ArgsTag()
			}
		}
		return ""
	}
	ttftTag, tpotTag := tagOf(out.ttftVariant), tagOf(out.tpotVariant)
	// With no router reading, the engines' means stand for the mean.
	engine := map[string]float64{}
	if rl == nil {
		out.source = onlineSourceEngine
		if v, ok := meanITL(tpotRows); ok {
			engine[constants.SLOObjectiveTPOT] = v
		}
		if fleet.disaggregated {
			p, pOK := decodeEngineTTFT(ttftRows)
			d, dOK := decodeEngineTTFT(tpotRows)
			if pOK && dOK {
				engine[constants.SLOObjectiveTTFT] = p + d
			}
		} else if v, ok := decodeEngineTTFT(ttftRows); ok {
			engine[constants.SLOObjectiveTTFT] = v
		}
	}

	key := reportModel(input.Namespace, input.ModelID)
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.online[key]
	if m == nil {
		m = newOnlineModel()
		a.online[key] = m
	}
	share := onlineCycleShare(m.seen, now)
	if now.After(m.seen) {
		m.seen = now
	}
	m.source = out.source
	m.always = a.alwaysAnswer
	// A role whose engines changed forgets its parameters and its operating
	// point; the measured latencies (the anchors) stand.
	if retag(&m.tpotTag, tpotTag) {
		m.resetTPOTParams()
		m.batch = whatif.OnlineAnchor{Tau: onlineAnchorTau}
	}
	if retag(&m.ttftTag, ttftTag) {
		m.resetTTFTParams()
		m.lambda, m.prompt = whatif.OnlineAnchor{Tau: onlineAnchorTau}, whatif.OnlineAnchor{Tau: onlineAnchorTau}
	}
	for objective, variant := range map[string]string{constants.SLOObjectiveTTFT: out.ttftVariant, constants.SLOObjectiveTPOT: out.tpotVariant} {
		if f, ok := m.fleets[objective]; variant != "" && (!ok || f.n != fleet.ready[variant]) {
			m.fleets[objective] = onlineFleet{n: fleet.ready[variant], since: now}
		}
	}
	m.observeParams(tpotRows, ttftRows, st, sglang, share, now)

	// The anchors, and the figures at the running fleet.
	return observeAnchors(m, out, fleet, rl, slo, excluded, engine, now)
}

// observeParams folds a cycle's rows into the load-invariant parameters and
// the operating point, from every row that reads. The cycle's rows weigh
// share between them: the effective count is of independent minutes, not of
// pods times overlapping cycles. Locked.
func (m *onlineModel) observeParams(tpotRows, ttftRows []domain.ReplicaMetrics, st *prefill.Settle, sglang bool,
	share float64, now time.Time) {
	var batchSum float64
	type itlRow struct{ k, itl float64 }
	var itlRows []itlRow
	for _, rm := range tpotRows {
		if k, itlv, ok := prefill.DecodeBatch(rm, st, now); ok {
			itlRows = append(itlRows, itlRow{k, itlv})
			batchSum += k
		}
	}
	for _, r := range itlRows {
		m.itl.ObserveWeighted(now, r.k, r.itl, share/float64(len(itlRows)))
	}
	if len(itlRows) > 0 {
		m.batch.Observe(now, batchSum/float64(len(itlRows)))
	}
	var lamSum, promptSum float64
	type workRow struct{ s, lam, p float64 }
	var workRows []workRow
	for _, rm := range ttftRows {
		if s, rho, p, ok := prefill.QueueFreeWork(rm, st, now, sglang); ok && s > 0 {
			workRows = append(workRows, workRow{s, rho / s, p})
			lamSum += rho / s
			promptSum += p
		}
	}
	for _, r := range workRows {
		wt := share / float64(len(workRows))
		m.work.ObserveWeighted(now, r.p, r.s, wt)
		m.load.ObserveWeighted(now, r.lam, r.s, wt)
	}
	if n := len(workRows); n > 0 {
		m.lambda.Observe(now, lamSum/float64(n))
		m.prompt.Observe(now, promptSum/float64(n))
	}
	if f, ok := m.itl.Fit(now, onlineMinEff, onlineMinSpread); ok && f.Identified && f.Slope > 0 {
		m.slopePrior, m.slopePriorAt = f.Slope, now
	}
}

// observeAnchors reads the cycle's measured figures into the anchors,
// publishes the figures at the running fleet, and sets the asks. Locked.
func observeAnchors(m *onlineModel, out *onlineCycle, fleet fleetReading, rl *domain.RouterLatency,
	slo *config.SLOPolicy, excluded map[string]bool, engine map[string]float64, now time.Time) *onlineCycle {
	for _, objective := range []string{constants.SLOObjectiveTTFT, constants.SLOObjectiveTPOT} {
		variant := out.ttftVariant
		if objective == constants.SLOObjectiveTPOT {
			variant = out.tpotVariant
		}
		if variant == "" {
			continue
		}
		for _, s := range onlineStats(objective, slo) {
			if rl == nil && s.q != 0 {
				continue
			}
			an := m.anchor(objective, s.name)
			read := false
			if !excluded[objective] {
				if rl != nil {
					if v, ok := routerFigure(rl, objective, s); ok {
						an.Observe(now, v)
						read = true
					}
				} else if v, ok := engine[objective]; ok {
					an.Observe(now, v)
					read = true
				}
			}
			if read {
				m.anchorFleet[m.anchorKey(objective, s.name)] = fleet.ready[variant]
			}
			v, ok := an.Value()
			if !ok || now.Sub(an.At()) > onlineAnchorMaxAge {
				continue
			}
			q := an.Q(onlineBandFloor)
			calibration := whatif.EstimateCalibratedOwnFit
			if !an.Calibrated() {
				calibration = whatif.EstimateCalibratedUntested
			}
			out.predicted = append(out.predicted, metrics.SLOPrediction{Objective: objective, Variant: variant,
				Statistic: s.name, Learner: learn.Online, Seconds: v,
				Band: &metrics.SLOPredictionBand{Lower: v * math.Exp(-q), Upper: v * math.Exp(q),
					Calibration: calibration, Reason: onlineReasonAnchored}})
		}
	}

	// The asks, against each objective's target, only on the anchor the ask
	// reads having been read on the fleet running now, a settled one
	// (onlineFleetSettle after any change, up or down), in a window no
	// transient excludes: a scale-up just Ready, or a shrink whose router
	// window still holds the larger fleet, asks nothing.
	asks := func(objective, variant string, s onlineStat) bool {
		n := fleet.ready[variant]
		f := m.fleets[objective]
		return variant != "" && !excluded[objective] && m.anchorFleet[m.anchorKey(objective, s.name)] == n &&
			f.n == n && now.Sub(f.since) >= onlineFleetSettle
	}
	if slo != nil && slo.TPOT != nil && out.tpotVariant != "" {
		out.tpotTarget, out.tpotRunning = true, fleet.ready[out.tpotVariant]
		s := onlineStat{constants.SLOStatisticMean, 0}
		if asks(constants.SLOObjectiveTPOT, out.tpotVariant, s) {
			out.tpotAsk, out.tpotReason = m.ask(constants.SLOObjectiveTPOT, s, slo.TPOT.Target.Seconds(), out.tpotRunning, now)
		}
	}
	if slo != nil && slo.TTFT != nil && out.ttftVariant != "" {
		out.ttftTarget, out.ttftRunning = true, fleet.ready[out.ttftVariant]
		p := slo.TTFTPercentile()
		s := onlineStat{"p" + strconv.Itoa(p), float64(p) / 100}
		if slo.TTFTMean() {
			s = onlineStat{constants.SLOStatisticMean, 0}
		}
		if asks(constants.SLOObjectiveTTFT, out.ttftVariant, s) {
			out.ttftAsk, out.ttftReason = m.ask(constants.SLOObjectiveTTFT, s, slo.TTFT.Target.Seconds(), out.ttftRunning, now)
		}
	}
	return out
}

// onlineReadingWindow is the window of a row's reading the parameters fold
// in: the engines' one-minute means (prefill.DecodeBatch,
// prefill.QueueFreeWork). Cycles closer together than it read overlapping
// minutes.
const onlineReadingWindow = time.Minute

// onlineCycleShare is the weight a cycle at now, the last at last, gives
// its rows between them: the share of a fresh reading window it adds, so a
// 15 s cycle over one-minute means weighs a quarter, and the first cycle,
// or one after a gap, one. A cycle at or before the last adds nothing.
func onlineCycleShare(last, now time.Time) float64 {
	if last.IsZero() {
		return 1
	}
	if !now.After(last) {
		return 0
	}
	return min(1, now.Sub(last).Seconds()/onlineReadingWindow.Seconds())
}

// onlineExcludes says a window excluded for reason (noteTransient) is not
// read into the anchors: one that covered a starting replica or a fleet at
// zero waited out capacity the running fleet does not describe. A window
// excluded only because the analyzer did not watch the cycle before
// (constants.SLOExcludedUnobserved) is still what the router measured.
func onlineExcludes(reason string) bool {
	return reason != "" && reason != constants.SLOExcludedUnobserved
}

// meanITL is the rows' mean ITL, request-rate weighted where every row
// reads a rate.
func meanITL(rows []domain.ReplicaMetrics) (float64, bool) {
	var sum, w float64
	for _, rm := range rows {
		if !rm.AvgITLKnown || !(rm.AvgITL > 0) || math.IsInf(rm.AvgITL, 0) {
			continue
		}
		wt := 1.0
		if rm.RequestRateKnown && rm.RequestRate > 0 && whatif.Finite(rm.RequestRate) {
			wt = rm.RequestRate
		}
		sum += wt * rm.AvgITL
		w += wt
	}
	if !(w > 0) {
		return 0, false
	}
	return sum / w, true
}

// onlineFigure is a figure at another pod count: its value and band, and
// what its delta rests on (onlineReasonModel, SlopePrior or Bound). hi is
// +Inf where no upper bound holds. inRange says the load per pod asked lies
// inside the range the parameters were learned over.
type onlineFigure struct {
	value, lo, hi float64
	reason        string
	inRange       bool
}

// at is the figure of objective at statistic s on n pods of the role whose
// running count is n0. Locked.
func (m *onlineModel) at(objective string, s onlineStat, n, n0 int, now time.Time) (onlineFigure, bool) {
	an := m.anchors[m.anchorKey(objective, s.name)]
	if an == nil || n < 1 || n0 < 1 {
		return onlineFigure{}, false
	}
	A, ok := an.Value()
	if !ok || now.Sub(an.At()) > onlineAnchorMaxAge {
		return onlineFigure{}, false
	}
	eq := math.Exp(an.Q(onlineBandFloor))
	// The delta scales with the statistic as the anchors stand: a tail
	// stretches with its mean.
	ratio := 1.0
	if s.q != 0 {
		if mean := m.anchors[m.anchorKey(objective, constants.SLOStatisticMean)]; mean != nil {
			if mv, ok := mean.Value(); ok && mv > 0 {
				ratio = A / mv
			}
		}
	}
	if n == n0 {
		return onlineFigure{value: A, lo: A / eq, hi: A * eq, reason: onlineReasonAnchored, inRange: true}, true
	}
	// A one-sided bound where no delta is known: more pods read at most
	// the anchor, fewer have no upper bound.
	bound := func() (onlineFigure, bool) {
		if n > n0 {
			return onlineFigure{value: A, lo: 0, hi: A * eq, reason: onlineReasonBound}, true
		}
		return onlineFigure{value: A, lo: A / eq, hi: math.Inf(1), reason: onlineReasonBound}, true
	}
	// The operating point the delta starts from: read within a reading
	// window for fewer pods (a shrink), within the anchor's age for more.
	point := func(p *whatif.OnlineAnchor) (float64, bool) {
		v, ok := p.Value()
		maxAge := onlineAnchorMaxAge
		if n < n0 {
			maxAge = onlinePointMaxAge
		}
		return v, ok && now.Sub(p.At()) <= maxAge
	}
	scale := float64(n0) / float64(n)
	var dlo, dmid, dhi float64
	reason := onlineReasonModel
	inRange := false
	switch objective {
	case constants.SLOObjectiveTPOT:
		k0, ok := point(&m.batch)
		if !ok {
			return bound()
		}
		dk := k0*scale - k0
		f, fitOK := m.itl.Fit(now, onlineMinEff, onlineMinSpread)
		beta, se := 0.0, 0.0
		switch {
		case fitOK && f.Identified:
			beta, se = max(0, f.Slope), f.SlopeSE
			inRange = f.Covers(k0 * scale)
		case m.slopePrior > 0 && now.Sub(m.slopePriorAt) <= onlineParamTau:
			// The prior's standard error is the slope itself: its band
			// runs from no slope to 2.28 times it.
			beta, se, reason = m.slopePrior, m.slopePrior, onlineReasonSlopePrior
		default:
			return bound()
		}
		b0, b1 := max(0, beta-whatif.OnlineZ80*se), beta+whatif.OnlineZ80*se
		dmid = beta * dk * ratio
		dlo, dhi = min(b0*dk, b1*dk)*ratio, max(b0*dk, b1*dk)*ratio
	case constants.SLOObjectiveTTFT:
		lam0, ok := point(&m.lambda)
		if !ok {
			return bound()
		}
		f, fitOK := m.work.Fit(now, onlineMinWorkReadings, onlineMinSpread)
		if !fitOK || f.NEff < onlineMinWorkReadings {
			return bound()
		}
		S, se := f.Mean, f.MeanSE
		if f.Identified {
			if p, ok := point(&m.prompt); ok {
				if v := f.Intercept + f.Slope*p; v > 0 {
					S = v
				}
			}
		}
		lam := lam0 * scale
		sojourn := func(s, l float64) float64 {
			if l*s >= 1 {
				return math.Inf(1)
			}
			return s / (1 - l*s)
		}
		delta := func(s float64) float64 { return sojourn(s, lam) - sojourn(s, lam0) }
		s0, s1 := max(0, S-whatif.OnlineZ80*se), S+whatif.OnlineZ80*se
		dmid = delta(S) * ratio
		dlo, dhi = min(delta(s0), delta(s1))*ratio, max(delta(s0), delta(s1))*ratio
		if lf, ok := m.load.Fit(now, onlineMinWorkReadings, 0); ok {
			inRange = lf.Covers(lam) && lf.NEff >= onlineMinEff
		}
	default:
		return onlineFigure{}, false
	}
	// Where the work's upper end saturates a pod at both loads, its delta
	// is ∞ − ∞: NaN, which no comparison catches (Go's min and max carry
	// it through). An upper bound that is not a finite number is none.
	v := A + dmid
	lo, hi := max(0, A+dlo)/eq, (A+dhi)*eq
	if math.IsNaN(lo) {
		lo = 0
	}
	if math.IsNaN(hi) || math.IsInf(hi, 0) {
		hi = math.Inf(1)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) || !(v > 0) {
		return onlineFigure{value: A, lo: lo, hi: math.Inf(1), reason: reason}, true
	}
	return onlineFigure{value: v, lo: lo, hi: hi, reason: reason, inRange: inRange}, true
}

// onlineMinWorkReadings is the fewest effective queue-free readings the
// prefill pod's unshared work is read from: the joint window's
// (prefill.MinJointReadings).
const onlineMinWorkReadings = prefill.MinJointReadings

// ask is the least pod count of the role, running n0, whose figure of
// objective at statistic s has its upper bound at or under target, and
// what it rests on; 0 where none is asked. A count above n0 rests on the
// upper bound alone; one at or below n0 only on terms all identified
// (onlineReasonModel) with the load per pod inside the range learned, so an
// anchored, prior or bound figure never holds or shrinks a fleet. Locked.
func (m *onlineModel) ask(objective string, s onlineStat, target float64, n0 int, now time.Time) (int, string) {
	if !(target > 0) || n0 < 1 {
		return 0, ""
	}
	cur, ok := m.at(objective, s, n0, n0, now)
	if !ok {
		return 0, ""
	}
	// Every test reads "the upper bound meets the target" (f.hi <= target),
	// so a NaN bound meets nothing.
	if !(cur.hi <= target) {
		for n := n0 + 1; n <= onlineMaxAskFactor*n0; n++ {
			if f, ok := m.at(objective, s, n, n0, now); ok && f.hi <= target {
				return n, f.reason
			}
		}
		if m.always {
			// Over the target at every count searched: the largest, never
			// fewer than running, so the fleet only grows.
			return onlineMaxAskFactor * n0, onlineReasonUnmetAtMax
		}
		return 0, ""
	}
	// Met at the running count: a smaller count only on an identified
	// model inside the range learned.
	least := 0
	for n := n0 - 1; n >= 1; n-- {
		f, ok := m.at(objective, s, n, n0, now)
		if !ok || f.reason != onlineReasonModel || !f.inRange || !(f.hi <= target) {
			break
		}
		least = n
	}
	if least == 0 {
		return 0, ""
	}
	return least, onlineReasonModel
}

// sizeOnline sets the online asks on the variants the analyzer's own model
// left no-data: decode (or the serving variant) at its demand over the TPOT
// ask, prefill at the arrival rate over the TTFT ask, as sizePrefill does;
// an aggregated variant both objectives ask for takes the larger. Each ask is
// a count (SizedReplicas): the composite scales the variant to it, adding no
// headroom of its own.
func sizeOnline(result *domain.AnalyzerResult, c *onlineCycle, arrival float64) {
	if c == nil {
		return
	}
	for i := range result.VariantCapacities {
		vc := &result.VariantCapacities[i]
		if vc.Reason != domain.ReasonNoData {
			continue
		}
		ask := 0
		if vc.VariantName == c.tpotVariant && vc.TotalDemand > 0 && whatif.Finite(vc.TotalDemand) {
			ask = c.tpotAsk
		}
		prefillRole := domain.CanonicalRole(vc.Role) == domain.RolePrefill
		if vc.VariantName == c.ttftVariant && !prefillRole {
			if vc.VariantName == c.tpotVariant && c.tpotTarget && c.ttftTarget {
				ask = jointAsk(c.tpotAsk, c.ttftAsk, c.tpotRunning)
			} else {
				ask = max(ask, c.ttftAsk)
			}
		}
		switch {
		case prefillRole && vc.VariantName == c.ttftVariant && c.ttftAsk > 0 && arrival > 0 && whatif.Finite(arrival):
			vc.TotalDemand = arrival
			vc.PerReplicaCapacity = arrival / float64(c.ttftAsk)
			vc.SizedReplicas = c.ttftAsk
			if result.RoleDemand == nil {
				result.RoleDemand = map[string]float64{}
			}
			result.RoleDemand[domain.RolePrefill] = arrival
		case !prefillRole && ask > 0 && vc.TotalDemand > 0 && whatif.Finite(vc.TotalDemand):
			vc.PerReplicaCapacity = vc.TotalDemand / float64(ask)
			vc.SizedReplicas = ask
		default:
			continue
		}
		vc.Reason = reasonOnlineSized
		if vc.ObservedReplicas > 0 {
			vc.Utilization = vc.TotalDemand / (float64(vc.ObservedReplicas) * vc.PerReplicaCapacity)
		}
	}
}

// jointAsk is the ask of an aggregated variant, running running, that both
// objectives judge: the larger where both ask; where only one does, its ask
// only above the running count. An objective that asks nothing gave no
// verdict (over target with no count meeting it, or met only on an anchored
// figure), so the other's ask may grow the fleet but never hold or shrink it.
func jointAsk(tpot, ttft, running int) int {
	if tpot > 0 && ttft > 0 {
		return max(tpot, ttft)
	}
	if one := max(tpot, ttft); one > running {
		return one
	}
	return 0
}

// logOnline is the online learner's line in the cycle log.
func logOnline(logger logr.Logger, input domain.AnalyzerInput, c *onlineCycle) {
	log := logger.V(logging.VERBOSE)
	if c == nil || !log.Enabled() {
		return
	}
	figures := make([]string, 0, len(c.predicted))
	for _, p := range c.predicted {
		figures = append(figures, p.Objective+"/"+p.Statistic+"="+strconv.FormatFloat(p.Seconds, 'g', 4, 64))
	}
	slices.Sort(figures)
	log.Info("slo-online",
		"modelID", input.ModelID, "namespace", input.Namespace, "source", c.source,
		"ttftVariant", c.ttftVariant, "tpotVariant", c.tpotVariant, "figures", figures,
		"ttftAsk", c.ttftAsk, "ttftAskReason", c.ttftReason, "tpotAsk", c.tpotAsk, "tpotAskReason", c.tpotReason)
}
