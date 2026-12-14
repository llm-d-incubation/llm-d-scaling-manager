package whatif

import (
	"fmt"
	"math"
)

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
	// Band is the factor a figure may be read past Most: the class's edge
	// band (MeasuredSequencesBand), the narrowest of the variant's class
	// prior's rate band, its class's fallback band and the band of the line
	// it is priced on, since Most is the fleet's and not the line's, and no
	// calibrated line is read further past it than its own band. Under 1, or
	// not finite, reads as 1.
	Band float64
}

// Ceiling is the most sequences a replica is priced at: Most times Band,
// held to whole sequences where that whole count is past Most, and Most
// times Band itself otherwise; at least one. 0 where Most is not a
// positive finite count, and nothing is held.
//
// Most is not a count a replica held. It is the busiest cycle's mean per
// replica of a Little's-law estimate (itl.RowSequences: tokens a second
// times the mean ITL), so a Most of 2.5 says replicas ran 3 sequences some
// of the time, by that estimate, not that one ran 3 throughout. Rounded
// down, Most times a narrow band falls under Most itself: at 2.5 a replica
// and the moe-ep band of 1.152, floor(2.88) = 2, a load the fleet carried
// on average refused past the edge, and more replicas sized than that
// cycle needed. Rounded up instead, ceil(Most) reads a small Most far past
// the band: at 1.05, 2 sequences, 1.9 times what ran where the band allows
// 1.152, with no figure flagged PastMeasuredSequences. So the edge is the
// whole count where the band reaches one past Most (10 at 8.807), and Most
// times Band, unrounded, where it does not (2.88 and 1.21 here, and 8.8 at
// a Most of 8 and a band of 1.1, which rounded down would stop at what ran
// and never rise): never under what ran, never past the band. One sequence
// is the least a replica that runs at all runs, and the floor below the
// band is read there, so the edge is never under one.
func (m MeasuredSequences) Ceiling() float64 {
	if !FinitePositive(m.Most) {
		return 0
	}
	band := m.Band
	if !Finite(band) || !(band > 1) {
		band = 1
	}
	edge := m.Most * band
	if whole := math.Floor(edge); whole > m.Most {
		return whole
	}
	return max(edge, 1)
}

// MeasuredSequencesOn is the ceiling a decode carries (Decode.Measured)
// where its line was not fitted on its own readings: most, the most
// sequences its replicas ran (itl.BelowBandKeeper.MostSequences), and band,
// MeasuredSequencesBand. A nil band is a line of the variant's own, and
// carries none. The planner (its decode variants) and the controller (a mu
// priced on the class prior, MuAtMeasuredSequences) both read the ceiling
// here, so the two hold the same line at the same edge.
func MeasuredSequencesOn(most float64, band *FallbackBand) MeasuredSequences {
	if band == nil {
		return MeasuredSequences{}
	}
	return MeasuredSequences{Most: most, Band: band.Factor}
}

// MeasuredSequencesBand is the band the measured-sequences ceiling is read
// past the data by (MeasuredSequences.Band) for a decode of MoE class moe
// (MoEClassName) priced on a line not fitted on its own readings: the
// narrowest of its class prior's rate band (DecodeClassPriorFor), its
// class's fallback band (DecodeFallbackBandFor) and line, the band of the
// line it is priced on (nil for none).
//
// The ceiling is an edge of the data: the most sequences the fleet's
// replicas ran, read off the fleet's own cycles. So it does not move with
// the line that prices up to it, in the planner or the controller. A window
// that switches between the fallback line and the prior, or a controller on
// the prior beside a planner on the fallback line, reads the same edge, and
// no calibrated line is read further past it than its own band allows. On
// moe-ep that is the prior's 1.152 (the fallback line's is 1.39); on a class
// with no row of its own, the pooled fallback band, 1.418 (the pooled
// prior's is 1.91: at 8 sequences measured, 11 a replica, not 15).
//
// A band that is not a finite factor above 1 (NaN, zero, 0.9 from a bad or
// overridden table) is not a calibration, and is read as missing: it would
// otherwise win as the narrowest and collapse the edge to the data without
// saying so. With none left the band is 1, and the edge is at the data
// itself: Ceiling is Most, at least one sequence (EdgeBandUncalibrated).
func MeasuredSequencesBand(moe string, line *FallbackBand) *FallbackBand {
	var b *FallbackBand
	pick := func(c FallbackBand) {
		if Finite(c.Factor) && c.Factor > 1 && (b == nil || c.Factor < b.Factor) {
			b = &c
		}
	}
	pick(DecodeFallbackBandFor(moe))
	if p, ok := DecodeClassPriorFor(moe); ok {
		pick(p.Rate)
	}
	if line != nil {
		pick(*line)
	}
	if b == nil {
		return &FallbackBand{Factor: 1}
	}
	return b
}

// EdgeBandUncalibrated is whether b, a MeasuredSequencesBand, found no
// calibrated band at all: every one missing, so the edge stands at the
// most sequences measured. A fleet held there never runs more, the most
// measured never rises, and the edge never moves; only a bad or
// overridden table gets here, and the planner and the controller each say
// so rather than hold the fleet silently.
func EdgeBandUncalibrated(b *FallbackBand) bool {
	return b != nil && !(b.Factor > 1)
}

// MuAtMeasuredSequences is mu held to d's measured ceiling: where the
// ceiling's rate (ceilingKnee, on d priced as the one replica mu is) is
// under mu's rate, the replica is priced there, at the ceiling's sequences,
// and AtMeasuredSequences says so. mu is returned as it is where it is not
// a price, or d carries no ceiling under its knee.
//
// mu is priced at a fill (DeriveMuAtCap), held to the batch cap; on a line
// not fitted on the variant's own readings that fill may put many more
// sequences on a replica than any replica ran, where the line's slope says
// nothing (MeasuredSequences). The planner holds its figures on the same
// line to the ceiling's rate (RateForTPOT, SLOAtReplicas), and so does the
// controller's mu here.
func MuAtMeasuredSequences(mu DerivedMu, d Decode) DerivedMu {
	if !mu.OK {
		return mu
	}
	d.Replicas = 1
	rate, _, ok := d.ceilingKnee()
	if !ok || !(rate < mu.Rate) {
		return mu
	}
	mu.Rate, mu.Seqs, mu.TokenSec, mu.AtMeasuredSequences = rate, d.Measured.Ceiling(), rate*d.OutputTokens, true
	return mu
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

// ceilingKnee is the fleet's rate where each replica runs the measured
// ceiling's sequences (MeasuredSequences.Ceiling), and the fill a replica
// runs there: the knee d's slots would have with the ceiling among them.
// ok is false with no ceiling, or where the ceiling is not under the
// knee, so it holds nothing.
//
// It is an edge of the data, not a saturation knee: a rate under it is
// priced on the line, one past it is not, and nothing queues there. So the
// operating-point headroom is not applied to it. The cap is the lower of
// headroom times the knee and this rate; scaled by the headroom it would
// keep the plan below the busiest cycle measured (0.85 x 1.152 < 1), a fleet
// that follows the plan would never run more, and the ceiling would never
// rise.
func (d Decode) ceilingKnee() (rate, fill float64, ok bool) {
	if !(d.Measured.Ceiling() > 0) {
		return 0, 0, false
	}
	c := d
	c.ceilingSlots = true
	k, by := c.kneeBound()
	if len(by) == 0 || by[0] != BoundMeasuredSequences || !(k > 0) || !Finite(k) {
		return 0, 0, false
	}
	return k, c.saturationFill(), true
}

// pastCeiling is the refusal of a rate past the measured ceiling's
// (ceilingKnee), as a rate past the knee is refused: Saturated.
func pastCeiling(rate, ceiling float64) Unanswerable {
	return refuse(Saturated, fmt.Sprintf("rate %.4g r/s is past %.4g r/s, where each replica runs the most sequences measured times the class's edge band; no figure past it is read off the line",
		rate, ceiling))
}

// pastMeasured is the refusal of a rate past the measured ceiling that the
// line still carries, under the knee (SLOAtReplicas): refused Saturated, so
// no count is sized there, but flagged PastMeasuredSequences and worded as
// the edge of the data it is, not as saturation.
func pastMeasured(rate, ceiling float64) Unanswerable {
	u := refuse(Saturated, fmt.Sprintf("rate %.4g r/s: past %.4g r/s each replica runs more than the most sequences "+
		"measured times the class's edge band, and the figures there are the line's own, read past its data", rate, ceiling))
	u.Flags = []Flag{PastMeasuredSequences}
	return u
}
