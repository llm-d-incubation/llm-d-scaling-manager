package slo

import (
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// What the TTFT model is given for one prefill variant
// (docs/proposals/slo-tiers.md, S1 decisions 1 to 3). One rule runs through
// it: only err toward more replicas. An unknown input takes the value that
// asks for more, and is flagged.

// The analyzer's own flags, added to the TTFT model's on an answer.
const (
	// AssumedPoissonArrivals is every S1 answer: arrivals are taken as
	// Poisson, which over-promises on bursty traffic.
	AssumedPoissonArrivals whatif.Flag = "AssumedPoissonArrivals"
	// PromptSpreadClamped is a measured prompt spread with mass past the
	// histogram's last bound and no context window to hold it under (the
	// variant's --max-model-len unread, or at or under that bound), or above
	// whatif.PromptCVStop: priced at that stop.
	PromptSpreadClamped whatif.Flag = "PromptSpreadClamped"
	// FlowControlMismatch is a declared slo.flowControl the router's series
	// contradict: priced as declared.
	FlowControlMismatch whatif.Flag = "FlowControlMismatch"
	// PromptSpreadAbovePeak is a cv, assumed or measured, above whatif.PromptCVPeak
	// for the objective's percentile: the prompt's own tail shrinks as cv
	// rises from there, so a larger cv prices a shorter floor and can price a
	// higher rate. On S2's no-act list.
	PromptSpreadAbovePeak whatif.Flag = "PromptSpreadAbovePeak"
	// ImbalanceNotSustained is an f at or above whatif.RoutingBoundShare of the pods
	// that has not held over the whole window: chance alone can read that at
	// two pods. Priced at it, the side that asks for more replicas, and not
	// routing-bound.
	ImbalanceNotSustained whatif.Flag = "ImbalanceNotSustained"
)

// Where f came from, on the log line.
const (
	fSourceLearned = "learned"
	fSourceOnePod  = "one-pod"
	fSourceAssumed = "assumed"
)

// Where the prompt's spread came from, on the log line.
const (
	cvSourceMeasured = "measured"
	cvSourceAssumed  = "assumed"
)

// ttftInputs is one prefill variant's figures of the cycle: everything
// ttftFleet prices from, so it is a pure function of the pod count.
type ttftInputs struct {
	// always is SwitchAlwaysAnswer: the prefill ask reads a refused TTFT at
	// its safe edge and answers the largest count it searched where none
	// meets the target (prefillAsk).
	always bool
	// outputSpreadUnread is a fleet whose KV per request read no spread
	// (Analyzer.outputSpreadUnread).
	outputSpreadUnread bool
	// e2e is the policy's end-to-end target for the requests sent with no
	// stream (e2eTarget), zero with none: read only with the stream split.
	e2e whatif.E2ETarget
	// est is P1's estimate, base what the model takes of it
	// (whatif.PrefillFromEstimate).
	est  prefill.Estimate
	base whatif.Prefill
	// fallback is SwitchTTFTFallbackBand: the fleet carries the TTFT
	// fallback (whatif.FallbackFromEstimate). fallbackRefused is the model's
	// refusal where it refused est before a fleet was priced, base then the
	// fallback's (fallbackBase).
	fallback        bool
	fallbackRefused *whatif.Unanswerable
	// fallbackBelowFloor is SwitchTTFTFallbackBelowFloor
	// (whatif.FallbackPrefill.BelowFloor).
	fallbackBelowFloor bool
	// estimateAt is when the estimate was stashed; zero with none this cycle.
	estimateAt time.Time
	// pods is N_p, the variant's Ready replicas (prefill.Serving).
	pods int
	// otherPods is the Ready replicas of the model's other prefill variants.
	// The decode role takes the model's whole rate, whichever prefill variant
	// sent it, so a variant is priced at that rate, with its share of it
	// expressed as the replicas that rate spreads over: pods + otherPods at
	// this variant's V_P load each of its pods as its own share would.
	otherPods int
	// percent is the objective's percentile.
	percent int
	// shares is the raw share window.
	shares shareWindow
	// prompt is E[I_eff] and spread its coefficient of variation.
	prompt float64
	spread whatif.PromptSpread
	// transfer is the KV transfer per prompt token, seconds; 0 unmeasured.
	transfer float64
	// decode is the decode side; nil with no decode line.
	decode *whatif.Decode
	// decodeVariant names the variant behind decode, for the log.
	decodeVariant string
	decodeTTFT    whatif.DecodeTTFT
	// transferHeld says transfer comes from earlier cycles (whatif.TransferHeld).
	transferHeld bool
	// term is decode's part with a line; nil with no reading window.
	// legacyDecodeSum is SwitchTTFTDecodeTerm off.
	term            *whatif.DecodeTerm
	legacyDecodeSum bool
	// processorSharing is SwitchTTFTProcessorSharing, routerWait
	// SwitchTTFTRouterWait.
	processorSharing, routerWait bool
	// routerWaitInPrefill is SwitchTTFTRouterWaitInPrefill.
	routerWaitInPrefill bool
	// psOnsets is SwitchTTFTPSOnsets, decodeGateCharge
	// SwitchTTFTDecodeGateCharge.
	psOnsets, decodeGateCharge bool
	// gate is the router's gate as read (domain.AnalyzerInput.RouterGate),
	// nil unread.
	gate *domain.RouterGate
	// gateForms is the gate forms' switches (gateFormFlow).
	gateForms gateForms
	// acrossCounts is SwitchTTFTImbalanceAcrossCounts: f at an unlearned
	// count read across counts (imbalanceAcross).
	acrossCounts bool
	// aFromJoint is a taken from the joint window's a₀, P1 having refused
	// it (SwitchTTFTSizesPrefill, withJointFixedLatency).
	aFromJoint bool
	flow       whatif.FlowControl
	mismatch   bool
	// tier is the CPU KV tier's law over the variant's prompt window
	// (SwitchPlannerKVTier, whatif.Prefill.Tier); nil with the switch off or
	// no stated tier.
	tier *whatif.TierHit
}

// imbalance is f at pods, whether it is assumed, and where it came from.
//
// At the current count: P1's f at that count, from minutes taken at it only;
// with one pod, none (the model prices one pod as 1 exactly); otherwise
// assumed, min(N_p, max(1.5, f_raw)). At another count: min(N', max(1.5, f)),
// so a learned f is never carried unchanged to a new count, and one pod's
// exact 1 never reaches two. With acrossCounts on, imbalanceAcross instead.
func (in ttftInputs) imbalance(pods int) (f float64, assumed bool, source string) {
	if in.acrossCounts {
		return in.imbalanceAcross(pods)
	}
	f, assumed, source = in.imbalanceNow()
	if pods == in.pods {
		return f, assumed, source
	}
	f = min(float64(pods), max(whatif.ImbalanceFloor, f))
	return f, pods > 1, fSourceAssumed
}

// imbalanceNow is f at the current count, whether it is assumed, and where it
// came from: P1's f at that count; none on one pod; otherwise the assumed f.
func (in ttftInputs) imbalanceNow() (float64, bool, string) {
	if f, ok := in.est.FByPods[in.pods]; ok {
		return f, false, fSourceLearned
	}
	if in.pods <= 1 {
		return 0, false, fSourceOnePod
	}
	return min(float64(in.pods), max(whatif.ImbalanceFloor, in.shares.largest)), true, fSourceAssumed
}

// imbalanceAcross is f at pods read across counts
// (SwitchTTFTImbalanceAcrossCounts, whatif.ImbalanceReadings.At): none on one
// pod; P1's f at a count it learned; else the curve fitted to the counts P1
// learned and the current count's raw share, at least whatif.FreshImbalance
// with no count learned, and at the current count at least the raw share.
func (in ttftInputs) imbalanceAcross(pods int) (float64, bool, string) {
	r := whatif.ImbalanceReadingsOf(in.est, in.pods, in.shares.largest).At(pods)
	return r.F, r.Assumed, r.Source
}

// routing reads f at the current count against whatif.RoutingBoundShare of the pods:
// bound when it holds, which a learned f has shown over its minutes and a raw
// share must show over the whole window; transient when f reads there and has
// not held. One pod has no router to blame: f / N_p is 1 by construction.
func (in ttftInputs) routing() (bound, transient bool) {
	f, _, source := in.imbalanceNow()
	pods := float64(in.pods)
	if in.pods < 2 || f/pods < whatif.RoutingBoundShare {
		return false, false
	}
	if source == fSourceLearned || in.shares.full && in.shares.least/pods >= whatif.RoutingBoundShare {
		return true, false
	}
	return false, true
}

// fallbackBase is the prefill the TTFT fallback prices from est where the
// model refused est itself (whatif.FallbackEstimate), and whether there is
// one: on is SwitchTTFTFallbackBand.
func fallbackBase(on bool, est prefill.Estimate) (whatif.Prefill, bool) {
	if !on {
		return whatif.Prefill{}, false
	}
	fb, _, ok := whatif.FallbackEstimate(est)
	if !ok {
		return whatif.Prefill{}, false
	}
	p, u := whatif.PrefillFromEstimate(fb)
	return p, u == nil
}

// ttftFleet is the fleet the TTFT model prices at pods prefill replicas, and
// the analyzer's own flags on it. S1 calls it at the current count; S2's
// search calls it at each other count.
func ttftFleet(in ttftInputs, pods int) (whatif.TTFTFleet, []whatif.Flag) {
	p := in.base
	p.Imbalance, p.ImbalanceAssumed, _ = in.imbalance(pods)
	if pods > 0 {
		p.Replicas = pods + in.otherPods
	}
	// One pod's exact f, with other variants' pods beside it in Replicas.
	if p.Imbalance == 0 && p.Replicas > 1 {
		p.Imbalance = 1
	}
	p.PromptTokens = in.prompt
	p.PromptCV, p.PromptCVAssumed, p.PromptMaxRatio = in.spread.CV, in.spread.Assumed, in.spread.MaxRatio
	p.TransferSecondsPerToken = in.transfer
	p.Tier = in.tier
	fl := whatif.TTFTFleet{Prefill: p, Decode: in.decode, FlowControl: in.flow, ProcessorSharing: in.processorSharing,
		PriceRouterWait: in.routerWait, RouterWaitInPrefill: in.routerWaitInPrefill, PSOnsets: in.psOnsets,
		ChargeDecodeGate: in.decodeGateCharge, E2E: in.e2e}
	fl.FlowControl, _ = gateFormFlow(fl.FlowControl, in.gate, in.gateForms)
	if in.decode == nil {
		fl.DecodeTTFT = in.decodeTTFT
	} else {
		fl.DecodeTerm, fl.LegacyDecodeSum = in.term, in.legacyDecodeSum
	}
	if in.fallback {
		if fb, ok := whatif.FallbackFromEstimate(in.est, in.fallbackRefused); ok {
			fb.BelowFloor = in.fallbackBelowFloor
			fl.Fallback = &fb
		}
	}
	flags := []whatif.Flag{AssumedPoissonArrivals}
	if in.spread.Clamped {
		flags = append(flags, PromptSpreadClamped)
	}
	if in.mismatch {
		flags = append(flags, FlowControlMismatch)
	}
	// Only a line prices the transfer: with the decode engine's TTFT it is held
	// in that figure.
	if in.transferHeld && in.decode != nil {
		flags = append(flags, whatif.TransferHeld)
	}
	// A mean is linear in the prompt: its spread prices no longer prompt.
	if in.percent > 0 && in.spread.CV > whatif.PromptCVPeak(float64(in.percent)/100) {
		flags = append(flags, PromptSpreadAbovePeak)
	}
	if _, transient := in.routing(); transient && pods == in.pods {
		flags = append(flags, ImbalanceNotSustained)
	}
	if in.outputSpreadUnread && in.decode != nil {
		flags = append(flags, whatif.OutputSpreadUnread)
	}
	return fl, flags
}

// flowControlState is what the tier declares, or else what the router's series
// say, and whether the two disagree. seriesSeen is whether the router's
// flow-control queue series exist for the model. Declared enabled with no
// series counts as a mismatch: an on gate publishes its queue series at 0 while
// the queue is empty, but not before the router's first request
// (TestGoldens_TTFTStaircaseFlowControlSeries).
func flowControlState(p *config.SLOPolicy, seriesSeen bool) (whatif.FlowControl, bool) {
	on := whatif.FlowControl{State: whatif.FlowControlOn, QueueThreshold: whatif.FlowControlQueueThreshold,
		KVThreshold: whatif.FlowControlKVThreshold}
	switch {
	case p != nil && p.FlowControl == config.SLOFlowControlEnabled:
		return on, !seriesSeen
	case p != nil && p.FlowControl == config.SLOFlowControlDisabled:
		return whatif.FlowControl{State: whatif.FlowControlOff}, seriesSeen
	case seriesSeen:
		return on, false
	}
	return whatif.FlowControl{State: whatif.FlowControlNoSeries}, false
}

// rawShare is f_raw's reading of one cycle: the busiest pod's share of the
// variant's computed-token rate over the mean share, over its Ready, settled
// rows. A row with no rate counts as a pod that computed nothing, which reads
// high, the permitted side. False with fewer than two such rows or no rate on
// any.
//
// It is prefill.RawShareOf, the planner's reading too; the analyzer's option
// is the settle view, which the planner reads none of.
func rawShare(rows []domain.ReplicaMetrics, view *prefill.Settle, now time.Time) (float64, bool) {
	return prefill.RawShareOf(rows, view, now)
}

// imbalanceWindow is a prefill variant's raw shares over the last
// whatif.TTFTWindowCycles cycles at its current Ready count: the planner's
// window (prefill.ShareWindow), keyed by the analyzer's count, with the clock
// it was last seen at.
type imbalanceWindow struct {
	prefill.ShareWindow
	seen time.Time
}

// shareWindow is what f reads of an imbalance window.
type shareWindow struct {
	// largest and least are over the window; 0 with none.
	largest, least float64
	// full is a window of whatif.TTFTWindowCycles readings.
	full bool
}

// noteShare folds the cycle's raw share into the variant's window, reset when
// the Ready count changes, and returns what it holds.
func (a *Analyzer) noteShare(key string, pods int, share float64, ok bool, now time.Time) shareWindow {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.imbalance[key]
	if w == nil {
		w = &imbalanceWindow{}
		a.imbalance[key] = w
	}
	w.seen = now
	w.Note(pods, share, ok, whatif.TTFTWindowCycles)
	var out shareWindow
	out.largest, out.least, out.full = w.Read(whatif.TTFTWindowCycles)
	return out
}

// decodeTTFTWindow is a decode variant's measured TTFT over the last
// whatif.TTFTWindowCycles cycles, each with the prompt of its cycle. A cycle with no
// reading holds an empty slot, so a figure ages out when the rows stop
// carrying one.
type decodeTTFTWindow struct {
	cycles []whatif.DecodeTTFT
	seen   time.Time
	// transfer is the variant's transfer readings.
	transfer prefill.TransferWindow
	// backlog carries the variant's decode backlog past the queue's drain,
	// and calm is the latest figure read off the window's calm cycles, at
	// calmAt (SwitchTTFTLowLoadDecodeTTFT).
	backlog prefill.DecodeBacklogCarry
	calm    whatif.DecodeTTFT
	calmAt  time.Time
	// unreadLeft is how many more cycles the window holds one with an
	// unread decode row (prefill.DecodeBacklogOf): while it does, the
	// window reads as with the switch off, and no calm figure is held.
	unreadLeft int
}

// lowLoad is the window's figure with SwitchTTFTLowLoadDecodeTTFT on, read at
// now: the largest of the cycles that carry no backlog; with none, the
// latest such figure, for prefill.HeldDecodeAge after the last cycle whose
// window held it; past that, the largest of the rest, as with the switch
// off. While the window holds a cycle with an unread decode row it is the
// window's largest, as with the switch off, and the held figure is dropped:
// that row's queue is in the fleet's mean and nothing says when it drains.
// Waiting is 0 on what it returns: S1 does not refuse on it.
func (w *decodeTTFTWindow) lowLoad(now time.Time) whatif.DecodeTTFT {
	if w.unreadLeft > 0 {
		w.calm, w.calmAt = whatif.DecodeTTFT{}, time.Time{}
		largest := w.largest()
		largest.Waiting = 0
		return largest
	}
	var calm, loaded whatif.DecodeTTFT
	for _, c := range w.cycles {
		if c.Waiting > 0 {
			if c.Seconds > loaded.Seconds {
				loaded = c
			}
			continue
		}
		if c.Seconds > calm.Seconds {
			calm = c
		}
	}
	loaded.Waiting = 0
	switch {
	case calm.Seconds > 0:
		w.calm, w.calmAt = calm, now
		return calm
	case loaded.Seconds > 0 && w.calm.Seconds > 0 && now.Sub(w.calmAt) <= prefill.HeldDecodeAge:
		return w.calm
	}
	return loaded
}

// noteTransfer folds the cycle's decode rows into the transfer window under key
// and returns what it supports. With no window, several decode variants behind
// one prefill variant, the cycle's rows alone.
func (a *Analyzer) noteTransfer(key, accelerator, args string, rows []domain.ReplicaMetrics, now time.Time) prefill.TransferReading {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := &prefill.TransferWindow{}
	if d := a.decodeTTFT[key]; d != nil {
		w = &d.transfer
	}
	w.PullWork = a.ttftPullWork
	w.Under(accelerator, args)
	w.Observe(now, rows)
	return w.Reading()
}

// noteDecodeTTFT folds the cycle's decode-engine TTFT into the variant's
// window and returns the largest, as a pair from one cycle; zero with none.
// With SwitchTTFTLowLoadDecodeTTFT on, cycle.Waiting is the cycle's decode
// backlog, and the figure is read off the calm cycles (lowLoad); off, Waiting
// is not read.
func (a *Analyzer) noteDecodeTTFT(key string, cycle whatif.DecodeTTFT, now time.Time) whatif.DecodeTTFT {
	return a.noteDecodeTTFTRead(key, cycle, false, now)
}

// noteDecodeTTFTRead is noteDecodeTTFT for a cycle whose decode rows may not
// all say why their requests wait: unread is such a cycle, which with
// SwitchTTFTLowLoadDecodeTTFT on keeps the window reading as off for as long
// as it holds the cycle (decodeTTFTWindow.lowLoad).
func (a *Analyzer) noteDecodeTTFTRead(key string, cycle whatif.DecodeTTFT, unread bool, now time.Time) whatif.DecodeTTFT {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.decodeTTFT[key]
	if w == nil {
		w = &decodeTTFTWindow{}
		a.decodeTTFT[key] = w
	}
	w.seen = now
	if a.ttftLowLoadDecodeTTFT {
		cycle.Waiting = w.backlog.Carry(cycle.Waiting, now)
		switch {
		case unread:
			w.unreadLeft = whatif.TTFTWindowCycles
		case w.unreadLeft > 0:
			w.unreadLeft--
		}
	} else {
		cycle.Waiting = 0
	}
	w.cycles = append(w.cycles, cycle)
	if len(w.cycles) > whatif.TTFTWindowCycles {
		w.cycles = w.cycles[1:]
	}
	if a.ttftLowLoadDecodeTTFT {
		return w.lowLoad(now)
	}
	return w.largest()
}

// largest is the window's largest decode TTFT, as a pair from one cycle;
// zero with none.
func (w *decodeTTFTWindow) largest() whatif.DecodeTTFT {
	var largest whatif.DecodeTTFT
	for _, c := range w.cycles {
		if c.Seconds > largest.Seconds {
			largest = c
		}
	}
	return largest
}

// decodeTermWindow is a decode variant's readings of D and R
// (prefill.DecodeTermWindow), held for as long as the variant is seen.
type decodeTermWindow struct {
	readings *prefill.DecodeTermWindow
	seen     time.Time
}

// noteDecodeTerm folds the cycle, read under accelerator and args, into the
// variant's window and returns what it supports.
func (a *Analyzer) noteDecodeTerm(key, accelerator, args string, cycle prefill.DecodeTermCycle) prefill.DecodeTermEstimate {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.decodeTerms[key]
	if w == nil {
		w = &decodeTermWindow{readings: prefill.NewDecodeTermWindow()}
		a.decodeTerms[key] = w
	}
	w.seen = cycle.Now
	w.readings.Under(accelerator, args)
	w.readings.Observe(cycle)
	return w.readings.Estimate()
}

// decodeEngineTTFT is the decode rows' mean AvgTTFT, weighted by request rate
// (equally when no row read one), and whether any row carries it. rows are one
// decode variant's.
func decodeEngineTTFT(rows []domain.ReplicaMetrics) (float64, bool) {
	var weighted, weight, sum float64
	n := 0
	for _, rm := range rows {
		if !prefill.Serving(rm) || !rm.AvgTTFTKnown || !whatif.Finite(rm.AvgTTFT) || !(rm.AvgTTFT > 0) {
			continue
		}
		sum += rm.AvgTTFT
		n++
		if rr := rm.RequestRate; whatif.Finite(rr) && rr > 0 {
			weighted += rr * rm.AvgTTFT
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

// transferPerToken is the mean AvgKVTransferTime over the serving rows that
// carry it, per token of the mean prompt; 0 where none does, or with no prompt.
func transferPerToken(rows []domain.ReplicaMetrics, prompt float64) float64 {
	var sum float64
	n := 0
	for _, rm := range rows {
		if prefill.Serving(rm) && rm.AvgKVTransferTimeKnown && whatif.Finite(rm.AvgKVTransferTime) && rm.AvgKVTransferTime > 0 {
			sum += rm.AvgKVTransferTime
			n++
		}
	}
	if n == 0 || !(prompt > 0) {
		return 0
	}
	return sum / float64(n) / prompt
}
