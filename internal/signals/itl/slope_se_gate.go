package itl

import (
	"math"
	"time"
)

// The full fit gated on its slope's standard error (Admission.SlopeSEGate).
//
// The default gate takes the full fit once DefaultMinSamples steady readings
// spread over DefaultMinKSpread (0.30) of the fill. A P/D decode fleet whose
// groups fill to 0.07-0.33 over a whole day meets that spread in under 2% of
// its minutes, though its readings hold the line: on four production days the
// decode groups' minute-mean fill against their minute ITL fits with R^2
// 0.95-0.99 and a slope known to +/-3-5%. The spread is a proxy for what the
// fit needs, a slope it can tell from noise; the gate reads that directly.
//
// With the gate the full fit is taken when the steady readings give a
// positive slope whose standard error is at most DefaultSEGateMaxSlopeRelSE
// of it (slopeRelSE), and kept down to DefaultSEGateClearSlopeRelSE under the
// tier latch. The window holds DefaultObservationMaxAge of readings, up to
// DefaultSEGateWindowMaxSize of them, not the latest DefaultWindowMaxSize:
// twenty readings are under two cycles of an eleven-group fleet, too few to
// read a slope's error from. The band's floor is DefaultSEGateMinObservableK
// where the policy states none (GateFloor).
const (
	// DefaultSEGateMaxSlopeRelSE is the relative standard error of the
	// slope under which the gate takes the full fit. Chosen on the
	// calibration day of its pre-registration only, the smallest of 0.05,
	// 0.10, 0.15 and 0.20 that formed a line in 90% of its 30-minute
	// windows (every one did, in all of them).
	DefaultSEGateMaxSlopeRelSE = 0.05
	// DefaultSEGateClearSlopeRelSE is the relative standard error under
	// which a key already at the full fit keeps it (Admission.TierHysteresis):
	// half again the set value, as DefaultClearKSpread is below
	// DefaultMinKSpread.
	DefaultSEGateClearSlopeRelSE = 1.5 * DefaultSEGateMaxSlopeRelSE
	// DefaultSEGateWindowMaxSize is the most readings the gate's main window
	// keeps (its steady window twice that): DefaultObservationMaxAge of a
	// fleet of 34 replicas at a 15 s cycle. The age bounds the window; the
	// size bounds the work on a larger fleet.
	DefaultSEGateWindowMaxSize = 4096
	// DefaultSEGateMinObservableK is the band's floor under the gate where
	// the policy states none: AdaptiveBandFloorMin's 0.05 in the saturation
	// analyzer, under which a replica holds a request or two. On four
	// production days the decode groups' readings at a fill of 0.05-0.15 sit on the line
	// the readings above 0.15 fit, and the floor of 0.15 left out 35-94% of
	// them.
	DefaultSEGateMinObservableK = 0.05
	// DefaultReadingSpan is the span of one reading's ITL: the rate[1m] its
	// mean is taken over. Readings of one replica inside one span repeat the
	// same minute, so the slope's error counts them once (slopeRelSE).
	DefaultReadingSpan = time.Minute
)

// GateFloor is the band's floor the line reads under the gate: lo, the
// policy's, where the policy states one (stated), and otherwise the lower of
// lo and DefaultSEGateMinObservableK.
func GateFloor(lo float64, stated bool) float64 {
	if stated {
		return lo
	}
	return min(lo, DefaultSEGateMinObservableK)
}

// windowSizes is the size of a key's main window and of its steady one under
// the admission: the gate's (DefaultSEGateWindowMaxSize, twice that), or the
// defaults (DefaultWindowMaxSize, DefaultSteadyWindowMaxSize).
func (a Admission) windowSizes() (main, steady int) {
	if a.SlopeSEGate {
		return DefaultSEGateWindowMaxSize, 2 * DefaultSEGateWindowMaxSize
	}
	return DefaultWindowMaxSize, DefaultSteadyWindowMaxSize
}

// newKeyWindow is newKeyWindow under the admission: judged Ready by the
// gate's rule under SlopeSEGate.
func (a Admission) newKeyWindow(size int) *Window {
	w := newKeyWindow(size)
	if a.SlopeSEGate {
		w.maxSlopeRelSE = DefaultSEGateMaxSlopeRelSE
	}
	return w
}

// setReady reports whether steady readings earn the full fit: the gate's
// rule under SlopeSEGate, and the window's (DefaultMinSamples, spread
// DefaultMinKSpread) otherwise.
func (a Admission) setReady(steady []Observation) bool {
	if a.SlopeSEGate {
		return seReady(steady, DefaultMinSamples, DefaultSEGateMaxSlopeRelSE)
	}
	return ready(steady, DefaultMinSamples, DefaultMinKSpread)
}

// clearReady reports whether steady readings keep a key at the full fit
// (the tier latch's clear values): DefaultSEGateClearSlopeRelSE under
// SlopeSEGate, DefaultClearKSpread otherwise.
func (a Admission) clearReady(steady []Observation) bool {
	if a.SlopeSEGate {
		return seReady(steady, DefaultClearMinSamples, DefaultSEGateClearSlopeRelSE)
	}
	return clearReady(steady)
}

// seReady reports whether obs holds at least minSamples readings and a
// positive slope whose relative standard error is at most maxRelSE.
func seReady(obs []Observation, minSamples int, maxRelSE float64) bool {
	return len(obs) >= minSamples && slopeRelSE(obs) <= maxRelSE
}

// slopeRelSE is the standard error of the least-squares slope of obs over
// the slope, +Inf where the slope is not positive or its error cannot be
// read.
//
// The residual variance is read from every reading, the sample count from
// the distinct replica-spans they cover (DefaultReadingSpan): at a 15 s cycle
// a replica's four readings of one minute are one minute's ITL read four
// times, and counted four times they would shrink the error by half. A
// reading's replica is Observation.pod; readings with none count as one
// replica.
func slopeRelSE(obs []Observation) float64 {
	n := len(obs)
	if n < 3 {
		return math.Inf(1)
	}
	var mk, my float64
	for _, o := range obs {
		mk += o.K
		my += o.ITLSec
	}
	mk /= float64(n)
	my /= float64(n)
	var sxx, sxy float64
	for _, o := range obs {
		sxx += (o.K - mk) * (o.K - mk)
		sxy += (o.K - mk) * (o.ITLSec - my)
	}
	// One fill, up to rounding (Fit's own guard on its denominator).
	if !(sxx*float64(n) >= 1e-12) {
		return math.Inf(1)
	}
	a := sxy / sxx
	if !(a > slopeEpsilon) {
		return math.Inf(1)
	}
	b := my - a*mk
	var ssr float64
	for _, o := range obs {
		r := o.ITLSec - a*o.K - b
		ssr += r * r
	}
	eff := distinctSpans(obs)
	if eff < 3 {
		return math.Inf(1)
	}
	se := math.Sqrt(ssr / float64(n-2) / sxx * float64(n) / float64(eff))
	rel := se / a
	if math.IsNaN(rel) {
		return math.Inf(1)
	}
	return rel
}

// distinctSpans is how many distinct (replica, DefaultReadingSpan) pairs
// obs covers.
func distinctSpans(obs []Observation) int {
	type span struct {
		pod string
		at  int64
	}
	seen := make(map[span]struct{}, len(obs))
	for _, o := range obs {
		seen[span{o.pod, o.Timestamp.UnixNano() / int64(DefaultReadingSpan)}] = struct{}{}
	}
	return len(seen)
}
