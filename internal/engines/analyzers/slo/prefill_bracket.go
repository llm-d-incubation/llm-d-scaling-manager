package slo

// SwitchPrefillCountBracket is the replay switch for the prefill count
// bracket (whatifapi.PrefillBracket): on, where a P/D fleet's V_P is only a
// lower bound (a served peak on prefill pods that never queued for
// capacity), the capacity planner gives the prefill count as two ends. The
// upper end is the count the planner's own TTFT model sizes with V_P pinned
// at that lower bound, which cannot under-ask where the model is right at
// the true V_P; the point is the class-table TTFT model's count where it
// sized prefill, else the count at which the source's own measured TTFT
// trend meets the target, with its 80% band, else the upper end. Nothing the
// planner sizes moves. On in the planner's switches
// (learnreplay.PlannerSwitches; provisional: client CV, the
// prefill-bracket pre-registration), off from the constructor: the
// controller sizes no prefill count on a V_P it cannot learn, and holds;
// its counterpart, a scale-up bounded by the served-peak count, is the
// backport tracked in llm-d-incubation/llm-d-scaling-manager#169. Analyze
// reads it nowhere yet.
const SwitchPrefillCountBracket = "slo-prefill-count-bracket"
