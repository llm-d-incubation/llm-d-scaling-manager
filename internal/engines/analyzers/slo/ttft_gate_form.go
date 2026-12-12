package slo

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The gate model's forms, one replay switch each (docs/plans/engine/router-config-gate.md
// §6): on, where the router's gate as recorded (domain.AnalyzerInput.RouterGate)
// picks that form (domain.RouterGate.PickForm), the decode stage's gate is
// priced as the form, every parameter read from the gate (the router code's
// default where nothing read it, its source default), and the prefill
// stage's thresholds likewise. Off, with no gate recorded, with flow control
// not on, or where the gate picks another form, the fleet is today's byte for
// byte. (b2), the decode role-EPP's queue, is SwitchTTFTDecodeQueue. Each is
// off from the constructor and replay-only until a run validates it.
const (
	// SwitchGateFormA is (a): the utilization detector with the in-flight
	// credit. It also takes a gate whose form nothing read: (a) at the
	// defaults, its onset banded with (a'') at the default cap, flagged
	// whatif.GateFormAssumed.
	SwitchGateFormA = "slo-gate-form-a"
	// SwitchGateFormAPrime is (a'): the utilization detector on the waiting
	// queue only.
	SwitchGateFormAPrime = "slo-gate-form-a-prime"
	// SwitchGateFormAConcurrency is (a''): the concurrency cap from dispatch.
	SwitchGateFormAConcurrency = "slo-gate-form-a-concurrency"
	// SwitchGateFormB1 is (b1): the prefill hold on a decode-full
	// concurrency cap behind a coordinator, priced only where the cap was
	// provided: the decode router's in-flight feed it counts is a peer's,
	// which no series or configuration of the prefill EPP holds.
	SwitchGateFormB1 = "slo-gate-form-b1"
	// SwitchGateFormB3 is (b3): the prefill hold on decode KV use.
	SwitchGateFormB3 = "slo-gate-form-b3"
)

// gateForms is the forms' switches (SwitchGateForm*).
type gateForms struct {
	a, aPrime, aConcurrency, b1, b3 bool
}

// on reports whether form's switch is on.
func (s gateForms) on(form string) bool {
	switch form {
	case domain.GateFormScoreCredit:
		return s.a
	case domain.GateFormScoreWaiting:
		return s.aPrime
	case domain.GateFormConcurrency:
		return s.aConcurrency
	case domain.GateFormPrefillHold:
		return s.b1
	case domain.GateFormKVHold:
		return s.b3
	}
	return false
}

// GateFormFlow is gateFormFlow with the switches of the forms named in
// forms on (domain.GateForms; b2 is the decode queue's own switch and is
// not read here): the planner's --gate-forms.
func GateFormFlow(flow whatif.FlowControl, gate *domain.RouterGate, forms []string) (whatif.FlowControl, *domain.GatePick) {
	var on gateForms
	for _, f := range forms {
		switch f {
		case domain.GateFormScoreCredit:
			on.a = true
		case domain.GateFormScoreWaiting:
			on.aPrime = true
		case domain.GateFormConcurrency:
			on.aConcurrency = true
		case domain.GateFormPrefillHold:
			on.b1 = true
		case domain.GateFormKVHold:
			on.b3 = true
		}
	}
	return gateFormFlow(flow, gate, on)
}

// gateFormFlow is flow with the decode stage's gate the form gate picks,
// where that form's switch is on, and the prefill stage's thresholds read
// from gate; and the pick, nil where flow is returned as it is.
func gateFormFlow(flow whatif.FlowControl, gate *domain.RouterGate, on gateForms) (whatif.FlowControl, *domain.GatePick) {
	if gate == nil || flow.State != whatif.FlowControlOn {
		return flow, nil
	}
	pick := gate.PickForm()
	if !on.on(pick.Form.Value) {
		return flow, nil
	}
	if pick.Form.Value == domain.GateFormPrefillHold && pick.Decode.Cap.Source != domain.ParamProvided {
		return flow, nil
	}
	// The prefill stage's thresholds and caps are the gate's already, on
	// every answer (GateFlowControl): a form prices the decode stage only.
	out := flow
	d := pick.Decode
	g := whatif.DecodeGate{Form: whatif.GateForm(pick.Form.Value)}
	// A form given for a detector of the other type reads the router code's
	// default for the parameter that detector does not hold.
	concurrency := d.Detector.Value == domain.DetectorConcurrency
	switch pick.Form.Value {
	case domain.GateFormScoreCredit, domain.GateFormScoreWaiting, domain.GateFormKVHold:
		g.QueueThreshold, g.KVThreshold = d.Cap.Value, d.KV.Value
		if concurrency {
			g.QueueThreshold, g.KVThreshold = domain.DefaultGateQueueDepth, domain.DefaultGateKVThreshold
		}
	case domain.GateFormConcurrency, domain.GateFormPrefillHold:
		g.Cap = d.Cap.Value
		if !concurrency {
			g.Cap = domain.DefaultGateConcurrency
		}
	}
	if pick.Assumed {
		g.Assumed, g.BandCap = true, domain.DefaultGateConcurrency
	}
	out.Decode = &g
	return out, &pick
}
