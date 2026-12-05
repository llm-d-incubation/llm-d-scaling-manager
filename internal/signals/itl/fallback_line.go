package itl

import (
	"math"
)

// Where a fallback line's slope came from (FallbackFit.Source).
const (
	// FallbackFromFloor is the line through the floor below the band,
	// its slope the least-squares one of the readings about that point.
	FallbackFromFloor = "floor"
	// FallbackFromReadings is the readings' own least-squares line, where
	// no floor was read or the line through it is not a line.
	FallbackFromReadings = "readings"
)

// FallbackMinReadings is the fewest readings a fallback line is fitted
// from.
const FallbackMinReadings = 3

// FallbackFit is a decode line read where no line of the variant's own
// fits: Model, its Source (FallbackFromFloor, FallbackFromReadings), the
// readings it rests on and the fill they span, and SlopeError, the
// standard error of the slope, in seconds per unit of fill, 0 where too
// few readings leave one unread.
type FallbackFit struct {
	Model      Model
	Source     string
	Readings   int
	Spread     float64
	SlopeError float64
}

// FallbackStackedSpread is the fill spread under which a window's readings
// stack at one fill: a sixth of DefaultMinKSpread. Readings there say
// nothing for or against a slope, so a fallback line that refuses on them
// is no evidence against one (the capacity planner's class prior,
// saturation.SwitchDecodeClassPriorStacked).
const FallbackStackedSpread = DefaultMinKSpread / 6

// ReadingsSpread is the fill the usable readings (UsableReadings) span,
// the largest less the least; 0 with fewer than two.
func ReadingsSpread(readings []Observation) float64 {
	lo, hi, n := math.Inf(1), math.Inf(-1), 0
	for _, o := range readings {
		if finitePositive(o.K) && finitePositive(o.ITLSec) {
			lo, hi, n = min(lo, o.K), max(hi, o.K), n+1
		}
	}
	if n < 2 {
		return 0
	}
	return hi - lo
}

// UsableReadings is how many of readings have a fill and an ITL above 0,
// the readings FallbackLine fits from.
func UsableReadings(readings []Observation) int {
	n := 0
	for _, o := range readings {
		if finitePositive(o.K) && finitePositive(o.ITLSec) {
			n++
		}
	}
	return n
}

// FallbackLine is the line a decode variant with no full fit is priced on
// (the capacity planner's decode fallback,
// saturation.SwitchDecodeFallbackLine): the line through floor, the floor
// read below the band (Floor: its ITL at its fill), with the least-squares
// slope of readings about that point; else, with no floor or where that
// gives no line (no reading above the floor's fill, a slope that is not
// positive, an intercept that is not), the readings' own least-squares line
// (Fit). ok is false with fewer than FallbackMinReadings usable readings,
// or where neither gives a line with a positive slope and intercept.
//
// Its readings need not span DefaultMinKSpread: that is the case it is for.
// So the slope may rest on a narrow fill range, and SlopeError says how
// well: the figures priced on it carry a band calibrated on recordings
// where the full line is known (whatif.DecodeFallbackBand).
func FallbackLine(floor Observation, readings []Observation) (FallbackFit, bool) {
	rs := make([]Observation, 0, len(readings))
	for _, o := range readings {
		if finitePositive(o.K) && finitePositive(o.ITLSec) {
			rs = append(rs, o)
		}
	}
	if len(rs) < FallbackMinReadings {
		return FallbackFit{}, false
	}
	lo, hi := rs[0].K, rs[0].K
	for _, o := range rs[1:] {
		lo, hi = min(lo, o.K), max(hi, o.K)
	}
	if finitePositive(floor.ITLSec) && floor.K >= 0 && !math.IsInf(floor.K, 0) {
		if f, ok := throughFloor(floor, rs); ok {
			f.Spread = hi - min(lo, floor.K)
			return f, true
		}
	}
	m, ok := Fit(rs)
	if !ok || !(m.B > 0) {
		return FallbackFit{}, false
	}
	return FallbackFit{Model: m, Source: FallbackFromReadings, Readings: len(rs), Spread: hi - lo,
		SlopeError: slopeError(rs, m, false, 0)}, true
}

// throughFloor is the line through floor with the least-squares slope of
// rs about it, over the readings above the floor's fill.
func throughFloor(floor Observation, rs []Observation) (FallbackFit, bool) {
	var sxy, sxx float64
	n := 0
	for _, o := range rs {
		dk := o.K - floor.K
		if !(dk > 0) {
			continue
		}
		sxy += dk * (o.ITLSec - floor.ITLSec)
		sxx += dk * dk
		n++
	}
	if n < FallbackMinReadings || !(sxx > 0) {
		return FallbackFit{}, false
	}
	a := sxy / sxx
	m := Model{A: a, B: floor.ITLSec - a*floor.K}
	if !ValidModel(m.A, m.B) || !(m.B > 0) {
		return FallbackFit{}, false
	}
	return FallbackFit{Model: m, Source: FallbackFromFloor, Readings: n, SlopeError: slopeError(rs, m, true, floor.K)}, true
}

// slopeError is the standard error of m's slope on rs: the residuals'
// variance over the fill's sum of squares, about the floor's fill k0 for a
// line pinned through a point (anchored), about the readings' mean
// otherwise. 0 where the readings leave no degree of freedom.
func slopeError(rs []Observation, m Model, anchored bool, k0 float64) float64 {
	var kbar float64
	for _, o := range rs {
		kbar += o.K
	}
	kbar /= float64(len(rs))
	var ss, sxx float64
	n := 0
	for _, o := range rs {
		if anchored && !(o.K > k0) {
			continue
		}
		r := o.ITLSec - m.ITLAt(o.K)
		ss += r * r
		d := o.K - kbar
		if anchored {
			d = o.K - k0
		}
		sxx += d * d
		n++
	}
	free := n - 2
	if anchored {
		free = n - 1
	}
	if free < 1 || !(sxx > 0) {
		return 0
	}
	return math.Sqrt(ss / float64(free) / sxx)
}
