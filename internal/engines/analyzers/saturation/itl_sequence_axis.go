package saturation

// SwitchITLSequenceAxis is the replay switch for the capacity planner's
// sequence axis (the expert review's item B3; issues
// llm-d-incubation/llm-d-scaling-manager#512 and #517). Where a decode
// variant's class says its KV fill cannot carry the ITL line (multi-head
// latent or hybrid attention, a batch cap that binds before the KV, or no
// steady reading reaching the band's bottom; whatif.SequenceAxisClassOf), the
// planner fits ITL per token = A_n*n + B against the running sequences
// (itl.SequenceLine) and prices it through the same fixed point as a line by
// fill, at the KV a request holds as priced; where the variant also learned a
// line by fill, the collinearity check decides (whatif.ChooseSequenceAxis).
// The analyzer accepts the switch and does nothing with it: the planner reads
// it (learnreplay.VariantState.SequenceLine). Off from the constructor, so
// the controller never prices from it; listed off in
// learnreplay.PlannerSwitches after its DEV score (issue
// llm-d-incubation/llm-d-scaling-manager#561), so a replay turns it on by
// name.
const SwitchITLSequenceAxis = "itl-sequence-axis"

// SwitchITLAggregatedPrefillShare is the replay switch for the prefill share
// of an aggregated variant priced on the sequence axis (whatif.PrefillShare):
// its line is fitted with each reading's prefill share, R_p*b, taken out,
// b the pod's own low-load prefill cost a token, and every price at a rate
// reads it stretched by 1/(1 - rho) at that rate's share. It needs
// SwitchITLSequenceAxis; with that off it does nothing. The analyzer accepts
// it and does nothing with it. Off from the constructor; listed off in
// learnreplay.PlannerSwitches with the axis.
const SwitchITLAggregatedPrefillShare = "itl-aggregated-prefill-share"
