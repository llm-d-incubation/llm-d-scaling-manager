package itl

import (
	"maps"
	"math"
	"slices"
)

// The floor below the band: a low quantile of the mean ITLs a variant's
// replicas read at a fill under the band's bottom, the readings a fit drops
// as idle. Each is A times its small fill above B, so the floor is an upper
// bound on the engine's own floor B, and close to it.
//
// Two readers share it. The capacity planner reads the line below the band
// down to it (whatif.BelowBand.LeastITL). The tracker pins a key with no
// learned B through it, read at its fill (Admission.BaselineFromFloor).

const (
	// BelowBandWindow is how many of a variant's latest readings below the
	// band its floor is read from: an hour of one replica at the 15 s cycle.
	// The capacity planner's replay bounds them by this count alone; the
	// tracker ages them out at DefaultObservationMaxAge too (Evidence.PruneBelowBand),
	// and drops them with the key's window on a rollout or a shape move.
	BelowBandWindow = 240
	// BelowBandMinReadings is the fewest readings a floor is read from;
	// fewer is no floor.
	BelowBandMinReadings = 10
	// BelowBandQuantile is the floor's quantile: a low one, not the least,
	// so one window that read low does not set it.
	BelowBandQuantile = 0.10
)

// belowBandIndex is the index, in n readings sorted by ITL, of the floor:
// floor(BelowBandQuantile*n), so that with ten readings the least is passed
// over; -1 with fewer than BelowBandMinReadings.
func belowBandIndex(n int) int {
	if n < BelowBandMinReadings {
		return -1
	}
	return int(BelowBandQuantile * float64(n))
}

// BelowBandFloor is the floor below the band read from xs, mean ITLs in
// seconds: their BelowBandQuantile quantile (belowBandIndex). 0 with fewer
// than BelowBandMinReadings.
func BelowBandFloor(xs []float64) float64 {
	i := belowBandIndex(len(xs))
	if i < 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[i]
}

// belowBandPoint is the floor of the readings under lo, the band's bottom
// now, as BelowBandFloor reads it, and the fill it was read at: the reading
// at belowBandIndex by ITL. A reading kept under an older, higher bottom is
// not below this band, and is not read. ok is false with too few.
func belowBandPoint(readings []Observation, lo float64) (Observation, bool) {
	s := make([]Observation, 0, len(readings))
	for _, o := range readings {
		if o.K < lo {
			s = append(s, o)
		}
	}
	i := belowBandIndex(len(s))
	if i < 0 {
		return Observation{}, false
	}
	slices.SortStableFunc(s, func(a, b Observation) int {
		switch {
		case a.ITLSec < b.ITLSec:
			return -1
		case a.ITLSec > b.ITLSec:
			return 1
		}
		return 0
	})
	return s[i], true
}

// floorMinGap is how far above the floor's fill the pinned fit's mean fill
// must sit, as a multiple of it (floorIntercept).
const floorMinGap = 2.0

// BelowBandPoint is the floor of readings, as BelowBandFloor reads it from
// their ITLs, with the fill it was read at; ok is false with fewer than
// BelowBandMinReadings. Every reading is taken as below the band: the
// capacity planner keeps only those (whatif.BelowBand.LeastITL).
func BelowBandPoint(readings []Observation) (Observation, bool) {
	return belowBandPoint(readings, math.Inf(1))
}

// BelowBandByCount is the fewest sequences a replica ran in readings, the
// readings a floor below the band is read from (BelowBandPoint), and the
// floor kept by those sequences (whatif.BelowBand.ByCount). sequences is the
// count each reading ran on its replica, index for index. The readings are
// grouped by octave of their sequences, each group's floor read as the
// whole floor is (BelowBandPoint, the sequences in place of the fill), and
// byCount is the line through those floors (Fit). A floor read at 20
// sequences a replica does not stand for one (issue
// llm-d-incubation/llm-d-scaling-manager#286).
//
// least is 0 with no floor, with sequences not one a reading, or where a
// reading's count was not read (0, or not finite): the floor then stands for
// every count. byCount is the zero Model with fewer than two groups holding
// a floor, or where the fit fails.
//
// The capacity planner's replay and the slo analyzer's TPOT mean (under
// slo.SwitchTPOTBelowBand) build the floor by count with it, each through
// the Evidence a BelowBandKeeper keeps; the controller's TTFT decode leaves
// whatif.Decode.BelowBand unset.
func BelowBandByCount(readings []Observation, sequences []float64) (least float64, byCount Model) {
	if _, ok := BelowBandPoint(readings); !ok || len(sequences) != len(readings) {
		return 0, Model{}
	}
	least = math.Inf(1)
	groups := map[float64][]Observation{}
	for i, n := range sequences {
		if !(n > 0) || math.IsInf(n, 0) {
			return 0, Model{}
		}
		least = min(least, n)
		g := math.Floor(math.Log2(n))
		groups[g] = append(groups[g], Observation{K: n, ITLSec: readings[i].ITLSec})
	}
	floors := make([]Observation, 0, len(groups))
	for _, g := range slices.Sorted(maps.Keys(groups)) {
		if p, ok := BelowBandPoint(groups[g]); ok {
			floors = append(floors, p)
		}
	}
	byCount, _ = Fit(floors)
	return least, byCount
}

// FloorIntercept is the intercept B of the line through floor and the mean
// point of readings, the rule the tracker pins B by under
// Admission.BaselineFromFloor (floorIntercept), for the capacity planner to
// state B from the floor where the line's own is the default. ok is false
// where floorIntercept refuses.
func FloorIntercept(readings []Observation, floor Observation) (float64, bool) {
	return floorIntercept(readings, floor)
}

// floorIntercept is the B that puts the pinned fit over pinned through the
// floor reading at its own fill: the pinned fit's line passes through the
// mean point (kbar, ITLbar) of its readings (pinnedSlope), so the line
// through that point and (floor.K, floor.ITLSec) has intercept
// (floor.ITLSec*kbar - ITLbar*floor.K) / (kbar - floor.K). On readings of a
// true line that is its B: pinned at the floor's ITL itself, as if read at
// no fill, B is high by A times the floor's fill and the slope low, so the
// line prices under the truth past its readings.
//
// The intercept's gain on an error e in the readings' mean is
// floor.K / (kbar - floor.K), and on an error d in the floor's ITL
// kbar / (kbar - floor.K): a floor read just under the band against readings
// just above it turns a 0.4 ms error into several. So the mean must sit at
// floorMinGap times the floor's fill or more, where the first gain is at
// most 1 and the second at most 2: B errs by no more than the readings do.
//
// ok is false when the mean is under that, or the intercept is not in
// (0, floor.ITLSec].
func floorIntercept(pinned []Observation, floor Observation) (float64, bool) {
	var k, y float64
	n := 0
	for _, o := range pinned {
		if !(o.K > 0) || !(o.ITLSec > 0) || math.IsInf(o.K, 0) || math.IsInf(o.ITLSec, 0) {
			continue
		}
		k += o.K
		y += o.ITLSec
		n++
	}
	if n == 0 {
		return 0, false
	}
	kbar, ybar := k/float64(n), y/float64(n)
	if !(kbar >= floorMinGap*floor.K) || !(kbar > floor.K) {
		return 0, false
	}
	b := (floor.ITLSec*kbar - ybar*floor.K) / (kbar - floor.K)
	if !(b > 0) || b > floor.ITLSec || math.IsInf(b, 0) {
		return 0, false
	}
	return b, true
}

// floorRiseZ is how many standard errors the rise from the floor to the
// pinned readings' mean must clear for the line through them to be read
// (floorInterceptIdentified): two, a rise told from no rise at about 95 %.
const floorRiseZ = 2.0

// floorInterceptIdentified is floorIntercept's B, accepted by whether the
// slope it rests on is identified in the readings' own noise, not by the
// fixed floorMinGap ratio (Admission.FloorInterceptIdentified).
//
// The line runs through the floor (floor.K, floor.ITLSec) and the pinned
// readings' mean point (kbar, ybar). Its slope is the rise ybar - floor.ITLSec
// over kbar - floor.K, and the rise carries the error of the floor, floorSE
// (belowBandSpread), and of the mean: the readings' scatter about that line
// over the root of the independent readings among them (independentReadings).
// The intercept is taken where the rise is at least floorRiseZ of their
// combined standard error. The slope is then known to be above zero, and its
// error moves B by at most half of A times the floor's fill, the bias of
// pinning B at the floor's ITL itself. A narrow fill spread is accepted where
// the readings are quiet enough to read a slope across it, and refused where
// they are not; floorMinGap refused a fleet whose mean sat 1.4 times the
// floor's fill whatever its noise.
//
// ok is false with fewer than three usable readings, a mean fill not above
// the floor's, a floorSE that is negative or not finite, a rise under the
// bar, or an intercept not in (0, floor.ITLSec].
func floorInterceptIdentified(pinned []Observation, floor Observation, floorSE float64) (float64, bool) {
	b, _, ok := floorRise(pinned, floor, floorSE)
	return b, ok
}

// floorInterceptBounded is floorInterceptIdentified's B held at or above
// floor.ITLSec less floorRiseZ standard errors of the rise
// (Admission.FloorInterceptBounded). On a true line B is the floor's ITL
// less A times the floor's fill, so a B further under the floor than the
// rise's own noise is a slope read too steep from too narrow a fill spread,
// not an intercept: on a client day the identified rule alone pinned B at
// 1.3 ms against a 12.7 ms low-load TPOT.
func floorInterceptBounded(pinned []Observation, floor Observation, floorSE float64) (float64, bool) {
	b, se, ok := floorRise(pinned, floor, floorSE)
	if !ok {
		return 0, false
	}
	if lo := floor.ITLSec - floorRiseZ*se; b < lo {
		b = lo
	}
	if !(b > 0) {
		return 0, false
	}
	return b, true
}

// floorRise is floorInterceptIdentified's B and the standard error of the
// rise it rests on, ok as floorInterceptIdentified's.
func floorRise(pinned []Observation, floor Observation, floorSE float64) (b, se float64, ok bool) {
	use := make([]Observation, 0, len(pinned))
	var k, y float64
	for _, o := range pinned {
		if !(o.K > 0) || !(o.ITLSec > 0) || math.IsInf(o.K, 0) || math.IsInf(o.ITLSec, 0) {
			continue
		}
		use = append(use, o)
		k += o.K
		y += o.ITLSec
	}
	n := len(use)
	if n < 3 || !(floorSE >= 0) || math.IsInf(floorSE, 0) {
		return 0, 0, false
	}
	kbar, ybar := k/float64(n), y/float64(n)
	if !(kbar > floor.K) {
		return 0, 0, false
	}
	rise := ybar - floor.ITLSec
	slope := rise / (kbar - floor.K)
	var ss float64
	for _, o := range use {
		r := o.ITLSec - ybar - slope*(o.K-kbar)
		ss += r * r
	}
	meanSE := math.Sqrt(ss/float64(n-2)) / math.Sqrt(float64(independentReadings(use)))
	se = math.Hypot(floorSE, meanSE)
	if !(rise > 0) || !(rise >= floorRiseZ*se) {
		return 0, 0, false
	}
	b = floor.ITLSec - slope*floor.K
	if !(b > 0) || b > floor.ITLSec || math.IsInf(b, 0) {
		return 0, 0, false
	}
	return b, se, true
}

// independentReadings is how many of readings carry errors of their own: one
// per replica a minute. A reading is a replica's mean ITL over a one-minute
// window, read every cycle, so readings of one replica closer than a minute
// share most of their tokens and their errors; counted one each, they would
// shrink the mean's standard error by the root of the overlap. At least 1.
func independentReadings(readings []Observation) int {
	type slot struct {
		pod    string
		minute int64
	}
	seen := make(map[slot]bool, len(readings))
	for _, o := range readings {
		seen[slot{o.pod, o.Timestamp.Unix() / 60}] = true
	}
	return max(len(seen), 1)
}

// belowBandSpread is the standard error of the floor below the band, the
// BelowBandQuantile quantile of the readings under lo (belowBandPoint), read
// without assuming a distribution: half the ITL spread between the readings
// one standard error of rank either side of it, sqrt(m p (1-p)) on m
// independent readings (independentReadings), carried to the readings' own
// ranks. -1 with too few readings for a floor.
func belowBandSpread(readings []Observation, lo float64) float64 {
	under := make([]Observation, 0, len(readings))
	for _, o := range readings {
		if o.K < lo {
			under = append(under, o)
		}
	}
	n := len(under)
	i := belowBandIndex(n)
	if i < 0 {
		return -1
	}
	s := make([]float64, n)
	for j, o := range under {
		s[j] = o.ITLSec
	}
	slices.Sort(s)
	m := float64(independentReadings(under))
	p := BelowBandQuantile
	off := int(math.Ceil(math.Sqrt(m*p*(1-p)) * float64(n) / m))
	return (s[min(i+off, n-1)] - s[max(i-off, 0)]) / 2
}
