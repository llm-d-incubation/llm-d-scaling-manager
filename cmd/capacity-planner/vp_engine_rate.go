package main

// --prefill-vp-engine-rate turns V_P from the engines' prefill timing on for
// one answer: the replay switch saturation.SwitchPrefillVPEngineRate, which
// is not in learnreplay.PlannerSwitches, so it is off unless asked. It is
// read where --prefill-vp-plateau is (answerFlags.replayOptions): every
// command that replays a recording reads its state there, the server and
// day-plan, backtest and predict through
// whatifapi.InputsRequest.PrefillVPEngineRate. It is not validated, and a V_P
// priced from it carries no flag of its own, so the flag is in flagsOutside:
// set, every figure reads OUTSIDE VALIDATED REGION.

// vpEngineRateFlag is the flag's name, the switch's own.
const vpEngineRateFlag = "prefill-vp-engine-rate"

// vpEngineRateUsage is the flag's help, on every command that takes it.
const vpEngineRateUsage = "opt-in, not validated: where no prefill pod queued (a V_P read under a queue stands), " +
	"read V_P from the engines' prefill timing, the median rate a row computes at a request's own work " +
	"(computed tokens over the prefill time with the sharing taken out) over the minutes at one request in prefill or more. " +
	"Every figure reads OUTSIDE VALIDATED REGION. Off by default"
