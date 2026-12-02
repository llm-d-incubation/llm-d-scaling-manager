package main

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
)

// --prefill-count-bracket gives a day plan's buckets (day-plan) and every
// day plan and size a server answers (serve) a prefill count bracket where
// V_P is only a lower bound (whatifapi.PrefillBracket): the upper end the
// planner's own TTFT model sizes with V_P at that lower bound, and a point,
// the TTFT model's count where it sized prefill, else the count at which the
// source's own TTFT trend meets the target. Its default is
// slo.SwitchPrefillCountBracket in learnreplay.PlannerSwitches; nothing the
// plan sizes moves with it, so it puts no figure outside.

// prefillBracketFlag is the flag's name.
const prefillBracketFlag = "prefill-count-bracket"

// prefillBracketUsage is the flag's help, on every command that takes it.
const prefillBracketUsage = "where V_P is only a lower bound, give the prefill count as a bracket: the upper end sized with V_P at that bound " +
	"(the served peak, which cannot under-ask), and the point, the TTFT model's count, else the count at which the source's own TTFT trend " +
	"meets the target, with its 80% band. Nothing sized moves. Default the planner's switch (provisional: client CV)"

// plannerPrefillBracket is --prefill-count-bracket's default:
// slo.SwitchPrefillCountBracket in PlannerSwitches.
var plannerPrefillBracket = learnreplay.PlannerSwitches()[learnreplay.PackageSLO][slo.SwitchPrefillCountBracket]
