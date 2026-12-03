package saturation

// SwitchDecodeFallbackLine is the replay switch for the capacity planner's
// decode fallback line: a decode variant whose tracker fitted no line of
// its own, or only one on the default intercept (whatif.PinnedDefaultB), is
// priced on the line through the floor read below the band with the slope
// of its window's readings about it (itl.FallbackLine), where those
// readings span too narrow a fill for the full fit (itl.DefaultMinKSpread).
// Every figure on it is flagged whatif.DecodeFallbackLine and carries the
// band whatif.DecodeFallbackBand calibrates, provisional: the planner
// always answers, and says how far the answer may be off.
//
// The analyzer accepts the switch and does nothing with it: the planner
// reads it (learnreplay.State.DecodeFallbackLine), and the controller does
// not price decode from it. Off from the constructor, on in the planner
// (learnreplay.PlannerSwitches). The controller's port, pricing decode at
// the planner's fill on the same line (SwitchDecodeAtPlannerFill), is
// issue llm-d-incubation/llm-d-scaling-manager#169's to take, by an
// explicit, validated flip.
const SwitchDecodeFallbackLine = "decode-fallback-line"
