package itl

import "math"

// LineErrorMinReadings is the fewest readings LineError reads an error
// from.
const LineErrorMinReadings = 3

// LineError is m's own error against readings, seconds of ITL: the root
// mean square of the residuals ITLSec - m.ITLAt(K) over the readings with a
// finite positive fill and ITL. 0, unread, with fewer than
// LineErrorMinReadings of them or a zero line.
//
// It is the error a target near the floor is judged against
// (whatif.Decode.FloorError): the controller and the capacity planner read
// it from the readings the same line rests on, so both refuse the same
// target (whatif.TargetNearFloor).
func LineError(readings []Observation, m Model) float64 {
	if m.IsZero() {
		return 0
	}
	var ss float64
	n := 0
	for _, o := range readings {
		if !finitePositive(o.K) || !finitePositive(o.ITLSec) {
			continue
		}
		r := o.ITLSec - m.ITLAt(o.K)
		ss += r * r
		n++
	}
	if n < LineErrorMinReadings {
		return 0
	}
	return math.Sqrt(ss / float64(n))
}
