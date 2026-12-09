package main

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The sequence axis (saturation.SwitchITLSequenceAxis, listed off in
// learnreplay.PlannerSwitches): a decode variant whose class says its KV fill
// cannot carry the ITL line is priced from its line by running sequences
// (learnreplay.VariantState.SequenceLine) where that is the axis
// (whatif.ChooseSequenceAxis). The line ITL = A_n*n + B is read as a line by
// fill at the KV a request holds as priced, A = A_n*C/KVreq
// (whatif.LineFromSequences), so the knee, the fill at a rate and the TPOT go
// through the one fixed point; its intercept is fitted, so it is read below
// the band down to fill 0, where it reaches B. An aggregated variant so
// priced reads its line with the prefill share taken out, stretched at each
// rate's share (saturation.SwitchITLAggregatedPrefillShare, whatif.PrefillShare).
//
// A stated intercept (--assume-itl-b) keeps the line by fill: the operator
// asked for that line.

// itlSequenceAxis marks a decode figure priced from the line by running
// sequences.
const itlSequenceAxis whatif.Flag = "ITLSequenceAxis"

// itlPrefillShare marks a decode figure of an aggregated variant priced with
// its prefill share (whatif.PrefillShare).
const itlPrefillShare whatif.Flag = "ITLPrefillShare"

// stepShareLine is pv's line by fill priced at its single-sequence share:
// fitted again at the share (itl.StepMoments.LineAt) where it is the full
// fit its refit gave back (learnreplay.VariantState.StepMoments), so its
// intercept is the batched one the price cuts at one sequence. A stated
// intercept, or any other line, is priced as it stands.
func (pv *pricedVariant) stepShareLine() itl.Model {
	vs := pv.state
	if pv.itlB.Applied || !vs.Refitted || vs.Tier != whatif.TierOLS {
		return vs.Line
	}
	return vs.StepMoments.LineAt(vs.Line, vs.StepShare)
}

// applySequenceAxis prices pv from its line by sequences where st asks for
// the axis and the variant's class and readings choose it, and reports
// whether it did; elsewhere pv is left as it was.
func (pv *pricedVariant) applySequenceAxis(st *learnreplay.State) bool {
	vs := pv.state
	if !st.SequenceAxis || pv.itlB.Applied || domain.CanonicalRole(vs.Role) == domain.RolePrefill {
		return false
	}
	c, kv := vs.CapacityTokens, pv.decode.KVPerRequest
	class := whatif.SequenceAxisClassOf(vs.Params.AttentionKind(), pv.decode.ReplicaCap, kv, c, vs.MaxFill, pv.decode.Band.Lo)
	if !whatif.ChooseSequenceAxis(class, vs.SequenceLine, !vs.Line.IsZero()).Use {
		return false
	}
	// With a single-sequence share the line is fitted with it
	// (itl.SequenceLine.LineAt), so its intercept is the batched one the
	// price cuts at one sequence, not a blend cut twice.
	m := vs.SequenceLine.LineAt(vs.StepShare)
	var share whatif.PrefillShare
	if st.AggregatedPrefillShare && domain.CanonicalRole(vs.Role) == domain.RoleBoth && vs.SequenceLine.DeflatedIdentified() {
		if s := (whatif.PrefillShare{SecPerToken: vs.SequenceLine.PrefillSecPerToken, TokensPerRequest: pv.shape.ILeff}); !s.IsZero() {
			m, share = vs.SequenceLine.DeflatedAt(vs.StepShare), s
		}
	}
	line := whatif.LineFromSequences(m, c, kv)
	if line.IsZero() {
		return false
	}
	pv.decode.Line, pv.decode.Tier, pv.decode.CapacityTokens = line, whatif.TierBySequences, c
	pv.decode.BelowBand = whatif.BelowBand{Read: true, LeastITL: m.B}
	pv.decode.Batch, pv.decode.Prefill = whatif.BatchTerm{}, share
	// The variant is shown on the line it is priced on, and nothing the
	// line by fill carried (its resamples, batch term, lift and busiest
	// rank) is read with it.
	pv.state.Line, pv.state.Tier = line, whatif.TierBySequences
	pv.state.Refitted, pv.state.BatchFit, pv.state.LineLift, pv.state.BusiestRankFill = false, whatif.BatchFit{}, 0, false
	pv.state.HeldBand = nil
	pv.flags = append(pv.flags, itlSequenceAxis)
	if !share.IsZero() {
		pv.flags = append(pv.flags, itlPrefillShare)
	}
	return true
}
