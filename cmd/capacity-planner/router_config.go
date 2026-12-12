package main

import (
	"flag"
	"os"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// routerConfigFlag is --router-config: the planner's switch for the
// router's own gate (slo.SwitchRouterConfig), and the files it is given.
const routerConfigFlag = "router-config"

// routerConfigRecorded is the --router-config value that turns the gate on
// with no file: what the recording read alone, then the router's defaults.
const routerConfigRecorded = "recorded"

// routerConfigFlags are --router-config and its single-parameter flags.
// Set, the TTFT answer reads the router's gate as slo.SwitchRouterConfig
// does: what the recording's router series and its configuration in the
// cluster read (learnreplay.State.RouterGate), then the files and flags
// given, then the router code's defaults, flagged
// (domain.RouterGate.Fill, WithDefaults). Today the gate feeds the decode
// EPP's queue (--decode-queue) and names every parameter with its source on
// the assumed lines; the gate forms read the rest.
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
	fs.Var(&r.files, routerConfigFlag, "experimental, unvalidated: read the router's own gate, repeatable: PATH (the one EPP's "+
		"EndpointPickerConfig, as deployed), role=prefill:PATH, role=decode:PATH or role=single:PATH (a coordinator's role EPPs), "+
		"coordinator=PATH (the coordinator's configuration), or "+routerConfigRecorded+" (no file: what the recording read). "+
		"Each parameter is taken from the router's series first, then its configuration in the cluster, then these files and "+
		"flags, then the router code's default, flagged; every one is named with its source. --decode-queue takes its cap and TTL from it")
	fs.Float64Var(&r.threshold, "gate-threshold", 0, "with --router-config, the score gate's queueDepthThreshold on the EPP that gates decode; 0 (not given, the default) reads it")
	fs.Float64Var(&r.kvThreshold, "gate-kv-threshold", 0, "with --router-config, the score gate's kvCacheUtilThreshold, from 0 to 1; 0 (not given, the default) reads it")
	fs.DurationVar(&r.prefillTTL, "prefill-epp-ttl", 0, "with --router-config, the prefill (or the one) EPP's request TTL, e.g. 60s; 0 (not given, the default) reads it")
	fs.StringVar(&r.form, "gate-form", "", "with --router-config, the gate model's form: a, a', a'', b1, b2 or b3 (docs/plans/engine/router-config-gate.md), "+
		"in place of the one the router's detectors pick; priced where --gate-forms names it")
	fs.Var(&r.forms, "gate-forms", "experimental, unvalidated, with --router-config: price the decode stage's gate by its form where the gate picks "+
		"one of these, repeatable: a, a', a'', b1 (only with its cap provided) or b3, as the SLO analyzer's slo-gate-form-* switches; "+
		"b2 is --decode-queue. Not given (the default) prices today's gate")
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
			return usagef("--gate-forms %q, want a, a', a'', b1 or b3 (b2 is --decode-queue)", f)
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

// gate is the router's gate the answer reads: recorded (nil for a
// recording that holds none), filled from what was provided, then from the
// router code's defaults.
func (r *routerConfigFlags) gate(recorded *domain.RouterGate) domain.RouterGate {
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
	return g.WithDefaults()
}

// routerParams is the gate's parameters as the inputs document carries
// them, each with its source; nil with --router-config off.
func (r *routerConfigFlags) routerParams(recorded *domain.RouterGate) []whatifapi.RouterParam {
	if !r.on() {
		return nil
	}
	g := r.gate(recorded)
	var out []whatifapi.RouterParam
	for _, l := range g.Lines() {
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
