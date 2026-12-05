package itl

import (
	"math"
	"time"
)

// PriorAnchor is the point a class prior's line is anchored at
// (PriorLine): the mean fill and the mean ITL of the readings taken at the
// latest time any of readings was, the live measurement a cold start has
// on its first cycle. ok is false where no reading has a fill and an ITL
// above 0.
func PriorAnchor(readings []Observation) (Observation, bool) {
	var last time.Time
	for _, o := range readings {
		if finitePositive(o.K) && finitePositive(o.ITLSec) && o.Timestamp.After(last) {
			last = o.Timestamp
		}
	}
	var k, y float64
	n := 0
	for _, o := range readings {
		if !finitePositive(o.K) || !finitePositive(o.ITLSec) || !o.Timestamp.Equal(last) {
			continue
		}
		k += o.K
		y += o.ITLSec
		n++
	}
	if n == 0 {
		return Observation{}, false
	}
	return Observation{K: k / float64(n), ITLSec: y / float64(n), Timestamp: last}, true
}

// PriorLine is the line a variant with no line of its own, none to borrow
// and none its readings fit is priced on, from a class prior: the slope
// over the intercept, ratio (per unit of fill), which a model class's full
// lines hold, and the live measurement anchor (PriorAnchor). It runs
// through the anchor, B = ITL/(1 + ratio K) and A = ratio B. ok is false
// for a ratio that is not above 0, an anchor without a fill and an ITL
// above 0, or a line that is not one (ValidModel).
func PriorLine(ratio float64, anchor Observation) (Model, bool) {
	if !finitePositive(ratio) || !finitePositive(anchor.ITLSec) || anchor.K < 0 || math.IsInf(anchor.K, 0) || math.IsNaN(anchor.K) {
		return Model{}, false
	}
	b := anchor.ITLSec / (1 + ratio*anchor.K)
	m := Model{A: ratio * b, B: b}
	if !ValidModel(m.A, m.B) || !(m.B > 0) {
		return Model{}, false
	}
	return m, true
}
