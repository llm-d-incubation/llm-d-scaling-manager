package whatifapi

import (
	"fmt"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// DayTPOTFloor is a bucket's TPOT target under the lowest TPOT its decode
// was measured to run at, by no more than the decode line's own error
// (whatif.TargetWithinFloorError): the two cannot be told apart, and the
// decode count Needed names can price that floor, above the target. The
// bucket is never reported as meeting the target.
type DayTPOTFloor struct {
	// Target is the TPOT target, seconds, at its statistic.
	Target float64 `json:"target"`
	// Floor is the lowest TPOT measured, seconds, at the same statistic:
	// the floor at the fewest sequences a replica its readings ran.
	Floor float64 `json:"floor"`
	// Words is the same in plain words, as every surface shows it.
	Words string `json:"words"`
}

// tpotFloorOf is the TPOT floor note of decode's rate at a TPOT target of
// target seconds (DayTPOTFloor), nil where decode is no answer under the
// measured floor.
func tpotFloorOf(decode whatif.Result, target float64) *DayTPOTFloor {
	a, ok := decode.(whatif.Answer)
	if !ok {
		return nil
	}
	if !a.HasFlag(whatif.TargetWithinFloorError) {
		return nil
	}
	f := &DayTPOTFloor{Target: target, Floor: a.Basis.Floor}
	f.Words = TPOTFloorWords(f.Floor, target)
	return f
}

// TPOTFloorWords is a TPOT target within the decode line's error under the
// lowest TPOT measured, in plain words: the floor, that more decode does
// not lower it by the data, and the target, not met as priced. floor or target 0 or
// less leaves its figure out.
func TPOTFloorWords(floor, target float64) string {
	return fmt.Sprintf("The lowest TPOT this fleet has been measured at is %s; adding decode will not lower it according to the data. The %s target is within the measurement error of it, and not met as priced.",
		msWords(floor), msWords(target))
}

// msWords is seconds s as milliseconds, to two decimals, or "unknown".
func msWords(s float64) string {
	if !(s > 0) {
		return CellUnknown
	}
	return fmt.Sprintf("%.2f ms", 1000*s)
}

// markTPOTFloor sets db's TPOT floor note from decode's rate at the needed
// count, with a TPOT target asked.
func (q *dayQuestion) markTPOTFloor(db *DayBucket, decode whatif.Result, tpotAsked bool) {
	if !tpotAsked || q.sc.TPOT == nil {
		return
	}
	db.TPOTFloor = tpotFloorOf(decode, q.sc.TPOT.Target)
}
