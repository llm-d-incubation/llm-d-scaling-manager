package domain

import "slices"

// The gate model's forms (GateForms; docs/plans/engine/router-config-gate.md
// §6), by the detector that gates the decode stage of the EPP that
// dispatches: the one EPP, or the prefill role-EPP behind a coordinator.
const (
	// GateFormScoreCredit is (a): a utilization detector with the in-flight
	// credit, on one EPP with the routing sidecar.
	GateFormScoreCredit = "a"
	// GateFormScoreWaiting is (a'): a utilization detector on the waiting
	// queue only.
	GateFormScoreWaiting = "a'"
	// GateFormConcurrency is (a''): a concurrency detector counting from
	// dispatch, on one EPP.
	GateFormConcurrency = "a''"
	// GateFormPrefillHold is (b1): behind a coordinator, the prefill EPP's
	// concurrency detector on the decode stage.
	GateFormPrefillHold = "b1"
	// GateFormDecodeQueue is (b2): the decode role-EPP's own queue.
	GateFormDecodeQueue = "b2"
	// GateFormKVHold is (b3): behind a coordinator, the prefill EPP's
	// utilization detector on the decode stage, holding on KV use.
	GateFormKVHold = "b3"
)

// GatePick is the gate's form as PickForm reads it, and the stages it reads
// the parameters from.
type GatePick struct {
	// Form is the decode stage's form, one of GateForms. Its source is
	// provided where --gate-form gave it, else the source of the detector it
	// was read from; ParamDefault where nothing read one (Assumed).
	Form Param[string]
	// Assumed is a form read from nothing: priced as (a) at the router's
	// defaults, banded with (a'') at the default cap, flagged.
	Assumed bool
	// DecodeQueue says the decode role-EPP runs its own queue (b2), beside
	// a b1 or b3 form on the prefill EPP, or alone as b2.
	DecodeQueue bool
	// Prefill and Decode are the dispatching EPP's prefill-stage and
	// decode-stage detectors with the router's defaults filled
	// (WithDefaults), each value carrying its source.
	Prefill, Decode GateStage
}

// PickForm is the gate's form per stage. A form given (Form, --gate-form)
// is taken as given. Otherwise the decode stage's detector, where read,
// picks it: on one EPP a concurrency detector is (a”) and a utilization
// detector (a) with the in-flight credit or (a') without; behind a
// coordinator the prefill EPP's concurrency detector is (b1) and its
// utilization detector (b3), and with no decode stage on the prefill EPP
// the decode EPP's queue is (b2). A gate that reads none of these picks (a)
// at the defaults, Assumed. A nil g is unknown.
func (g *RouterGate) PickForm() GatePick {
	var base RouterGate
	if g != nil {
		base = *g
	}
	full := base.WithDefaults()
	coordinated := full.Layout.Value == RouterLayoutCoordinated
	role := RouterRoleSingle
	if coordinated {
		role = RolePrefill
	}
	var pick GatePick
	// The read stages from g, the filled ones from full: the same order,
	// since WithDefaults keeps every stage g holds.
	disp, fullDisp := base.EPP(role), full.EPP(role)
	if disp == nil && !coordinated && len(base.EPPs) > 0 {
		disp, fullDisp = &base.EPPs[0], &full.EPPs[0]
	}
	var readDecode bool
	if disp != nil && fullDisp != nil {
		if i := stageIndex(disp.Stages, RolePrefill); i >= 0 {
			pick.Prefill = fullDisp.Stages[i]
		}
		if i := stageIndex(disp.Stages, RoleDecode); i >= 0 {
			pick.Decode = fullDisp.Stages[i]
			readDecode = disp.Stages[i].Detector.Read()
		}
	}
	if fullDisp != nil && pick.Prefill.Name == "" && len(fullDisp.Stages) > 0 {
		pick.Prefill = fullDisp.Stages[0]
	}
	if fullDisp != nil && pick.Decode.Name == "" && len(fullDisp.Stages) > 0 && !coordinated {
		pick.Decode = fullDisp.Stages[0]
	}
	if de := base.EPP(RoleDecode); coordinated && de != nil {
		pick.DecodeQueue = slices.ContainsFunc(de.Stages, func(s GateStage) bool { return s.Detector.Read() })
	}
	switch {
	case base.Form.Known() && slices.Contains(GateForms, base.Form.Value):
		pick.Form = base.Form
	case readDecode && coordinated:
		form := GateFormKVHold
		if pick.Decode.Detector.Value == DetectorConcurrency {
			form = GateFormPrefillHold
		}
		pick.Form = set(form, pick.Decode.Detector.Source, "the prefill EPP's "+pick.Decode.Detector.Value+" detector on the decode stage")
	case readDecode && pick.Decode.Detector.Value == DetectorConcurrency:
		pick.Form = set(GateFormConcurrency, pick.Decode.Detector.Source, "a concurrency detector on the decode stage")
	case readDecode && pick.Decode.Detector.Value == DetectorUtilization:
		form, note := GateFormScoreWaiting, "a utilization detector on the waiting queue"
		if !pick.Decode.Credit.Read() || pick.Decode.Credit.Value {
			form, note = GateFormScoreCredit, "a utilization detector with the in-flight credit"
			if !pick.Decode.Credit.Read() {
				note += " (the credit not read: the router's in-flight producer assumed)"
			}
		}
		pick.Form = set(form, pick.Decode.Detector.Source, note)
	case coordinated && pick.DecodeQueue:
		pick.Form = set(GateFormDecodeQueue, ParamCluster, "the decode EPP's queue; the prefill EPP has no decode stage")
		if de := base.EPP(RoleDecode); de != nil {
			for _, s := range de.Stages {
				if s.Detector.Read() {
					pick.Form.Source = s.Detector.Source
					break
				}
			}
		}
	default:
		pick.Form = set(GateFormScoreCredit, ParamDefault, "no decode-stage detector read: the router's default detector assumed")
		pick.Assumed = true
		if pick.Decode.Name == "" {
			pick.Decode = GateStage{Name: defaultDetectorTypeWord + "-detector"}
			pick.Decode.withDefaults("not read")
		}
		if pick.Prefill.Name == "" {
			pick.Prefill = pick.Decode
		}
	}
	return pick
}

// stageIndex is the index of the stage on stage, else of the first stage on
// every stage (""), else -1.
func stageIndex(stages []GateStage, stage string) int {
	if i := slices.IndexFunc(stages, func(s GateStage) bool { return s.Stage == stage }); i >= 0 {
		return i
	}
	return slices.IndexFunc(stages, func(s GateStage) bool { return s.Stage == "" })
}
