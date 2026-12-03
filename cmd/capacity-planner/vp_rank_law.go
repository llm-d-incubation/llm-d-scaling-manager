package main

// --prefill-vp-rank-law turns V_P from the per-rank request-time law on for
// one answer: the replay switch saturation.SwitchPrefillVPRankLaw
// (prefill/ranklaw.go), which is not in learnreplay.PlannerSwitches, so it
// is off unless asked. It is read where --prefill-vp-plateau is
// (answerFlags.replayOptions): every command that replays a recording reads
// its state there, the server and day-plan, backtest and predict through
// whatifapi.InputsRequest.PrefillVPRankLaw. It is not validated, so the
// flag is in flagsOutside: set, every figure reads OUTSIDE VALIDATED REGION.
// Figures priced from it carry whatif.VPFromRankLaw, and
// whatif.VPRankLawUnconfirmed where the busy ranks were too few to confirm
// the law is their capacity.

// vpRankLawFlag is the flag's name, the switch's own.
const vpRankLawFlag = "prefill-vp-rank-law"

// vpRankLawUsage is the flag's help, on every command that takes it.
const vpRankLawUsage = "opt-in, not validated: where no queue gave V_P, or gave only a lower bound under it, " +
	"read V_P from the per-rank request-time law: each prefill engine rank's prefill time against its computed tokens " +
	"a request at low load, S(x) = s0 + s1*x, confirmed on the busiest rank-minutes, and price the prefill knee at " +
	"the asked prompt with s0 paid once a request. Every figure reads OUTSIDE VALIDATED REGION. Off by default"
