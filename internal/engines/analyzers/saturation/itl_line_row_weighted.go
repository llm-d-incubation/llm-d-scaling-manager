package saturation

// SwitchITLLineRowWeighted is the replay switch for the ITL line fitted by
// what each of its points is a mean over (itl.Admission.RowWeighted;
// itl.FitWeighted). A reading's ITL is the mean over the tokens its replica
// generated in the reading's window, and the full fit weighed every reading
// one, so a quiet minute pulled the line as hard as a busy one (the expert
// review's ml-stats F3). On, each reading of the full fit is weighted by its
// replica's generation token rate, where every reading carries one: a token
// rate, not a token count, the two in proportion only where every reading's
// window is as long. The pinned fit is not changed. The planner's line by
// running sequences (SwitchITLSequenceAxis) is drawn through its groups'
// means, and on, each mean is weighted by the readings in it
// (itl.SequenceReadings.Fit), so a sparse end group no longer
// pulls the line off its busy centre. Off from the constructor, so the
// controller fits as before, and listed off in the capacity planner
// (learnreplay.PlannerSwitches) after its DEV score.
const SwitchITLLineRowWeighted = "itl-line-row-weighted"
