package main

import "github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"

// --saturation-events reports, on the decode answer (replicas-to-slo's knee,
// slo-to-rate's rate), the recording's saturation events on the variant up
// to the cycle priced, counted by the resource each names
// (whatif.NameSaturation; docs/proposals/shared-knee.md, "Which resource a
// saturation event names"). It moves no figure: the knee is still the lowest
// of today's limits. Opt-in, so an answer without it is the one it was.

// saturationEventsFlag is the flag's name.
const saturationEventsFlag = "saturation-events"

// saturationEventsUsage is the flag's help.
const saturationEventsUsage = "opt-in: report on the decode answer the recording's saturation events on the variant, " +
	"counted by the resource each names (step cap, GPU KV, KV transfer, flow-control onset, compute); moves no figure"

// wireSaturation is the decode answer's saturation events: Events is empty,
// not absent, where the flag was given and the recording shows none.
type wireSaturation struct {
	Events []wireSaturationEvents `json:"events"`
}

// wireSaturationEvents is one resource's count of saturation events.
type wireSaturationEvents struct {
	Resource string `json:"resource"`
	Events   int    `json:"events"`
}

// withSaturationEvents is r with counts on its answer, where on and r is an
// answer; r as it is otherwise.
func withSaturationEvents(r *wireResult, on bool, counts []whatif.SaturationCount) *wireResult {
	if !on || r == nil || r.Answer == nil {
		return r
	}
	s := &wireSaturation{Events: []wireSaturationEvents{}}
	for _, c := range counts {
		s.Events = append(s.Events, wireSaturationEvents{Resource: string(c.Resource), Events: c.Events})
	}
	r.Answer.Saturation = s
	return r
}
