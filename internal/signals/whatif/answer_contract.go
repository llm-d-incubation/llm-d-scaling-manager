package whatif

import (
	"math"
	"slices"
)

// The answer contract (docs/plans/engine/model-port-1208.md, component 3):
// every replica question returns a count of at least 1 and exactly one of
// four flags. No refusals. When no count up to the search bound meets the
// SLO, the answer is infeasible, its count n_sat, the least count within
// ContractFloorTolerance of the floor latency L_floor: where adding pods
// stops paying. Past the ladder the search keeps going to the bound
// (C28), so a refusal for want of a large enough count does not exist.
//
// The contract flags sit above the model's own flags: ContractTriggers maps
// those onto extrapolated and prior-only, and the reported flag is the
// highest that fired, by infeasible > prior-only > extrapolated > ok.

// ContractFlag is the answer contract's flag.
type ContractFlag string

// The contract flags, lowest precedence first.
const (
	// ContractOK is an answer read inside what the model was fitted on.
	ContractOK ContractFlag = "ok"
	// ContractExtrapolated is an answer read outside it: load, fleet, shape
	// or a past-the-ladder path.
	ContractExtrapolated ContractFlag = "extrapolated"
	// ContractPriorOnly is an answer resting on a parameter the data did not
	// identify.
	ContractPriorOnly ContractFlag = "prior-only"
	// ContractInfeasible is a question no count meets: the count is n_sat.
	ContractInfeasible ContractFlag = "infeasible"
)

// ContractSearchMax is the largest count the contract searches.
const ContractSearchMax = 64

// ContractFloorTolerance is eps: n_sat is the least count whose latency is
// within (1 + eps) of L_floor.
const ContractFloorTolerance = 0.02

// ContractAnswer is a count, its reported flag and every trigger that fired.
type ContractAnswer struct {
	// N is the count, at least 1.
	N int
	// Flag is the reported flag (contractRank precedence).
	Flag ContractFlag
	// Triggers is every flag that fired, sorted, ok excluded.
	Triggers []ContractFlag
	// NSat and LFloor are set with ContractInfeasible: the
	// latency-saturation count (also N) and the floor latency, in the
	// metric's unit.
	NSat   int
	LFloor float64
}

func contractRank(f ContractFlag) int {
	switch f {
	case ContractInfeasible:
		return 3
	case ContractPriorOnly:
		return 2
	case ContractExtrapolated:
		return 1
	default:
		return 0
	}
}

// Contract answers a count question: the least n in [1, maxCount] whose
// latency(n) meets slo; where none does, infeasible with n_sat and L_floor
// (the least finite latency searched; +Inf and n = maxCount where none is
// finite). maxCount below 1 reads ContractSearchMax. triggers are the model's
// own contract triggers (ContractTriggers) for the answer.
func Contract(latency func(n int) float64, slo float64, maxCount int, triggers ...ContractFlag) ContractAnswer {
	if maxCount < 1 {
		maxCount = ContractSearchMax
	}
	ls := make([]float64, maxCount+1)
	for n := 1; n <= maxCount; n++ {
		ls[n] = latency(n)
		if !math.IsNaN(ls[n]) && ls[n] <= slo {
			return newContractAnswer(n, triggers, 0, 0)
		}
	}
	floor := math.Inf(1)
	for n := 1; n <= maxCount; n++ {
		if Finite(ls[n]) {
			floor = min(floor, ls[n])
		}
	}
	nSat := maxCount
	if Finite(floor) {
		for n := 1; n <= maxCount; n++ {
			if Finite(ls[n]) && ls[n] <= floor*(1+ContractFloorTolerance) {
				nSat = n
				break
			}
		}
	}
	return newContractAnswer(nSat, append(slices.Clone(triggers), ContractInfeasible), nSat, floor)
}

func newContractAnswer(n int, triggers []ContractFlag, nSat int, floor float64) ContractAnswer {
	a := ContractAnswer{N: n, Flag: ContractOK, NSat: nSat, LFloor: floor}
	for _, t := range triggers {
		if t == ContractOK || slices.Contains(a.Triggers, t) {
			continue
		}
		a.Triggers = append(a.Triggers, t)
		if contractRank(t) > contractRank(a.Flag) {
			a.Flag = t
		}
	}
	slices.Sort(a.Triggers)
	return a
}

// ContractTriggers maps an answer's model flags onto the contract's: a read
// outside the fitted band, a fill past the line, a stood-in refusal or a
// search that ran out is extrapolated; a borrowed, assumed or class-prior
// input is prior-only. Other flags trigger nothing.
func ContractTriggers(flags []Flag) []ContractFlag {
	var out []ContractFlag
	add := func(f ContractFlag) {
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	for _, f := range flags {
		// A figure standing in for a Saturated refusal is past what the
		// replicas carry (PastKneeFlags): no count at that rate meets it.
		if f == RefusedReason(Saturated) {
			add(ContractInfeasible)
			continue
		}
		switch f {
		case ExtrapolatedFill, ExtrapolatedBelowFloor, PastMeasuredSequences, BelowFittedBand, AnsweredRefusal, AtLeastFromKnee, SLOUnmetAtMax:
			add(ContractExtrapolated)
		case DecodeClassPrior, DecodeFallbackLine, BorrowedLine, AssumedShape, AssumedTPOTRatio, NothingKnown:
			add(ContractPriorOnly)
		}
	}
	slices.Sort(out)
	return out
}
