package saturation

import (
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// SwitchITLBaselineFromFloor is the replay switch for the ITL line's
// intercept while the key has no learned B (issue
// llm-d-incubation/llm-d-scaling-manager#169, item 1). A key learns B only
// from a full fit, and many never make one: on the e1 and staircase
// recordings nearly every published line sits on the 6 ms default
// (itl.DefaultBaselineSec). Through readings at a fill k, a fit through a B
// under the true one prices ITL high past them, so the derived mu is low and
// the fleet over-provisioned.
//
// On, such a key is pinned through the floor read below the band instead
// (itl.Admission.BaselineFromFloor): the 10th percentile of the steady mean
// ITLs its replicas read at a fill under the band's bottom, the readings the
// fit drops as idle, once there are itl.BelowBandMinReadings of them
// (itl.BelowBandFloor, the floor the capacity planner reads too,
// whatif.BelowBand.LeastITL). The floor is read at its own fill: B is the
// intercept of the line through it and the mean of the pinned fit's
// readings, which on a true line is its B. Pinned at the floor's ITL as if
// read at no fill, B would be high by A times that fill, and the line would
// price under the truth past its readings. The one-sided rule
// (SwitchITLOneSidedAtCap) is set against the pinned fit as against the
// default. A learned B ends it. Off, as before, the default. On from the
// constructor since a GPU check on a Qwen3-32B P/D fleet on H200, where the
// B it pinned sat 4-6 % under the measured low-load TPOT floor; a replay
// turns it off. The floor is read each cycle from readings at most
// itl.DefaultObservationMaxAge old: a fleet held in the band past that, none
// of its replicas below it, reads no floor, and is back on the default B
// unless SwitchITLFloorBaselineHeld holds the last one.
const SwitchITLBaselineFromFloor = "saturation-itl-baseline-from-floor"

// SwitchITLFloorBaselineHeld is the replay switch for a floor-pinned B on the
// cycles that read no floor (issue llm-d-incubation/llm-d-scaling-manager#333).
// With SwitchITLBaselineFromFloor on, a fleet held inside the band longer
// than itl.DefaultObservationMaxAge, none of its replicas below it, has no
// floor left to read: off, its line goes back to the 6 ms default B and its
// slope steps up, about 40 % in a unit probe, with no change in load. On, the
// pinned fit keeps the B the key last read from its floor
// (itl.Admission.HoldsFloorBaseline): kept on the key's held slope, exported
// with it (SlopeSnapshot.FloorB, FloorBAt) and restored with it, and swept
// with the key, as a learned B is. A newer floor or a full fit replaces it; a
// pinned reading under it, or a slope fitted under other engine arguments,
// ends it. Nothing without SwitchITLBaselineFromFloor. On from the
// constructor; a replay turns it off.
const SwitchITLFloorBaselineHeld = "saturation-itl-floor-baseline-held"

// SwitchITLFloorCapsLearnedB is the replay switch for the floor below the band
// read as the bound on B it is (itl.Admission.FloorCapsLearnedB). On a fleet
// whose engines step together (data-parallel ranks of one expert-parallel
// engine), a full fit is a cross-section of one cycle's engines: their ITLs
// are the group's step and barely follow each engine's own fill, so the fit's
// slope is flat and its B high. On three P/D recordings its B read
// 13.5-16.1 ms a token where the fleet's own line over time crossed the axis
// at 9.3-10.1 ms, and the floor below the band, 11.4-13.8 ms, sat under every
// learned B. On, a learned B above the floor read this cycle is dropped, a
// full fit above it is not taken, and the line is pinned through the floor
// intercept (SwitchITLBaselineFromFloor's rule). Nothing without that switch.
// A model change, off from the constructor and off in the capacity planner
// (learnreplay.PlannerSwitches does not list it). Scored once with the floor
// B and the held floor B on in the planner, on recorded folds under a
// pre-registration: it priced every fold of a recording that had none and cut
// the cross-recording over-read from 1.20x to 1.08x, but it newly refused four
// folds of another recording and one cross-recording fold, where the dropped B left the
// floor intercept unread and the line went back to the default B. It failed
// its rule, so it stays off on both sides.
const SwitchITLFloorCapsLearnedB = "saturation-itl-floor-caps-learned-b"

// SwitchITLFloorInterceptIdentified is the replay switch for when the floor
// intercept of SwitchITLBaselineFromFloor is taken
// (itl.Admission.FloorInterceptIdentified).
//
// Off, as before, the intercept is taken only where the pinned readings'
// mean fill is at least twice the floor's. On a fleet whose replicas sit just
// above the band's bottom that ratio is about 1.4: on a client day the floor
// (14.1-15.3 ms at a fill of 0.12-0.15) was refused for 79 minutes, the line
// stayed on the 6 ms default B, and the planner fill did not price decode
// until a floor happened to read at half the mean fill. Later refusals of the
// same kind sent 10 % of the day's cycles back to k2.
//
// On, the intercept is taken where the line's rise from the floor to the
// readings' mean is at least two standard errors, read from the readings'
// own scatter and the floor's own rank spread: a narrow fill spread is
// accepted on quiet readings, refused on noisy ones. Nothing without
// SwitchITLBaselineFromFloor, so nothing in the capacity planner, which runs
// that switch off. A model change: off from the constructor, until it passes
// a scored check.
const SwitchITLFloorInterceptIdentified = "itl-floor-intercept-identified"

// floorInterceptIdentifiedOn reports SwitchITLFloorInterceptIdentified.
func (a *SaturationAnalyzer) floorInterceptIdentifiedOn() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.itlFloorIdentified
}

// baselineFromFloorOn reports SwitchITLBaselineFromFloor.
func (a *SaturationAnalyzer) baselineFromFloorOn() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.itlBaselineFromFloor
}

// floorBaselineHeldOn reports SwitchITLFloorBaselineHeld.
func (a *SaturationAnalyzer) floorBaselineHeldOn() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.itlFloorBaselineHeld
}

// floorCapsLearnedBOn reports SwitchITLFloorCapsLearnedB.
func (a *SaturationAnalyzer) floorCapsLearnedBOn() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.itlFloorCapsLearnedB
}

// floorBAge is how long before now a floor-pinned B was read from its floor
// (itl.Reading.FloorBAt), for the itl-fit line; -1s when that is unknown.
func floorBAge(at, now time.Time) time.Duration {
	if at.IsZero() {
		return -time.Second
	}
	return now.Sub(at)
}

// floorOnShapeChange drops a decode variant's floor below the band while the
// model's request shape changes (shapeChangedWithin), with
// SwitchITLBaselineFromFloor on. A decode window is kept through a shape
// change (noteITL), but a floor read at the old shape lies on the old shape's
// line, and paired with readings at the new one it sets a B under the truth:
// 19 % under at k 0.8 in the round-2 review's repro. Dropped each cycle of
// the change, the floor is read again from the new shape's readings after it.
// The model's shape tracker is the decode path's own signal; an aggregated
// variant clears its window, and the floor with it, on its own shape move
// (noteAggregatedShape).
func (a *SaturationAnalyzer) floorOnShapeChange(key, role string, adm itl.Admission, shapeChanging bool) {
	if adm.BaselineFromFloor && shapeChanging && domain.CanonicalRole(role) == domain.RoleDecode {
		a.itlTracker.ForgetFloor(key)
	}
}
