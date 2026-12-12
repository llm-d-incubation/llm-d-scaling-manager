package slo

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// GateFlowControl is flow with the router's own gate priced on it: the
// thresholds and caps read from the router's configuration
// (domain.RouterGate.FlowControlRead), the router's defaults where none was
// read. Flow control not on is returned as it is. The SLO analyzer and the
// capacity planner both price it on every answer: reading the gate is a
// correction, not a switch.
func GateFlowControl(flow whatif.FlowControl, read domain.FlowControlRead) whatif.FlowControl {
	if flow.State != whatif.FlowControlOn {
		return flow
	}
	flow.QueueThreshold, flow.KVThreshold = read.QueueThreshold.Value, read.KVThreshold.Value
	flow.PrefillRequestCap, flow.PrefillTokenCap = 0, 0
	if read.RequestCap.Known() {
		flow.PrefillRequestCap = read.RequestCap.Value
	}
	if read.TokenCap.Known() {
		flow.PrefillTokenCap = read.TokenCap.Value
	}
	return flow
}
