package whatif

import (
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// The two-regime decode step (C38) and its pooling (C38, C39); see
// itl.SingleStepFraction for the law and docs/plans/engine/model-port-1208.md
// §7 for the reference.

// singleStepCut is what a replica of d at fill k saves of its line's
// intercept: B eps pi1(n), n the sequences each of its stepping engines
// runs at k (stepSequences).
func (d Decode) singleStepCut(k float64) float64 {
	return d.Line.B * d.SingleStepShare * itl.SingleStepFraction(d.stepSequences(k))
}

// stepSequences is the sequences one stepping engine of a replica of d runs
// at fill k: the replica's (CappedSequences, at its cap, as the batch term
// counts them) over StepEngines. eps is learned on engine rows, each at
// its own engine's sequences; pi1 read at the whole replica's would read a
// four-engine group at four times the batch each engine steps, and price
// almost none of the single-sequence saving the engines measured.
func (d Decode) stepSequences(k float64) float64 {
	return CappedSequences(k, d.CapacityTokens, d.KVPerRequest, float64(d.ReplicaCap)) / float64(max(d.StepEngines, 1))
}

// stepShareIterations bounds fillAtStepShare's fixed point; stepShareTol is
// the change in the intercept's factor it stops at. Both are the C38
// reference's (dmean _c38_install._fixed).
const (
	stepShareIterations = 40
	stepShareTol        = 1e-10
)

// fillAtStepShare is fillAtReplicaRate with a single-sequence share: the
// intercept a replica pays depends on the sequences it runs, which depend
// on the fill the rate sets. So the closed form is solved at the intercept
// B f, starting at f = 1, and f set to 1 - eps pi1(n) at the fill it gives,
// until f moves by under stepShareTol: the reference's fixed point. At the
// answer the line read at k (itlAt) is the step the residence was priced
// at, to that tolerance.
func (d Decode) fillAtStepShare(lam float64) (k float64, ok bool) {
	fixed := d
	fixed.SingleStepShare = 0
	f := 1.0
	for range stepShareIterations {
		fixed.Line.B = d.Line.B * f
		if k, ok = fixed.fillAtReplicaRate(lam); !ok {
			return 0, false
		}
		next := 1 - d.SingleStepShare*itl.SingleStepFraction(d.stepSequences(k))
		if math.Abs(next-f) < stepShareTol {
			break
		}
		f = next
	}
	return k, true
}

// HardwareKey is what a decode prior is pooled within (C39): the
// accelerator, the GPUs a replica runs and the model. The C38/C39 reference
// keys by the accelerator's bandwidth and peak FLOPs; the name stands for
// both here, so two names of one part pool apart.
type HardwareKey struct {
	Accelerator string
	GPUs        int
	Model       string
}

// PriorWindow is one fitted decode window another run left (the learned
// state a seed carries): its hardware, its run, its line's slope over
// intercept per unit of fill (DecodePrior.Ratio's measure), and its own
// single-sequence share where it identified one
// (itl.SequenceReadings.SingleStepShare).
type PriorWindow struct {
	Key HardwareKey
	Run string
	// Ratio is the window's slope over intercept; 0 where it fitted no line.
	Ratio float64
	// StepShare is eps of the window, read where StepShareIdentified.
	StepShare           float64
	StepShareIdentified bool
}

// PooledStepShare is eps for a window of hardware key from run (C38): the
// median over windows with the same key, from other runs, that identified
// one; 0, the line as it stands, with fewer than two. n is how many were
// pooled.
func PooledStepShare(windows []PriorWindow, key HardwareKey, run string) (eps float64, n int) {
	var vs []float64
	for _, w := range windows {
		if w.StepShareIdentified && w.Key == key && w.Run != run && Finite(w.StepShare) {
			vs = append(vs, w.StepShare)
		}
	}
	if len(vs) < 2 {
		return 0, len(vs)
	}
	return medianOf(vs), len(vs)
}

// PooledDecodePrior is the class prior p with its Ratio pooled within
// hardware (C39): the median over other runs' windows with the same key,
// where there are two or more; else the median over every other run's
// window, the all-hardware pool, where there are two or more; else p's own,
// the class table's. sameKey says the first held.
func PooledDecodePrior(p DecodePrior, windows []PriorWindow, key HardwareKey, run string) (pooled DecodePrior, sameKey bool) {
	var same, all []float64
	for _, w := range windows {
		if w.Run == run || !(w.Ratio > 0) || !Finite(w.Ratio) {
			continue
		}
		all = append(all, w.Ratio)
		if w.Key == key {
			same = append(same, w.Ratio)
		}
	}
	switch {
	case len(same) >= 2:
		p.Ratio = medianOf(same)
		return p, true
	case len(all) >= 2:
		p.Ratio = medianOf(all)
	}
	return p, false
}
