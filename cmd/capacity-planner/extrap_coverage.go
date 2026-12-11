package main

import (
	"flag"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
)

// The extrapolation coverage switches: five model changes that answer TTFT
// and TPOT questions the planner refused when asked about a load or a pod
// count its recording did not run. Each is a replay switch, off in
// learnreplay.PlannerSwitches until scored and off in the controller; the
// flags turn one on (or, set =false, off) for one answer:
//
//   - --ttft-computed-hit: a stated whole prompt netted by the prefill
//     pods' measured computed-token hit (slo.SwitchTTFTComputedHit).
//   - --ttft-fallback-below-floor: the TTFT fallback in place of
//     TargetBelowFloor where V_P is a lower bound
//     (slo.SwitchTTFTFallbackBelowFloor).
//   - --prefill-law-short-gate: the fallback's law from fewer timed minutes
//     and from one prompt size (saturation.SwitchPrefillLawShortGate).
//   - --decode-class-prior-stacked: words that name readings stacked at one
//     fill as why a decode is on its class prior; no figure changes
//     (saturation.SwitchDecodeClassPriorStacked).
//   - --always-answer: a figure the model still refuses answered at its
//     band's safe edge, the refusal a flag (slo.SwitchAlwaysAnswer); a size
//     past every count searched at the largest, flagged. Off by default.

// extrapSwitch is one of the switches above: its flag, its replay package
// and name, and its help.
type extrapSwitch struct {
	flag, pkg, name, usage string
}

// extrapSwitches are the switches above, in the order the help lists them.
var extrapSwitches = []extrapSwitch{
	{"ttft-computed-hit", learnreplay.PackageSLO, slo.SwitchTTFTComputedHit,
		"experimental, off by default: net a stated whole prompt (--assume-input-tokens) by the prefill pods' measured computed-token hit, " +
			"not by the prefix-cache hit rate, which counts the GPU cache alone"},
	{"ttft-fallback-below-floor", learnreplay.PackageSLO, slo.SwitchTTFTFallbackBelowFloor,
		"experimental, off by default: where the TTFT floor is priced from a lower bound of V_P and refuses the target, price the rate " +
			"on the TTFT fallback (flagged FallbackForTargetBelowFloor)"},
	{"prefill-law-short-gate", learnreplay.PackageSaturation, saturation.SwitchPrefillLawShortGate,
		"experimental, off by default: read the TTFT fallback's law from fewer timed minutes, its band widened by the shortfall " +
			"(FallbackLawShort), and from one prompt size, its a is a lower bound (FallbackSinglePrompt)"},
	{"decode-class-prior-stacked", learnreplay.PackageSaturation, saturation.SwitchDecodeClassPriorStacked,
		"experimental, off by default: say that a decode priced on its class's prior has readings stacked at one fill " +
			"(the words only; the figures are the same)"},
	{alwaysAnswerFlag, learnreplay.PackageSLO, slo.SwitchAlwaysAnswer, alwaysAnswerUsage},
}

// alwaysAnswerFlag and alwaysAnswerUsage are --always-answer's name and help,
// on every command and on serve (replayDefaults).
const (
	alwaysAnswerFlag  = "always-answer"
	alwaysAnswerUsage = "experimental, off by default: answer a rate or a latency the model refuses at its band's " +
		"safe edge (a rate: 0 below the floor, else the role's at-least rate over the widest band; a latency: above the latency " +
		"a lower rate prices, unbounded past capacity), flagged AnsweredRefusal and the refusal's reason; a size past every " +
		"count it searched answers the largest, flagged SLOUnmetAtMax"
)

// extrapValues holds the flags' values, by flag name.
type extrapValues map[string]*bool

// registerExtrap registers the flags above on fs.
func (v extrapValues) register(fs *flag.FlagSet) {
	for _, s := range extrapSwitches {
		b := new(bool)
		v[s.flag] = b
		fs.BoolVar(b, s.flag, false, s.usage)
	}
}

// apply sets each switch whose flag was set (set, by flag name) in sw.
func (v extrapValues) apply(sw map[string]map[string]bool, set map[string]bool) {
	for _, s := range extrapSwitches {
		if b := v[s.flag]; b != nil && set[s.flag] {
			setSwitch(sw, s.pkg, s.name, *b)
		}
	}
}
