package itl

import "time"

// Evidence is one key's ITL evidence: what was read, with what is needed to
// judge it later, and never a figure fitted from it. Its owner reads its
// estimates from it: the tracker its floor B under
// Admission.BaselineFromFloor, the capacity planner its floor below the band
// and the floor kept by sequences (whatif.BelowBand). Both append and cap it
// the same way, and the tracker also ages it out (PruneBelowBand), so the two
// read the same readings (proposal
// docs/proposals/shared-evidence-per-consumer-estimates.md, step 0).
//
// It holds the readings below the band: the latest BelowBandWindow of them,
// each with the sequences its replica ran (0 where that was not read; the
// tracker does not read it yet). Nothing persists it.
//
// The zero value is empty and ready to use. Not safe for concurrent use: the
// owner serialises access.
//
// below and belowSequences have equal length: set them only through
// KeepBelowBand and PruneBelowBand.
type Evidence struct {
	// below is the readings below the band, oldest first.
	below []Observation
	// belowSequences is the sequences each of below's readings ran on its
	// replica, index for index (issue llm-d-incubation/llm-d-scaling-manager#286).
	belowSequences []float64
}

// KeepBelowBand appends o, a reading below the band, with the sequences its
// replica ran, and holds the latest BelowBandWindow readings.
func (e *Evidence) KeepBelowBand(o Observation, sequences float64) {
	e.below = append(e.below, o)
	e.belowSequences = append(e.belowSequences, sequences)
	if n := len(e.below); n > BelowBandWindow {
		e.below, e.belowSequences = e.below[n-BelowBandWindow:], e.belowSequences[n-BelowBandWindow:]
	}
}

// PruneBelowBand drops the readings below the band older than
// DefaultObservationMaxAge at now. That is the main window's horizon, the
// readings the pinned fit takes: the floor and the fit's mean set one line,
// so both are read over the same stretch. The hour BelowBandWindow holds at
// one replica would let a floor outlive every reading it is paired with.
// The order of the rest is kept.
func (e *Evidence) PruneBelowBand(now time.Time) {
	j := 0
	for i, o := range e.below {
		if now.Sub(o.Timestamp) > DefaultObservationMaxAge {
			continue
		}
		e.below[j], e.belowSequences[j] = o, e.belowSequences[i]
		j++
	}
	clear(e.below[j:])
	e.below, e.belowSequences = e.below[:j], e.belowSequences[:j]
}

// BelowBandPoint is the floor of the readings under lo, the band's bottom
// now, and the fill it was read at (belowBandPoint, as the package function
// BelowBandPoint reads it at no bottom). ok is false with fewer than
// BelowBandMinReadings of them, or on a nil Evidence.
func (e *Evidence) BelowBandPoint(lo float64) (Observation, bool) {
	if e == nil {
		return Observation{}, false
	}
	return belowBandPoint(e.below, lo)
}

// BelowBandByCount is the fewest sequences a replica ran in the readings
// below the band, and the floor kept by those sequences, as the package
// function BelowBandByCount reads them. Both are zero on a nil Evidence.
func (e *Evidence) BelowBandByCount() (least float64, byCount Model) {
	if e == nil {
		return 0, Model{}
	}
	return BelowBandByCount(e.below, e.belowSequences)
}

// BelowBandSequences is BelowBandByCount with the most sequences a replica
// ran in the readings below the band, as the package function
// BelowBandSequences reads them. All three are zero on a nil Evidence.
func (e *Evidence) BelowBandSequences() (least, most float64, byCount Model) {
	if e == nil {
		return 0, 0, Model{}
	}
	return BelowBandSequences(e.below, e.belowSequences)
}

// BelowBand is a copy of the readings below the band, oldest first, and of
// the sequences each ran, index for index; both nil on a nil Evidence. It is
// for tests and diagnostics outside the package: the estimates are read by
// BelowBandPoint and BelowBandByCount. The planner's tests in learnreplay
// read both through it.
func (e *Evidence) BelowBand() (readings []Observation, sequences []float64) {
	if e == nil {
		return nil, nil
	}
	return append([]Observation(nil), e.below...), append([]float64(nil), e.belowSequences...)
}
