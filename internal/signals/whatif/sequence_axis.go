package whatif

import (
	"fmt"
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// The sequence axis (the expert review's item B3; issues
// llm-d-incubation/llm-d-scaling-manager#512 and #517).
//
// A decode step costs the weights once, every resident KV token, and work
// per sequence. The line by fill, ITL = A*k + B, folds the per-sequence work
// into the fill through n = k*C/KVreq, and needs the fill to span the band.
// Some engines never fill their cache that far: multi-head latent attention
// and hybrid models hold little or no KV a token, a batch cap may bind
// before the KV does (kCap = maxNumSeqs*KVreq/C under the band's bottom), and
// a small model on a large GPU leaves most of the cache empty. There n
// carries the load, and the line is fitted against it (itl.SequenceLine).
//
// The class is read from the engine and the readings, never from a model's
// name (SequenceAxisClassOf). Where the class says fill cannot carry the line
// and the line by sequences is identified, it is priced through the same
// Little's-law fixed point as a line by fill, at the KV a request holds as
// priced: n = k*C/KVreq exactly, so A = A_n*C/KVreq (LineFromSequences), and
// the TPOT, the knee and the fill at a rate all read one line. Where the
// variant also learned a line by fill, both axes varied: the collinearity
// check decides (ChooseSequenceAxis).

// TierBySequences is a line fitted against the running sequences
// (itl.SequenceLine) and read as a line by fill at the KV a request holds as
// priced (LineFromSequences). Its intercept is fitted, as an ols line's is.
// The controller never prices one.
const TierBySequences = "by-sequences"

// SequenceAxisClass is why a variant's fill cannot carry its line: "" where
// it can.
type SequenceAxisClass string

const (
	// AxisFill is a variant whose fill can carry the line.
	AxisFill SequenceAxisClass = ""
	// AxisLatentAttention is a model with multi-head latent attention, or
	// hybrid layers that hold no KV a token (capacity.EngineParams.AttentionKind).
	AxisLatentAttention SequenceAxisClass = "latent-or-hybrid-attention"
	// AxisBatchCap is an engine whose batch cap binds before the KV: kCap =
	// replicaCap*KVreq/C under the band's bottom (ReachableFill).
	AxisBatchCap SequenceAxisClass = "batch-cap-before-kv"
	// AxisFillUnreached is a variant no steady reading of which reached the
	// band's bottom.
	AxisFillUnreached SequenceAxisClass = "fill-under-band"
)

// SequenceAxisClassOf is the class of a decode variant: the attention its
// engine's model config reads, then the fill its batch cap allows (kCap, the
// replica's cap times the KV a request holds over its capacity), then the
// highest steady fill its readings read (maxFill, 0 with none read, which
// says nothing). bandLo is the band's bottom.
func SequenceAxisClassOf(attention capacity.AttentionKind, replicaCap int64, kvPerRequest, capacityTokens, maxFill, bandLo float64) SequenceAxisClass {
	switch {
	case attention == capacity.AttentionMLA || attention == capacity.AttentionHybrid:
		return AxisLatentAttention
	case replicaCap > 0 && Finite(kvPerRequest) && kvPerRequest > 0 && Finite(capacityTokens) && capacityTokens > 0 &&
		float64(replicaCap)*kvPerRequest/capacityTokens < bandLo:
		return AxisBatchCap
	case maxFill > 0 && maxFill < bandLo:
		return AxisFillUnreached
	}
	return AxisFill
}

// SequenceAxis is the choice of the axis a decode variant is priced on.
type SequenceAxis struct {
	// Class is why the fill cannot carry the line, AxisFill where it can.
	Class SequenceAxisClass
	// Use says price the line by sequences.
	Use bool
	// Why says why, in words, for the answer's notes.
	Why string
}

// ChooseSequenceAxis decides the axis of a variant of class, line by
// sequences seq, which also learned a line by fill where fillLine is true.
//
//   - A variant whose fill can carry the line keeps it.
//   - A line by sequences that is not identified prices nothing.
//   - With no line by fill, the line by sequences is priced.
//   - With both, both axes varied. Where fill and sequences are collinear
//     (seq.Collinear), no reading tells them apart, and the class decides:
//     the line by sequences. Where they are not, the readings decide: the
//     axis that alone explains more of the ITL's variance.
func ChooseSequenceAxis(class SequenceAxisClass, seq itl.SequenceLine, fillLine bool) SequenceAxis {
	out := SequenceAxis{Class: class}
	switch {
	case class == AxisFill:
		return out
	case !seq.Identified():
		out.Why = fmt.Sprintf("%s, and no line by running sequences: %s", class, seq.Why)
		return out
	case !fillLine:
		out.Use, out.Why = true, fmt.Sprintf("%s, and no line by fill", class)
	case seq.Collinear():
		out.Use, out.Why = true, fmt.Sprintf("%s; fill and sequences are collinear (VIF %s), so the class sets the axis", class, vifWords(seq.VIF))
	case seq.R2Sequences >= seq.R2Fill:
		out.Use, out.Why = true, fmt.Sprintf("%s; fill and sequences move apart (VIF %s) and sequences explain more of the ITL (R^2 %.2f against %.2f)",
			class, vifWords(seq.VIF), seq.R2Sequences, seq.R2Fill)
	default:
		out.Why = fmt.Sprintf("%s; fill and sequences move apart (VIF %s) and fill explains more of the ITL (R^2 %.2f against %.2f)",
			class, vifWords(seq.VIF), seq.R2Fill, seq.R2Sequences)
	}
	return out
}

// vifWords is a VIF as the notes print it.
func vifWords(v float64) string {
	if math.IsInf(v, 1) {
		return "infinite"
	}
	return fmt.Sprintf("%.3g", v)
}

// LineFromSequences is the line by sequences m read as a line by fill at
// capacity C and KV per request kvPerRequest: n = k*C/KVreq, so A = A_n*C/KVreq
// and B as fitted. The zero Model where an input is unusable.
func LineFromSequences(m itl.Model, capacityTokens, kvPerRequest float64) itl.Model {
	if !itl.ValidModel(m.A, m.B) || !Finite(capacityTokens) || !(capacityTokens > 0) || !Finite(kvPerRequest) || !(kvPerRequest > 0) {
		return itl.Model{}
	}
	return itl.Model{A: m.A * capacityTokens / kvPerRequest, B: m.B}
}
