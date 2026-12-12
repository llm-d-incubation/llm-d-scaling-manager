package slo

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// formGate is a synthetic gate of one form: the dispatching EPP's prefill
// stage a utilization detector at queue threshold 3 and KV 0.7, its decode
// stage det (with credit for a utilization detector) at cap, every value
// from src; behind a coordinator the prefill role-EPP's, beside a decode
// EPP with a concurrency detector.
func formGate(coordinated bool, det string, credit bool, cap float64, src domain.ParamSource) *domain.RouterGate {
	p := func(v float64) domain.Param[float64] { return domain.Param[float64]{Value: v, Source: src} }
	s := func(v string) domain.Param[string] { return domain.Param[string]{Value: v, Source: src} }
	decode := domain.GateStage{Stage: domain.RoleDecode, Name: "decode-gate", Detector: s(det), Cap: p(cap)}
	if det == domain.DetectorUtilization {
		decode.KV = p(0.6)
		decode.Credit = domain.Param[bool]{Value: credit, Source: src}
	}
	stages := []domain.GateStage{
		{Stage: domain.RolePrefill, Name: "prefill-gate", Detector: s(domain.DetectorUtilization), Cap: p(3), KV: p(0.7)},
		decode,
	}
	g := &domain.RouterGate{Layout: s(domain.RouterLayoutSingleSidecar),
		EPPs: []domain.EPPGate{{Role: domain.RouterRoleSingle, Stages: stages}}}
	if coordinated {
		g.Layout = s(domain.RouterLayoutCoordinated)
		g.EPPs = []domain.EPPGate{{Role: domain.RolePrefill, Stages: stages}, {Role: domain.RoleDecode,
			Stages: []domain.GateStage{{Name: "decode-queue", Detector: s(domain.DetectorConcurrency), Cap: p(cap)}}}}
	}
	return g
}

// The forms' switches: off from the constructor, carried by
// priceTTFTVariants. For each form, with its gate recorded: every switch off
// is today's fleet; another form's switch on is today's (the negative
// control: the pick, not any switch, selects); its own switch on prices the
// form, every parameter as the gate read it. With no gate recorded every
// switch on is today's. (b1) is priced only with its cap provided.
func TestTTFT_TheGateFormSwitches(t *testing.T) {
	a := New(nil, nil)
	require.Equal(t, gateForms{}, a.gateForms, "off by default")
	all := map[string]bool{SwitchGateFormA: true, SwitchGateFormAPrime: true, SwitchGateFormAConcurrency: true,
		SwitchGateFormB1: true, SwitchGateFormB3: true}
	in := onsetInputs(t, all)
	require.Equal(t, gateForms{a: true, aPrime: true, aConcurrency: true, b1: true, b3: true}, in.gateForms,
		"priceTTFTVariants carries every SwitchGateForm*")

	base := onsetFleetInputs(onsetInputs(t, nil))
	require.Equal(t, whatif.FlowControlOn, base.flow.State)
	today, _ := ttftFleet(base, 2)
	require.Nil(t, today.FlowControl.Decode)

	cases := []struct {
		name, sw string
		gate     *domain.RouterGate
		want     whatif.DecodeGate
	}{
		{"a", SwitchGateFormA, formGate(false, domain.DetectorUtilization, true, 4, domain.ParamCluster),
			whatif.DecodeGate{Form: whatif.GateFormScoreCredit, QueueThreshold: 4, KVThreshold: 0.6}},
		{"a'", SwitchGateFormAPrime, formGate(false, domain.DetectorUtilization, false, 4, domain.ParamCluster),
			whatif.DecodeGate{Form: whatif.GateFormScoreWaiting, QueueThreshold: 4, KVThreshold: 0.6}},
		{"a''", SwitchGateFormAConcurrency, formGate(false, domain.DetectorConcurrency, false, 12, domain.ParamMetric),
			whatif.DecodeGate{Form: whatif.GateFormConcurrency, Cap: 12}},
		{"b1", SwitchGateFormB1, formGate(true, domain.DetectorConcurrency, false, 12, domain.ParamProvided),
			whatif.DecodeGate{Form: whatif.GateFormPrefillHold, Cap: 12}},
		{"b3", SwitchGateFormB3, formGate(true, domain.DetectorUtilization, false, 4, domain.ParamCluster),
			whatif.DecodeGate{Form: whatif.GateFormKVHold, QueueThreshold: 4, KVThreshold: 0.6}},
	}
	for _, c := range cases {
		in := base
		in.gate = c.gate
		off, _ := ttftFleet(in, 2)
		assert.Equal(t, today, off, "%s: every switch off is today's", c.name)
		for _, o := range cases {
			if o.sw == c.sw {
				continue
			}
			in.gateForms = gateFormsOf(o.sw)
			other, _ := ttftFleet(in, 2)
			assert.Equal(t, today, other, "%s: %s on is today's", c.name, o.sw)
		}
		in.gateForms = gateFormsOf(c.sw)
		fl, _ := ttftFleet(in, 2)
		require.NotNil(t, fl.FlowControl.Decode, "%s: priced", c.name)
		assert.Equal(t, c.want, *fl.FlowControl.Decode, "%s: the gate's values", c.name)
		assert.Equal(t, [2]float64{base.flow.QueueThreshold, base.flow.KVThreshold}, [2]float64{fl.FlowControl.QueueThreshold, fl.FlowControl.KVThreshold},
			"%s: the prefill stage's thresholds are the flow control's, read always (GateFlowControl), not the form's", c.name)
		_, ok := whatif.FlowControlOnsets(fl).(whatif.Onsets)
		assert.True(t, ok, "%s: onsets placed: %#v", c.name, whatif.FlowControlOnsets(fl))
	}

	// (b1) with its cap read from the cluster, not provided: not priced.
	in = base
	in.gate, in.gateForms = formGate(true, domain.DetectorConcurrency, false, 12, domain.ParamCluster), gateFormsOf(SwitchGateFormB1)
	fl, _ := ttftFleet(in, 2)
	assert.Equal(t, today, fl, "b1 with the cap not provided is today's")

	// No gate recorded, every switch on: today's.
	in = base
	in.gateForms = gateForms{a: true, aPrime: true, aConcurrency: true, b1: true, b3: true}
	fl, _ = ttftFleet(in, 2)
	assert.Equal(t, today, fl, "no gate recorded")

	// A gate that reads no decode-stage detector, (a) on: (a) at the
	// router's defaults, assumed and banded at the default cap.
	in = base
	in.gate, in.gateForms = &domain.RouterGate{Layout: domain.Param[string]{Value: domain.RouterLayoutSingleSidecar,
		Source: domain.ParamCluster}}, gateFormsOf(SwitchGateFormA)
	fl, _ = ttftFleet(in, 2)
	require.NotNil(t, fl.FlowControl.Decode)
	assert.Equal(t, whatif.DecodeGate{Form: whatif.GateFormScoreCredit, QueueThreshold: domain.DefaultGateQueueDepth,
		KVThreshold: domain.DefaultGateKVThreshold, Assumed: true, BandCap: domain.DefaultGateConcurrency}, *fl.FlowControl.Decode)
}

// gateFormsOf is the forms' switches with sw alone on.
func gateFormsOf(sw string) gateForms {
	var s gateForms
	switch sw {
	case SwitchGateFormA:
		s.a = true
	case SwitchGateFormAPrime:
		s.aPrime = true
	case SwitchGateFormAConcurrency:
		s.aConcurrency = true
	case SwitchGateFormB1:
		s.b1 = true
	case SwitchGateFormB3:
		s.b3 = true
	}
	return s
}
