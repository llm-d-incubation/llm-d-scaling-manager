package whatif

import "fmt"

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
