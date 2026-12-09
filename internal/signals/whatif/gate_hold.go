package whatif

import "math"

// The decode side of the router gate's hold (docs/plans/engine/model-port-1208.md,
// component 1). The llm-d-router flow-control gate holds dispatch once every
// pod's score reaches n; in the v1.0.0 credit a decode pod's score is
// lam/D (mbar + Z), so the onset X* is the least fleet rate lam with
//
//	lam H(lam) = n D,   H(lam) = mbar(lam) + Z(lam),
//
// mbar the prefill sojourn at lam and Z the decode-side time: the KV pull and
// the first decode step. The pull shares the decode pod's link, so it is a
// processor-sharing queue on it:
//
//	Z(lam) = (tau + p KVB / R) / (1 - (lam / D) p KVB / C) + a_dec,
//
// tau and R the lone pull's fixed time and rate, C the link's capacity under
// contention. The hold used to drop C (the flat pull tau + p KVB / R +
// a_dec): a bug, fixed without a switch. A C under R is floored at R, since
// the shared link carries at least what one pull gets alone; an unidentified
// C keeps the flat pull. KVB is the model's KV bytes a token
// (capacity.ModelConfig.KVBytesPerToken), not a constant.
//
// The prefill sojourn mbar is the caller's (GateOnset's hold argument): the
// prefill rank law (packing, the lockstep pod) is still moving, and plugs in
// there without touching the gate.

// GateDefaultKVBytes is the KV bytes a token a GateRow reads when its own is
// not known: the value the gate row was fitted at before KVB came from the
// model's config (a 64-layer, 8-KV-head, 128-dim bf16 model).
const GateDefaultKVBytes = 262144.0

// GateUnidentifiedCapacity is the link capacity, bytes a second, at or above
// which a fitted C is taken as unidentified: the pull fit ran to its bound
// and never saw contention.
const GateUnidentifiedCapacity = 0.99e12

// GateRow is one decode pod's KV pull and first step, as the gate row fits
// them.
type GateRow struct {
	// Tau is the lone pull's fixed time, seconds.
	Tau float64
	// Rate is R, the bytes a second a lone pull moves.
	Rate float64
	// Capacity is C, the bytes a second the pod's link carries under
	// contention; 0 where the fit did not identify it.
	Capacity float64
	// KVBytes is KVB, the KV bytes a token; 0 reads GateDefaultKVBytes.
	KVBytes float64
	// ADec is the decode scheduler's pickup and first step, seconds.
	ADec float64
}

func (g GateRow) kvBytes() float64 {
	if g.KVBytes > 0 {
		return g.KVBytes
	}
	return GateDefaultKVBytes
}

// linkCapacity is C as the hold reads it: 0 where unidentified, else at
// least Rate.
func (g GateRow) linkCapacity() float64 {
	if !(g.Capacity > 0) || g.Capacity >= GateUnidentifiedCapacity {
		return 0
	}
	return max(g.Capacity, g.Rate)
}

// Hold is Z, the decode-side time of the gate hold, at lamD requests a
// second per decode pod and prompt tokens moved a request. +Inf where the
// link cannot carry the rate (link load at least 1). A lamD that is not a
// finite non-negative rate reads the flat pull.
func (g GateRow) Hold(lamD, prompt float64) float64 {
	kvb := g.kvBytes()
	pull := g.Tau + prompt*kvb/g.Rate
	c := g.linkCapacity()
	if c > 0 && Finite(lamD) && lamD >= 0 {
		load := lamD * prompt * kvb / c
		if load >= 1 {
			return math.Inf(1)
		}
		return pull/(1-load) + g.ADec
	}
	return pull + g.ADec
}

// LinkPole is the fleet rate at which decodePods links saturate on prompts
// of prompt tokens: +Inf with C unidentified.
func (g GateRow) LinkPole(decodePods int, prompt float64) float64 {
	c := g.linkCapacity()
	if c == 0 || !(prompt > 0) {
		return math.Inf(1)
	}
	return float64(decodePods) * c / (prompt * g.kvBytes())
}

// GateOnset is X*, the least fleet rate lam in [0, lamMax) with
// lam hold(lam) >= n decodePods (MODEL-SPEC G3), by 100 halvings; lamMax
// where no rate below it reaches the threshold (the prefill pole binds).
// hold is H(lam) = mbar(lam) + Z(lam / D); it must be non-decreasing, which
// makes the root unique. lamMax is the lesser of the prefill pole and
// LinkPole.
func GateOnset(n float64, decodePods int, hold func(lam float64) float64, lamMax float64) float64 {
	need := n * float64(decodePods)
	top := lamMax * (1 - 1e-12)
	if !(top*hold(top) >= need) {
		return lamMax
	}
	lo, hi := 0.0, lamMax
	for range 100 {
		mid := 0.5 * (lo + hi)
		if mid*hold(mid) >= need {
			hi = mid
		} else {
			lo = mid
		}
	}
	return hi
}
