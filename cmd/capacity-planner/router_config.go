package main

import (
	"flag"
	"os"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// routerConfigFlag is --router-config: the router's configuration files the
// gate is read from.
const routerConfigFlag = "router-config"

// routerConfigRecorded is the --router-config value that turns the gate on
// with no file: what the recording read alone, then the router's defaults.
const routerConfigRecorded = "recorded"

// routerConfigFlags are --router-config and its single-parameter flags.
// Every TTFT answer reads the router's gate, as the SLO analyzer does: what
// the recording read (learnreplay.State.RouterGate, the controller's read
// of the router's series and its configuration), then the files and flags
// given, then the router code's defaults, flagged (domain.RouterGate.Fill,
// WithDefaults). Flow control is priced on its thresholds and caps
// (slo.GateFlowControl), and every parameter is named with its source on
// the assumed lines and the panel. The planner never reads the cluster:
// what the recording did not read comes from these files and flags.
// --gate-forms prices the decode stage by its form, unvalidated.
type routerConfigFlags struct {
	files                  listFlag
	threshold, kvThreshold float64
	prefillTTL             time.Duration
	form                   string
	// forms is --gate-forms: the forms priced, as the SLO analyzer's
	// slo.SwitchGateForm* switches; empty prices none.
	forms listFlag
	// provided is the files and the flags as checkRouterConfig read them,
	// err its refusal, and checked whether it ran.
	provided *domain.RouterGate
	err      error
	checked  bool
}

func (r *routerConfigFlags) register(fs *flag.FlagSet) {
	fs.Var(&r.files, routerConfigFlag, "the router's configuration, repeatable: PATH (the one EPP's "+
		"EndpointPickerConfig, as deployed, or its ConfigMap), role=prefill:PATH, role=decode:PATH or role=single:PATH "+
		"(a coordinator's role EPPs), coordinator=PATH (the coordinator's configuration), or "+routerConfigRecorded+
		" (no file: what the recording read, every parameter named). Flow control is priced on the gate it gives. "+
		"Each parameter is taken from the recording first, then these files and flags, then the router code's default, "+
		"flagged; every one is named with its source. Not given, the recording's gate or the defaults, flagged")
	fs.Float64Var(&r.threshold, "gate-threshold", 0, "with --router-config, the utilization detector's queueDepthThreshold on the prefill stage; 0 (not given, the default) reads it")
	fs.Float64Var(&r.kvThreshold, "gate-kv-threshold", 0, "with --router-config, the utilization detector's kvCacheUtilThreshold, from 0 to 1; 0 (not given, the default) reads it")
	fs.DurationVar(&r.prefillTTL, "prefill-epp-ttl", 0, "with --router-config, the prefill (or the one) EPP's request TTL, e.g. 60s; 0 (not given, the default) reads it")
	fs.StringVar(&r.form, "gate-form", "", "with --router-config, the gate model's form: a, a', a'', b1, b2 or b3 (docs/plans/engine/router-config-gate.md), "+
		"in place of the one the router's detectors pick; priced where --gate-forms names it")
	fs.Var(&r.forms, "gate-forms", "experimental, unvalidated, with --router-config: price the decode stage's gate by its form where the gate picks "+
		"one of these, repeatable: a, a', a'', b1 (only with its cap provided) or b3, as the SLO analyzer's slo-gate-form-* switches; "+
		"b2, the decode EPP's own queue, is not priced. Not given (the default) prices today's gate")
}

// on reports whether --router-config was given.
func (r *routerConfigFlags) on() bool { return len(r.files) > 0 }

// checkRouterConfig checks the router gate's flags and reads the files once:
// f.router.err is its refusal, a usage error.
func (f *answerFlags) checkRouterConfig() error {
	r := &f.router
	if !r.checked {
		r.checked = true
		r.err = r.check(os.ReadFile)
	}
	return r.err
}

// check refuses a flag out of range or read without --router-config, and
// reads the files, read reading one, into provided with the flags set on
// it.
func (r *routerConfigFlags) check(read func(string) ([]byte, error)) error {
	if !r.on() {
		if r.threshold != 0 || r.kvThreshold != 0 || r.prefillTTL != 0 || r.form != "" || len(r.forms) > 0 {
			return usagef("--gate-threshold, --gate-kv-threshold, --prefill-epp-ttl, --gate-form and --gate-forms are read only with --%s", routerConfigFlag)
		}
		return nil
	}
	switch {
	case !(r.threshold >= 0 && finite(r.threshold)):
		return usagef("--gate-threshold %g, want 0 (not given) or a finite count above 0", r.threshold)
	case !(r.kvThreshold >= 0 && r.kvThreshold <= 1):
		return usagef("--gate-kv-threshold %g, want 0 (not given) or a share up to 1", r.kvThreshold)
	case r.prefillTTL < 0:
		return usagef("--prefill-epp-ttl %s, want 0 (not given) or a duration above 0", r.prefillTTL)
	}
	if err := config.CheckGateForm(r.form); err != nil {
		return usagef("%v", err)
	}
	for _, f := range r.forms {
		if err := config.CheckGateForm(f); err != nil || f == "" || f == domain.GateFormDecodeQueue {
			return usagef("--gate-forms %q, want a, a', a'', b1 or b3 (b2, the decode EPP's own queue, is not priced)", f)
		}
	}
	var files []config.RouterConfigFile
	for _, v := range r.files {
		if v == routerConfigRecorded {
			continue
		}
		file, err := config.ParseRouterConfigFlag(v)
		if err != nil {
			return usagef("--%s %v", routerConfigFlag, err)
		}
		files = append(files, file)
	}
	g, err := config.ProvidedRouterGate(files, read)
	if err != nil {
		return usagef("%v", err)
	}
	g = config.RouterGateOverrides{PrefillTTLSeconds: r.prefillTTL.Seconds(), Threshold: r.threshold, KVThreshold: r.kvThreshold, Form: r.form}.Apply(g)
	r.provided = &g
	return nil
}

// routerFlags are the flags routerConfigFlags reads, as flagsOutside names
// them.
var routerFlags = []string{routerConfigFlag, "gate-threshold", "gate-kv-threshold", "prefill-epp-ttl", "gate-form", "gate-forms"}

// routerStatedOutside is the router's flags f states, as
// routerConfigFlags.statedOutside reads them. The files are read first if
// no check did: a configuration that does not read states every flag
// given, as it did before the gate was compared.
func (f *answerFlags) routerStatedOutside(recorded *domain.RouterGate) []string {
	if f.router.on() && f.checkRouterConfig() != nil {
		return routerFlags
	}
	return f.router.statedOutside(recorded)
}

// statedOutside is the router's flags that state an input the validation
// runs did not price, by name, read from the fields, which serve sets as
// the CLI's parse does. --gate-form and --gate-forms are stated whenever
// given. --router-config and its single-parameter flags are stated, each
// where given, only where the gate they give moves a value flow control is
// priced on (slo.GateFlowControl) from the one the answer reads without
// them: the recording's, else the router's defaults. The validation runs
// were priced at those defaults, so a file that writes them out, as a
// client's deployed configuration may, prices what the runs priced and
// states nothing; a stricter threshold or a concurrency cap does.
func (r *routerConfigFlags) statedOutside(recorded *domain.RouterGate) []string {
	var out []string
	if r.movesGate(recorded) {
		out = append(out, routerConfigFlag)
		for _, p := range []struct {
			name  string
			given bool
		}{{"gate-threshold", r.threshold != 0}, {"gate-kv-threshold", r.kvThreshold != 0}, {"prefill-epp-ttl", r.prefillTTL != 0}} {
			if p.given {
				out = append(out, p.name)
			}
		}
	}
	if r.form != "" {
		out = append(out, "gate-form")
	}
	if len(r.forms) > 0 {
		out = append(out, "gate-forms")
	}
	return out
}

// movesGate reports whether the files and flags given move a value flow
// control is priced on from the gate the answer reads without them.
func (r *routerConfigFlags) movesGate(recorded *domain.RouterGate) bool {
	if !r.on() {
		return false
	}
	on := whatif.FlowControl{State: whatif.FlowControlOn}
	without := (&routerConfigFlags{}).flowControlRead(recorded)
	return slo.GateFlowControl(on, r.flowControlRead(recorded)) != slo.GateFlowControl(on, without)
}

// read is the router's gate as recorded (nil for a recording that holds
// none), filled from what was provided, without the router code's
// defaults; nil where neither gives anything.
func (r *routerConfigFlags) read(recorded *domain.RouterGate) *domain.RouterGate {
	if recorded == nil && r.provided == nil {
		return nil
	}
	var g domain.RouterGate
	if recorded != nil {
		g = recorded.Fill(domain.RouterGate{}) // a copy: the state's gate is not changed
	}
	if r.provided != nil {
		g = g.Fill(*r.provided)
	}
	// A TTL a file leaves unset is the default of the version the recording
	// read; with none read, WithDefaults names the pinned release's.
	for i := range g.EPPs {
		g.EPPs[i].ResolveVersionDefaults(domain.ParamProvided)
	}
	return &g
}

// gate is the router's gate the answer reads (read), then the router
// code's defaults.
func (r *routerConfigFlags) gate(recorded *domain.RouterGate) domain.RouterGate {
	var g domain.RouterGate
	if rd := r.read(recorded); rd != nil {
		g = *rd
	}
	return g.WithDefaults()
}

// flowControlRead is the gate flow control is priced on, on every answer:
// the recording's, then the files and flags, then the defaults, Assumed
// saying why (domain.RouterGate.FlowControlRead).
func (r *routerConfigFlags) flowControlRead(recorded *domain.RouterGate) domain.FlowControlRead {
	return r.read(recorded).FlowControlRead()
}

// routerParams is the gate's parameters as the inputs document carries
// them, each with its source, on every answer: a parameter neither the
// recording nor a file gave is the router's default, source default.
func (r *routerConfigFlags) routerParams(recorded *domain.RouterGate) []whatifapi.RouterParam {
	g := r.gate(recorded)
	lines := g.Lines()
	if len(lines) == 0 {
		return nil
	}
	out := make([]whatifapi.RouterParam, 0, len(lines))
	for _, l := range lines {
		out = append(out, whatifapi.RouterParam{Role: l.Role, Stage: l.Stage, Detector: l.Detector, Param: l.Param,
			Value: l.Value, Source: string(l.FromSource), SourceWords: l.Source})
	}
	return out
}

// gateForms sets pf's decode-stage gate to the form the gate picks, where
// --gate-forms names it, and says which on pf's assumed lines.
func (r *routerConfigFlags) gateForms(pf *pricedFleet, recorded *domain.RouterGate) {
	if !r.on() || len(r.forms) == 0 {
		return
	}
	g := r.gate(recorded)
	flow, pick := slo.GateFormFlow(pf.fleet.FlowControl, &g, r.forms)
	if pick == nil {
		return
	}
	pf.fleet.FlowControl = flow
	words := "read"
	if pick.Assumed {
		words = "assumed, its onset banded"
	}
	pf.assume("decode gate priced as form %s (%s, %s: %s; --gate-forms)", pick.Form.Value, words, pick.Form.SourceWords(), pick.Form.Note)
}

// assumeGate names every parameter of the gate with its source on pf's
// assumed lines, with --router-config.
func (r *routerConfigFlags) assumeGate(pf *pricedFleet, recorded *domain.RouterGate) {
	if !r.on() {
		return
	}
	g := r.gate(recorded)
	for _, l := range g.Lines() {
		pf.assume("%s (--%s)", l.Words(), routerConfigFlag)
	}
}
