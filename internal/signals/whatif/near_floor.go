package whatif

import (
	"fmt"
	"math"
)

// nearFloor is RateForTPOT's refusal of a target t the floor least clears
// by no more than the line's own error (Decode.FloorError) times R_q at the
// floor: TargetNearFloor, nil where t clears it, or where no error was read.
//
// Inverted at such a target, a line answers a fill inside its own error.
// On a production P/D decode fleet a nearly flat line (B 14.8 ms, slope
// 7.9 ms over the whole cache) sat 0.2 ms under a 15 ms target: the fill it
// answered was 0.025, a replica priced at 0.85-1.4M tokens of its 5-7M,
// and the fleet sized at 86-93 decode replicas where 11 had met 15 ms in
// 71 of 73 buckets, the line reading 1.5 ms above the router's TPOT.
func (d Decode) nearFloor(t, least float64, r TPOTRatio) *Unanswerable {
	if !(d.FloorError > 0) || !Finite(d.FloorError) {
		return nil
	}
	rk, _ := r.At(0)
	margin := d.FloorError * rk
	if t-least > margin {
		return nil
	}
	u := refuse(TargetNearFloor, fmt.Sprintf("target %.4g ms clears the floor %.4g ms by %.3g ms, within the line's own error %.3g ms",
		1000*t, 1000*least, 1000*(t-least), 1000*margin))
	return &u
}

// measuredFloor is the lowest TPOT d's replicas were measured to run at,
// at the statistic r reads: the floor below the band at the fewest
// sequences a replica its readings ran (BelowBand.LeastSequences), and R_q
// at that fill. ok is false where no floor was read by count: none asked
// (BelowBand.Read), the fewest sequences unknown, an intercept that is a
// guess (readsFloor), or a fill holding those sequences that is itself
// read below the counts.
//
// Under those sequences the floor by count is extrapolated
// (ExtrapolatedBelowFloor): no reading ran a replica that light. A target
// under this floor by no more than the line's own error is answered
// between it and that extrapolation (withinFloorError); one under it by
// more is read off the extrapolation, as every figure below those counts
// is. On a live P/D bucket the floor was 11.12 ms from 3.02 sequences a
// replica and the line's error 0.42 ms; another fleet's recording measured
// a decode count past the floor's meeting a target under it, which the
// extrapolation priced and the floor alone did not.
func (d Decode) measuredFloor(r TPOTRatio) (floor, rq float64, ok bool) {
	least := d.BelowBand.LeastSequences
	if !d.BelowBand.Read || !(least > 0) || !Finite(least) || !readsFloor(d.Tier, d.Line, d.BelowBand.LeastITL) {
		return 0, 0, false
	}
	if !(d.CapacityTokens > 0) || !(d.KVPerRequest > 0) {
		return 0, 0, false
	}
	// The fill holding the fewest sequences, a hair over so that rounding
	// does not read it under them.
	at := least * d.KVPerRequest / d.CapacityTokens * (1 + 1e-12)
	if !Finite(at) {
		return 0, 0, false
	}
	if _, ext := d.readFill(at); ext {
		return 0, 0, false
	}
	floor = d.tpotRead(at, r)
	rq, _ = r.At(at)
	if !Finite(floor) || !(floor > 0) {
		return 0, 0, false
	}
	return floor, rq, true
}

// withinFloorError is the fill a mean TPOT target t is answered at where it
// is under the measured floor (measuredFloor) by no more than the line's
// own error times R_q there, e: ok false for any other target.
//
// The fill moves geometrically in t from the floor's fill, at the floor, to
// the fill the floor extended below the counts it saw prices at floor - e
// (fillForTPOTRead), at that edge: each step the target tightens grows the
// decode it needs by the same factor, so no step near the edge is larger
// than another of its size. Past the edge a target is read off that
// extended floor, so the decode a target needs is continuous across the
// floor and the edge: answered at the floor alone, it held the floor's
// count to the edge and then doubled (11 decode at 10.70 ms, 22 at 10.69 ms
// on a live P/D bucket). Where the edge is refused (nearFloor, or at or
// under tpotRead(0)) the fill stays the floor's: the targets past it are
// refused too. The TPOT priced is over t: the caller flags it.
func (d Decode) withinFloorError(t float64, r TPOTRatio) (fill float64, global, ok bool) {
	floor, rq, measured := d.measuredFloor(r)
	if !measured || !(t < floor) || !(d.FloorError > 0) || !Finite(d.FloorError) {
		return 0, false, false
	}
	e := d.FloorError * rq
	if !(floor-t <= e) {
		return 0, false, false
	}
	top, global := d.fillForTPOTRead(math.Nextafter(floor, math.Inf(1)), r)
	edge := floor - e
	if least := d.tpotRead(0, r); !(least < edge) || d.nearFloor(edge, least, r) != nil {
		return top, global, true
	}
	far, _ := d.fillForTPOTRead(edge, r)
	if !(far > 0) || !(far < top) {
		return top, global, true
	}
	return top * math.Pow(far/top, (floor-t)/e), global, true
}
