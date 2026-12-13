package whatif

import "fmt"

// The prefill analogue of TargetNearFloor (near_floor.go).
//
// A TTFT target over the TTFT at no load, the floor, by less than the floor
// itself is uncertain is met at no rate the planner can stand on: the rate
// that meets it is the room left between the floor and the target, and
// that room is inside the floor's own error. On a 2,844-token computed
// prompt the p95 floor read 0.494 s against a 0.5 s target, the rate that
// met it barely grew with pods (0.689 r/s at 32 prefill), and the sizer
// said "raise maxReplicas". No replica count lowers a floor.
//
// The floor's error is its span over the corners of V_P and f
// (SensitivityFleets), the span every TTFT figure is shown with: a target
// under the top of that span is one some corner's floor already reaches.

// TTFTFloorBand is the TTFT at no load of fl at target t's percentile, the
// floor, and its span over the corners of V_P and f (SensitivityFleets):
// the floor's own band. ok is false where fl, or a corner, prices no floor.
func TTFTFloorBand(fl TTFTFleet, t TTFTTarget) (floor float64, band Interval, ok bool) {
	pl, u := fl.plan()
	if u != nil {
		return 0, Interval{}, false
	}
	zero := pl.price(0, t.Percentile, true, false)
	if zero.u != nil || !FinitePositive(zero.out.Floor) {
		return 0, Interval{}, false
	}
	floor = zero.out.Floor
	band = Interval{Lo: floor, Hi: floor}
	for _, c := range SensitivityFleets(fl) {
		cp, cu := c.plan()
		if cu != nil {
			return 0, Interval{}, false
		}
		cz := cp.price(0, t.Percentile, true, false)
		if cz.u != nil || !FinitePositive(cz.out.Floor) {
			return 0, Interval{}, false
		}
		band.Lo, band.Hi = min(band.Lo, cz.out.Floor), max(band.Hi, cz.out.Floor)
	}
	return floor, band, true
}

// AchievableTTFTTarget is the least TTFT target stated as clear of a floor
// with band: the band's top plus its upper half again (band.Hi - floor),
// so that at the worst corner of V_P and f the room left over the floor is
// as wide as the floor's own error above it. A floor with no band above it
// is its own achievable target.
func AchievableTTFTTarget(floor float64, band Interval) float64 {
	return band.Hi + max(band.Hi-floor, 0)
}

// RateForTargetTTFT is RateForTTFT asked to meet a TTFT target, as the
// planner sizes and the controller recommends: a target over the floor of
// fl, but under the top of the floor's own band (TTFTFloorBand), is
// refused TargetNearFloor, with the flags the floor rests on. It is at the
// prefill TTFT floor for this prompt, and the rate that meets it is inside
// the floor's error. RateForTTFT itself still prices such a target: the
// model's figure, for the questions that read the model.
func RateForTargetTTFT(fl TTFTFleet, t TTFTTarget) Result {
	u := ttftNearFloor(fl, t)
	if u == nil {
		return RateForTTFT(fl, t)
	}
	if pl, pu := fl.plan(); pu == nil {
		if zero := pl.price(0, t.Percentile, true, false); zero.u == nil {
			u.Flags = pl.belowFloor(fl, t, u.Detail, zero.out.Flags).Flags
		}
	}
	u.AtAchievable = rateAtAchievable(fl, TTFTTarget{Seconds: u.Achievable, Percentile: t.Percentile})
	return *u
}

// rateAtAchievable is the rate that meets t, the achievable target, on fl,
// with its span over the corners of V_P and f as its Band (the corner
// refused leaves its side at the rate); nil where t is refused on fl.
func rateAtAchievable(fl TTFTFleet, t TTFTTarget) *Answer {
	a, ok := RateForTTFT(fl, t).(Answer)
	if !ok || !FinitePositive(a.Value) {
		return nil
	}
	band := Interval{Lo: a.Value, Hi: a.Value}
	for _, c := range SensitivityFleets(fl) {
		if ca, ok := RateForTTFT(c, t).(Answer); ok && FinitePositive(ca.Value) {
			band.Lo, band.Hi = min(band.Lo, ca.Value), max(band.Hi, ca.Value)
		} else {
			band.Lo = 0
		}
	}
	a.Band = &band
	return &a
}

// ttftNearFloor is the refusal of a target t over the floor of fl, but
// under the top of the floor's band (TTFTFloorBand): TargetNearFloor, with
// the floor's band as its Band and the achievable target in its detail.
// nil where t clears the band, or no band is priced.
func ttftNearFloor(fl TTFTFleet, t TTFTTarget) *Unanswerable {
	floor, band, ok := TTFTFloorBand(fl, t)
	if !ok || !(t.Seconds > floor) || !(t.Seconds < band.Hi) {
		return nil
	}
	u := refuse(TargetNearFloor, fmt.Sprintf("TTFT target %.4g s is at the prefill TTFT floor for this prompt: the floor is %.4g s, "+
		"%.4g to %.4g s over V_P and f each %.0f%% either way, so no replica count is shown to meet it; %.4g s is the least target clear of that band",
		t.Seconds, floor, band.Lo, band.Hi, 100*SensitivityShare, AchievableTTFTTarget(floor, band)))
	u.Band, u.Achievable = &Interval{Lo: band.Lo, Hi: band.Hi}, AchievableTTFTTarget(floor, band)
	return &u
}
