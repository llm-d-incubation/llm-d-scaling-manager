package domain

import "testing"

func gateOf(layout string, epps ...EPPGate) *RouterGate {
	return &RouterGate{Layout: Param[string]{Value: layout, Source: ParamCluster}, EPPs: epps}
}

func stageOf(stage, det string, credit *bool, src ParamSource) GateStage {
	s := GateStage{Stage: stage, Name: det + "-x", Detector: Param[string]{Value: det, Source: src},
		Cap: Param[float64]{Value: 7, Source: src}}
	if credit != nil {
		s.Credit = Param[bool]{Value: *credit, Source: src}
	}
	return s
}

// PickForm: the decode stage's detector picks the form, a given form wins,
// a default detector is not a reading, and a gate that reads none is (a)
// assumed.
func TestPickForm_TheDecodeStagesDetectorPicks(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name    string
		g       *RouterGate
		want    string
		src     ParamSource
		assumed bool
		queue   bool
	}{
		{"nil", nil, GateFormScoreCredit, ParamDefault, true, false},
		{"utilization with credit", gateOf(RouterLayoutSingleSidecar, EPPGate{Role: RouterRoleSingle,
			Stages: []GateStage{stageOf(RoleDecode, DetectorUtilization, &yes, ParamCluster)}}), GateFormScoreCredit, ParamCluster, false, false},
		{"utilization, credit not read", gateOf(RouterLayoutSingleSidecar, EPPGate{Role: RouterRoleSingle,
			Stages: []GateStage{stageOf(RoleDecode, DetectorUtilization, nil, ParamCluster)}}), GateFormScoreCredit, ParamCluster, false, false},
		{"utilization without credit", gateOf(RouterLayoutSingleSidecar, EPPGate{Role: RouterRoleSingle,
			Stages: []GateStage{stageOf(RoleDecode, DetectorUtilization, &no, ParamCluster)}}), GateFormScoreWaiting, ParamCluster, false, false},
		{"concurrency on every stage", gateOf(RouterLayoutSingleSidecar, EPPGate{Role: RouterRoleSingle,
			Stages: []GateStage{stageOf("", DetectorConcurrency, nil, ParamMetric)}}), GateFormConcurrency, ParamMetric, false, false},
		{"a defaulted detector", gateOf(RouterLayoutSingleSidecar, EPPGate{Role: RouterRoleSingle,
			Stages: []GateStage{stageOf(RoleDecode, DetectorConcurrency, nil, ParamDefault)}}), GateFormScoreCredit, ParamDefault, true, false},
		{"coordinated concurrency", gateOf(RouterLayoutCoordinated,
			EPPGate{Role: RolePrefill, Stages: []GateStage{stageOf(RoleDecode, DetectorConcurrency, nil, ParamProvided)}},
			EPPGate{Role: RoleDecode, Stages: []GateStage{stageOf("", DetectorConcurrency, nil, ParamCluster)}}), GateFormPrefillHold, ParamProvided, false, true},
		{"coordinated utilization", gateOf(RouterLayoutCoordinated,
			EPPGate{Role: RolePrefill, Stages: []GateStage{stageOf(RoleDecode, DetectorUtilization, nil, ParamCluster)}}), GateFormKVHold, ParamCluster, false, false},
		{"coordinated, decode queue alone", gateOf(RouterLayoutCoordinated,
			EPPGate{Role: RolePrefill, Stages: []GateStage{stageOf(RolePrefill, DetectorUtilization, nil, ParamCluster)}},
			EPPGate{Role: RoleDecode, Stages: []GateStage{stageOf("", DetectorConcurrency, nil, ParamCluster)}}), GateFormDecodeQueue, ParamCluster, false, true},
	}
	for _, c := range cases {
		p := c.g.PickForm()
		if p.Form.Value != c.want || p.Form.Source != c.src || p.Assumed != c.assumed || p.DecodeQueue != c.queue {
			t.Errorf("%s: form %q (%s) assumed %v queue %v, want %q (%s) %v %v", c.name, p.Form.Value, p.Form.Source,
				p.Assumed, p.DecodeQueue, c.want, c.src, c.assumed, c.queue)
		}
		if p.Decode.Cap.Value == 0 && c.want != GateFormDecodeQueue {
			t.Errorf("%s: the decode stage holds no cap: %+v", c.name, p.Decode)
		}
	}
	given := gateOf(RouterLayoutSingleSidecar, EPPGate{Role: RouterRoleSingle,
		Stages: []GateStage{stageOf(RoleDecode, DetectorUtilization, &yes, ParamCluster)}})
	given.Form = Param[string]{Value: GateFormScoreWaiting, Source: ParamProvided}
	if p := given.PickForm(); p.Form != given.Form {
		t.Errorf("a given form: %+v, want %+v", p.Form, given.Form)
	}
}
