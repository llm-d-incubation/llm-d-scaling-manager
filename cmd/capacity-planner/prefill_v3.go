package main

// --prefill-v3 prices the prefill side's v3 parts: the replay switch
// slo.SwitchTTFTPrefillV3, with slo.SwitchTTFTPrefillQueueTail, which the
// flag turns on too as its prerequisite. Both are in
// learnreplay.PlannerSwitches, so the flag is on by default
// (plannerPrefillV3) on every command that takes it and on a served request
// that sets none; --prefill-v3=false turns both off (replayOptions), unless
// --prefill-queue-tail asks for the queue tail alone. On top of the measured
// sizes and the front and queue laws (queue_tail.go): a request's whole
// prompt prices its front and the rest's prompt-linear steps together, the
// decode pod's TTFT is priced in its measured shape, and the engine queue is
// one law on the occupancy and the load path's busy share together, ranked
// with the prompt (whatif.Prefill.V3).
//
// It is provisional: DEV-validated (pre-registration 56f23e0a, amendments
// 1b81e42d and 26176624, scored 2026-12-04T17:53:32Z), with the sealed days'
// confirmation pending, which keeps it or reverts it before the v0.14.1 tag.
// So the flag is not in flagsOutside: its figures read no OUTSIDE VALIDATED
// REGION for it. Each figure priced with the parts carries whatif.PrefillV3,
// and says it is provisional (whatif.PrefillV3Provisional): in the -o json
// basis (wireBasis.Provisional), in a served figure's estimate, and on the
// assumed line. The slo analyzer keeps it off from its constructor (issue
// llm-d-incubation/llm-d-scaling-manager#169).

// prefillV3Flag is the flag's name.
const prefillV3Flag = "prefill-v3"

// prefillV3Usage is the flag's help, on every command that takes it.
const prefillV3Usage = "on by default, provisional (DEV-validated, sealed confirmation pending): with the measured " +
	"prompt sizes' queue (--prefill-queue-tail, which it turns on), price each request's whole prompt through its " +
	"front and the router's prompt-linear steps, the decode pod's TTFT in its measured shape, and the engine queue " +
	"as one law on the load and the tier share, ranked with the prompt. Every figure it prices is flagged PrefillV3 " +
	"and says it is provisional. =false prices the prefill side as before, the queue tail off unless asked"

// queueTailAlone says --prefill-queue-tail prices without the v3 parts
// (--prefill-v3=false): the queue tail alone, not validated, so stated
// outside (statedOutside, the self-check). With v3 on, the queue tail is
// its prerequisite and states nothing of its own.
func (f *answerFlags) queueTailAlone() bool { return f.queueTail && !f.prefillV3 }
