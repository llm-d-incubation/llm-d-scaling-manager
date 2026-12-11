package whatif

// ServedRate is a decode rate a fleet of this variant was measured to serve
// stably (Decode.Served): Replicas pods carried Rate requests a second with
// every request served, no sequence preempted and the TPOT within its
// target. The zero value is none.
type ServedRate struct {
	Replicas int
	Rate     float64
}

// perReplica is the rate one replica served, 0 with none.
func (s ServedRate) perReplica() float64 {
	if s.Replicas <= 0 || !Finite(s.Rate) || !(s.Rate > 0) {
		return 0
	}
	return s.Rate / float64(s.Replicas)
}

// BoundServed is the knee held at the rate a fleet of the variant served
// stably (Decode.Served), over the knee its own line reads: the line said
// the replicas saturate under a rate they were measured to carry.
const BoundServed Bound = "served rate"

// DecodeServedFloor is a decode figure past the knee the line reads on its
// own, under the rate a fleet of the variant served stably (Decode.Served):
// the knee is held to the measurement, the admission chain completes
// requests at least as fast as that fleet did, and the fill is the one the
// replica's slots hold full (k_full), the highest the line reads. The TPOT
// is the line's at that fill: no step is read faster than the line prices
// it.
const DecodeServedFloor Flag = "DecodeServedFloor"

// servedMu is the floor the served rate puts under the chain's completion
// rate at state m on one replica: by Little's law a replica that carried
// lam requests a second with at most slots of them resident held each for
// at most slots/lam, so m requests complete at least m*lam/slots a second.
// 0 with no served rate.
func (d Decode) servedMu(m, slots float64) float64 {
	lam := d.Served.perReplica()
	if lam == 0 || !(slots > 0) {
		return 0
	}
	return m * lam / slots
}

// servedKnee is the knee the served rate holds the fleet to, Replicas times
// the rate one replica served; 0 with none.
func (d Decode) servedKnee() float64 {
	return float64(d.Replicas) * d.Served.perReplica()
}

// servedFill is the fill a replica runs at past the line's own knee, where
// the served rate still carries lam (servedFloor): k_full. False where no
// served rate carries lam.
func (d Decode) servedFill(lam float64) (float64, bool) {
	if p := d.Served.perReplica(); p > 0 && lam < p {
		return d.full().fill, true
	}
	return 0, false
}
