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

// atFloorWithinError is the fill RateForTPOT answers a target t at, and
// whether the global R_q stood in there, where the fill t sets, k, is read
// below every count the floor saw (ExtrapolatedBelowFloor) and the floor at
// the fewest sequences its readings ran (BelowBand.LeastSequences) sits
// above t by no more than the line's own error (Decode.FloorError) times
// R_q there. The answer is then the most fill the floor at those counts
// holds: the highest fill whose TPOT (tpotRead) is no more than that floor.
// ok is false wherever k stands: no error read, k not extrapolated, the
// fewest sequences not reachable, or a floor that clears t by more than
// the error, or not at all.
//
// The target and the floor are then one figure within what the line can
// tell apart, and read below the fewest sequences the floor by count falls
// away from the floor at its counts. On a live P/D bucket priced at its
// measured TPOT the floor was 11.12 ms, the line's error 0.42 ms, and a
// target of 11 ms, 1% under the 11.12 ms that 10 decode measured carrying
// 6.29 r/s, was met only at fewer than 3.02 sequences a replica: 10 decode
// carried 3.06 r/s and the bucket needed 22 where the fleet before had
// asked 11.
func (d Decode) atFloorWithinError(t, k float64, r TPOTRatio) (fill float64, global, ok bool) {
	if !(d.FloorError > 0) || !Finite(d.FloorError) {
		return 0, false, false
	}
	if _, ext := d.readFill(k); !ext {
		return 0, false, false
	}
	// The fill holding the fewest sequences, a hair over so that rounding
	// does not read it under them.
	at := d.BelowBand.LeastSequences * d.KVPerRequest / d.CapacityTokens * (1 + 1e-12)
	if _, ext := d.readFill(at); ext || !Finite(at) {
		return 0, false, false
	}
	floor := d.tpotRead(at, r)
	rk, _ := r.At(at)
	if !(floor > t) || floor-t > d.FloorError*rk {
		return 0, false, false
	}
	fill, global = d.fillForTPOTRead(math.Nextafter(floor, math.Inf(1)), r)
	return fill, global, true
}
