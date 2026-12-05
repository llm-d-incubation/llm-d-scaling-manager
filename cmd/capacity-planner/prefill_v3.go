package main

// --prefill-v3 prices the prefill side's v3 parts for one answer: the replay
// switch slo.SwitchTTFTPrefillV3, with slo.SwitchTTFTPrefillQueueTail, which
// the flag turns on too. Neither is in learnreplay.PlannerSwitches, so both
// are off unless asked. On top of the measured sizes and the front and queue
// laws (queue_tail.go): a request's whole prompt prices its front and the
// rest's prompt-linear steps together, the decode pod's TTFT is priced in
// its measured shape, and the engine queue is one law on the occupancy and
// the load path's busy share together, ranked with the prompt
// (whatif.Prefill.V3). It is not validated, so the flag is in flagsOutside:
// set, every figure reads OUTSIDE VALIDATED REGION, and each priced with the
// parts carries whatif.PrefillV3.

// prefillV3Flag is the flag's name.
const prefillV3Flag = "prefill-v3"

// prefillV3Usage is the flag's help, on every command that takes it.
const prefillV3Usage = "opt-in, not validated: with --prefill-queue-tail (which it turns on), price each request's " +
	"whole prompt through its front and the router's prompt-linear steps, the decode pod's TTFT in its measured " +
	"shape, and the engine queue as one law on the load and the tier share, ranked with the prompt. " +
	"Every figure reads OUTSIDE VALIDATED REGION. Off by default"
