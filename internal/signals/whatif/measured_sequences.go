package whatif

import "math"

// MeasuredSequences is the most sequences a decode replica of the variant
// was measured to run, and how far past that a line not fitted on the
// variant's own readings may be read (Decode.Measured).
//
// A line by KV fill prices the sequences a replica runs only through the KV
// they hold. Where that line is the class prior or the fallback line, and
// the requests hold little KV each (a latent-attention engine, short
// prompts), many more sequences fit at a fill the line reads as near empty:
// on a GLM-5.3 P/D decode at 15.7 r/s the planner priced one replica at 25
// sequences, three times the most any replica ran, at a TPOT 6% over the
// one ten replicas measured, where the router's own TPOT rose 0.26 ms a
// sequence. The ceiling keeps the figure where it was measured: a replica
// priced past it is not one the line says anything about.
type MeasuredSequences struct {
	// Most is the most sequences the variant's replicas ran on average in
	// any one cycle read (itl.BelowBandKeeper.MostSequences): the fleet's
	// mean per replica, the unit Decode prices a replica in
	// (CappedSequences). 0 where none was read.
	Most float64
	// Band is the factor a figure may be read past Most: the calibrated band
	// of the class prior or the fallback line it is priced on
	// (FallbackBand.Factor). Under 1, or not finite, reads as 1.
	Band float64
}

// Ceiling is the most sequences a replica is priced at, Most times Band,
// held to whole sequences and to at least one; 0 where Most is not a
// positive finite count, and nothing is held.
func (m MeasuredSequences) Ceiling() float64 {
	if !FinitePositive(m.Most) {
		return 0
	}
	band := m.Band
	if !Finite(band) || !(band > 1) {
		band = 1
	}
	return max(math.Floor(m.Most*band), 1)
}

// measuredSlots is the sequences the measured ceiling allows a replica
// (MeasuredSequences.Ceiling), as a lower bound on the knee
// (BoundMeasuredSequences): the knee is at least the rate the line carries
// there, and no figure past it is read off the line. Not seen with no
// ceiling.
func (d Decode) measuredSlots() Limit {
	c := d.Measured.Ceiling()
	if !(c > 0) {
		return NotSeen(BoundMeasuredSequences)
	}
	return Limit{By: BoundMeasuredSequences, Value: c, Source: LimitLowerBound}
}
