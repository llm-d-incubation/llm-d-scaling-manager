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
// (ExtrapolatedBelowFloor): no reading ran a replica that light. A mean
// TPOT target is read against this floor and its edge (floorWindow).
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

// TPOTFloorUnreachable is the words a TPOT target under the measured floor
// by more than the line's own error is refused with (belowMeasuredFloor):
// no reading ran a replica at a lower TPOT, and more decode replicas do
// not lower it.
const TPOTFloorUnreachable = "target below the measured TPOT floor: not reachable by adding replicas"

// floorWindow is the one floor RateForTPOT reads a mean TPOT target
// against: the measured floor (measuredFloor), and its edge, that floor
// less the line's own error (Decode.FloorError) times R_q there. ok is
// false where no floor was measured or no error read. A target in
// [edge, floor) is answered at the floor (atFloorWithinError); one under
// the edge is refused (belowMeasuredFloor). Both read this one edge, so
// no target between them is answered off the floor extended below the
// counts it saw: on a live P/D bucket (floor 11.12 ms, edge 10.70 ms)
// that read asked 22 decode at 10.69 ms where 10.70 ms asked 11, and
// refused at 10.68 ms.
func (d Decode) floorWindow(r TPOTRatio) (floor, edge float64, ok bool) {
	if !(d.FloorError > 0) || !Finite(d.FloorError) {
		return 0, 0, false
	}
	floor, rq, ok := d.measuredFloor(r)
	if !ok {
		return 0, 0, false
	}
	return floor, floor - d.FloorError*rq, true
}

// belowMeasuredFloor is RateForTPOT's refusal of a target t under the
// floor's edge (floorWindow): TargetBelowFloor, in plain words
// (TPOTFloorUnreachable); nil where t is at or over the edge, or no floor
// was measured.
func (d Decode) belowMeasuredFloor(t float64, r TPOTRatio) *Unanswerable {
	floor, edge, ok := d.floorWindow(r)
	if !ok || !(t < edge) {
		return nil
	}
	if _, rq, ok := d.measuredFloor(r); ok {
		if u := unresolvedPercentile(t, floor, edge, rq, r); u != nil {
			return u
		}
	}
	u := refuse(TargetBelowFloor, fmt.Sprintf("%s (target %.4g ms; the lowest TPOT measured is %.4g ms, and the line's own error %.3g ms)",
		TPOTFloorUnreachable, 1000*t, 1000*floor, 1000*(floor-edge)))
	return &u
}

// TPOTPercentileUnresolved is the words a TPOT percentile target under the
// priced floor, but not under the least the histogram allows there, is
// refused with (unresolvedPercentile).
const TPOTPercentileUnresolved = "the TPOT percentile cannot be resolved this low with this histogram: the target may or may not be met at the floor, and the planner cannot tell"

// unresolvedPercentile is the refusal of a percentile target t under a
// floor priced at R_q (floor, its edge less the line's error, rq the R_q
// there) where t is not under the least the histogram allows: the floor's
// mean times r.Lower, the q bucket's lower edge over the mean. R_q reads
// the q bucket at its upper edge (readWindow), so the priced floor is an
// upper bound on the percentile there, and a target in the bucket is no
// more shown unreachable than reachable. On the live P/D window a TPOT p90
// of 12 ms read "not reachable by adding replicas" against a p90 floor of
// 12.8-14.1 ms that was the 10-15 ms bucket's upper edge read through R_q.
// Refused as TargetBelowFloor (no count is shown to meet it), flagged
// TPOTPercentileUnresolved, in its own words. Nil for the mean (no Lower),
// or a t under the lower bound too.
func unresolvedPercentile(t, floor, edge, rq float64, r TPOTRatio) *Unanswerable {
	if !(r.Lower > 0) || !Finite(r.Lower) || !(rq > r.Lower) || !(rq > 0) {
		return nil
	}
	lo := edge / rq * r.Lower
	if !Finite(lo) || t < lo {
		return nil
	}
	u := refuse(TargetBelowFloor, fmt.Sprintf("%s (target %.4g ms; at the lowest TPOT measured the percentile lies between %.4g and %.4g ms, one histogram bucket read at its upper edge)",
		TPOTPercentileUnresolved, 1000*t, 1000*floor/rq*r.Lower, 1000*floor))
	u.Flags = []Flag{TPOTPercentileUnresolvedFlag}
	return &u
}

// atFloorWithinError is the fill RateForTPOT answers a target t at, and
// whether the global R_q stood in there, where t is under the measured
// floor and at or over its edge (floorWindow) and the fill t sets, k, is
// read below every count the floor saw (ExtrapolatedBelowFloor): the most
// fill the floor holds, the highest whose TPOT (tpotRead) is no more than
// it. The answer is the floor's own count, flagged TargetWithinFloorError:
// the target and the floor cannot be told apart, and nothing measured
// says more decode lower the TPOT. ok is false wherever k stands.
//
// On a live P/D bucket the floor was 11.12 ms from 3.02 sequences a
// replica and the line's error 0.42 ms. Read below those counts, 11 ms
// needed 22 decode; read between the floor and that extrapolation, 14,
// which the forward read priced at 11.12 ms as it priced 12 to 21. At the
// floor it needs 11, which the forward read prices at 11.07 ms, under
// every smaller count's.
func (d Decode) atFloorWithinError(t, k float64, r TPOTRatio) (fill float64, global, ok bool) {
	floor, edge, measured := d.floorWindow(r)
	if !measured || !(t < floor) || t < edge {
		return 0, false, false
	}
	if _, ext := d.readFill(k); !ext {
		return 0, false, false
	}
	fill, global = d.fillForTPOTRead(math.Nextafter(floor, math.Inf(1)), r)
	return fill, global, true
}
