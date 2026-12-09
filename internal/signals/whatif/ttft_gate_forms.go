package whatif

import (
	"fmt"
	"math"
)

// The decode stage's gate by its form (docs/plans/engine/router-config-gate.md
// §6). FlowControl.Decode nil is today's gate: the utilization detector on
// the engines' waiting queue and KV use, at FlowControl's thresholds. Set,
// it is the form the router's configuration gives (domain.RouterGate.PickForm),
// each parameter read from the gate, none held here:
//
//   - (a) score gate with the in-flight credit: a decode pod counts the
//     requests dispatched to it from dispatch, so its count is
//     lam/D (mbar + Z) at the prefill sojourn mbar (wait and own time, the
//     pull in it) plus the decode admission queue; score
//     max(count/QueueThreshold, fill/KVThreshold).
//   - (a') score gate on the waiting queue only: today's score at the gate's
//     thresholds.
//   - (a'') concurrency cap from dispatch: lam/D (mbar + Z) plus the decode
//     pod's requests in system, over Cap.
//   - (b1) prefill hold on a decode-full concurrency cap behind a
//     coordinator: counted from decode placement, so the pull and the decode
//     pod's requests in system, over Cap; prefills in flight hold no slot.
//   - (b2) the decode role-EPP's queue (DecodeQueue, PriceDecodeQueue): the
//     prefill EPP holds nothing for decode, so the stage's score is 0 and
//     the queue, priced where it is set, is the gate.
//   - (b3) prefill hold on decode KV use: fill/KVThreshold only.
//
// Each count is a mean by Little's law; the closed share reads the same
// count at the admission chain's state (decodeGateTail), the credit a mean
// added to the state.

// GateForm is a form of the decode stage's gate.
type GateForm string

// The forms.
const (
	GateFormScoreCredit  GateForm = "a"
	GateFormScoreWaiting GateForm = "a'"
	GateFormConcurrency  GateForm = "a''"
	GateFormPrefillHold  GateForm = "b1"
	GateFormDecodeQueue  GateForm = "b2"
	GateFormKVHold       GateForm = "b3"
)

// DecodeGate is the decode stage's gate as the router gives it.
type DecodeGate struct {
	Form GateForm
	// QueueThreshold and KVThreshold are the utilization detector's
	// queueDepthThreshold and kvCacheUtilThreshold: forms a and a' read
	// both, b3 KVThreshold only.
	QueueThreshold, KVThreshold float64
	// Cap is the concurrency detector's maxConcurrency, requests per decode
	// endpoint: forms a'' and b1. Its headroom is the endpoint filter's
	// burst allowance, not the gate's score, and is not priced.
	Cap float64
	// Assumed is a form read from nothing: priced as Form at the router's
	// defaults, flagged GateFormAssumed, and the decode onset banded with
	// the onset of (a'') at BandCap (DecodeOnsetBand).
	Assumed bool
	BandCap float64
}

// check refuses a gate whose form lacks a parameter it reads.
func (g DecodeGate) check() *Unanswerable {
	pos := func(v float64) bool { return Finite(v) && v > 0 }
	var ok bool
	switch g.Form {
	case GateFormScoreCredit, GateFormScoreWaiting:
		ok = pos(g.QueueThreshold) && pos(g.KVThreshold)
	case GateFormConcurrency, GateFormPrefillHold:
		ok = pos(g.Cap)
	case GateFormKVHold:
		ok = pos(g.KVThreshold)
	case GateFormDecodeQueue:
		ok = true
	default:
		u := refuse(FlowControlUnknown, fmt.Sprintf("decode gate form %q", g.Form))
		return &u
	}
	if ok && g.Assumed {
		ok = pos(g.BandCap)
	}
	if !ok {
		u := refuse(FlowControlUnknown, fmt.Sprintf("decode gate %s: queue threshold %g, KV threshold %g, cap %g, band cap %g",
			g.Form, g.QueueThreshold, g.KVThreshold, g.Cap, g.BandCap))
		return &u
	}
	return nil
}

// DecodeOnsetBand is the decode onset's band where fl's decode gate is
// assumed (DecodeGate.Assumed): the onsets of the assumed form and of (a”)
// at BandCap, the lower first. ok is false where the gate is not assumed or
// either onset is not placed.
func DecodeOnsetBand(fl TTFTFleet) (low, high float64, ok bool) {
	g := fl.FlowControl.Decode
	if g == nil || !g.Assumed || fl.Decode == nil {
		return 0, 0, false
	}
	on, isOn := FlowControlOnsets(fl).(Onsets)
	alt := fl
	alt.FlowControl.Decode = &DecodeGate{Form: GateFormConcurrency, Cap: g.BandCap}
	band, isBand := FlowControlOnsets(alt).(Onsets)
	if !isOn || !isBand {
		return 0, 0, false
	}
	return min(on.Decode, band.Decode), max(on.Decode, band.Decode), true
}

// meanSojourn is mbar, the prefill stage's mean time from dispatch to the
// hand-off at rate: the mean wait by Little's law over the waiting counts
// meanScore reads, plus the own time (the prefill and the pull). +Inf where
// the busiest pod saturates.
func (pl prefillPlan) meanSojourn(rate float64) float64 {
	pl = pl.atRate(rate)
	own := pl.own().mean
	if !(rate > 0) {
		return own
	}
	n := float64(pl.p.Replicas)
	rw := pl.utilization(rate)
	if rw >= 1 {
		return math.Inf(1)
	}
	lq := pl.queueLength(rw)
	if n > 1 {
		lq += (n - 1) * pl.queueLength(rate*pl.work*(n-pl.f)/(n*(n-1)))
	}
	return lq/rate + own
}

// pullSeconds is the KV pull a request's own time holds: the prompt's tokens
// at the transfer per token priced.
func (pl prefillPlan) pullSeconds() float64 {
	return pl.p.PromptTokens * pl.xfer
}

// decodeMeans is a decode pod's mean waiting count, mean requests in system
// and mean KV fill at rate, the pods balanced; ok false where the chain has
// no stationary state.
func decodeMeans(d Decode, rate float64) (lq, inSystem, fill float64, ok bool) {
	adm, isAdm := DecodeAdmission(d, rate).(Admission)
	if !isAdm {
		return 0, 0, 0, false
	}
	lamRep := rate / float64(d.Replicas)
	lq = lamRep * adm.MeanWait()
	seqs := adm.Basis.Fill * d.CapacityTokens / d.KVPerRequest
	return lq, lq + seqs, adm.Basis.Fill, true
}

// gateCredit is the count a decode pod's gate holds at rate beyond its
// own engine's: the requests dispatched to it and not yet there. From
// dispatch (a, a”) that is lam/D mbar; from decode placement (b1), the pull.
func (pl ttftPlan) gateCredit(g DecodeGate, rate float64) float64 {
	perPod := rate / float64(pl.d.Replicas)
	switch g.Form {
	case GateFormScoreCredit, GateFormConcurrency:
		return perPod * pl.pf.meanSojourn(rate)
	case GateFormPrefillHold:
		return perPod * pl.pf.pullSeconds()
	}
	return 0
}

// decodeGateScore is a decode pod's gate score at rate under g.
func (pl ttftPlan) decodeGateScore(g DecodeGate, rate float64) float64 {
	d := *pl.d
	if g.Form == GateFormScoreWaiting {
		return decodeScore(d, rate, g.QueueThreshold, g.KVThreshold)
	}
	if g.Form == GateFormDecodeQueue {
		return 0
	}
	lq, inSystem, fill, ok := decodeMeans(d, rate)
	if !ok {
		return math.Inf(1)
	}
	credit := pl.gateCredit(g, rate)
	switch g.Form {
	case GateFormScoreCredit:
		return max((credit+lq)/g.QueueThreshold, fill/g.KVThreshold)
	case GateFormConcurrency, GateFormPrefillHold:
		return (credit + inSystem) / g.Cap
	}
	return fill / g.KVThreshold // GateFormKVHold
}

// decodeGateTail is decodeScoreTail under g: the share of the time a decode
// pod's score is at least 1, at the least chain state n* whose count with
// the credit reaches the threshold. 1 where the chain has no stationary
// state, 0 where no state reaches it.
func (pl ttftPlan) decodeGateTail(g DecodeGate, rate float64) float64 {
	d := *pl.d
	if g.Form == GateFormScoreWaiting {
		return decodeScoreTail(d, rate, g.QueueThreshold, g.KVThreshold)
	}
	if g.Form == GateFormDecodeQueue {
		return 0
	}
	p := d.full()
	if p.slots > maxSlots || !(rate < d.kneeRate()) {
		return 1
	}
	c := int(p.slots)
	w, ok := solveChain(rate/float64(d.Replicas), func(m int) float64 { return d.chainMu(float64(m)) }, c)
	if !ok {
		return 1
	}
	credit := pl.gateCredit(g, rate)
	kvState := func() float64 {
		if m := math.Ceil(g.KVThreshold * d.CapacityTokens / d.KVPerRequest); m <= float64(c) {
			return m
		}
		return math.Inf(1)
	}
	var n float64
	switch g.Form {
	case GateFormScoreCredit:
		n = min(float64(c)+math.Ceil(max(0, g.QueueThreshold-credit)), kvState())
	case GateFormConcurrency, GateFormPrefillHold:
		n = math.Ceil(max(0, g.Cap-credit))
	default: // GateFormKVHold
		n = kvState()
	}
	if !(n < math.MaxInt32) {
		return 0
	}
	return w.atLeast(int(n))
}
