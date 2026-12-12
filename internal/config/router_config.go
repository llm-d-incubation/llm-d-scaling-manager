package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The llm-d router's plugin types the gate reader knows
// (pkg/epp/framework/plugins/flowcontrol/saturationdetector at v1.0.0).
const (
	utilizationDetectorType  = "utilization-detector"
	concurrencyDetectorType  = "concurrency-detector"
	maxSaturationDetector    = "max-saturation-detector"
	inFlightLoadProducerType = "inflight-load-producer"
	disaggProfileHandlerType = "disagg-profile-handler"
	eppConfigKind            = "EndpointPickerConfig"
)

// eppConfig is the part of the router's EndpointPickerConfig the gate
// reads. It is the same in llm-d.ai/v1 and v1alpha1, and in the older
// inference.networking.x-k8s.io/v1alpha1, whose deprecated top-level
// saturationDetector is read where flowControl's is not set. Every other
// field is ignored.
type eppConfig struct {
	APIVersion   string         `json:"apiVersion"`
	Kind         string         `json:"kind"`
	FeatureGates []string       `json:"featureGates"`
	Plugins      []pluginSpec   `json:"plugins"`
	FlowControl  *flowControl   `json:"flowControl"`
	Saturation   *legacyDetSpec `json:"saturationDetector"`
}

type pluginSpec struct {
	Name       string          `json:"name"`
	Type       string          `json:"type"`
	Parameters json.RawMessage `json:"parameters"`
}

type flowControl struct {
	DefaultRequestTTL   string         `json:"defaultRequestTTL"`
	NoEndpointTTL       string         `json:"noEndpointRequestTTL"`
	DefaultPriorityBand *priorityBand  `json:"defaultPriorityBand"`
	PriorityBands       []priorityBand `json:"priorityBands"`
	SaturationDetector  *legacyDetSpec `json:"saturationDetector"`
}

type priorityBand struct {
	Priority          int    `json:"priority"`
	DefaultRequestTTL string `json:"defaultRequestTTL"`
}

// legacyDetSpec is a saturationDetector reference (pluginRef), or, in the
// oldest configurations, the utilization detector's thresholds in place.
type legacyDetSpec struct {
	PluginRef string `json:"pluginRef"`
	utilizationParams
}

type utilizationParams struct {
	QueueDepthThreshold      *float64 `json:"queueDepthThreshold"`
	KVCacheUtilThreshold     *float64 `json:"kvCacheUtilThreshold"`
	Headroom                 *float64 `json:"headroom"`
	InFlightLoadProducerName string   `json:"inFlightLoadProducerName"`
}

type concurrencyParams struct {
	MaxConcurrency           *float64        `json:"maxConcurrency"`
	MaxTokenConcurrency      *float64        `json:"maxTokenConcurrency"`
	Headroom                 *float64        `json:"headroom"`
	ConcurrencyMode          string          `json:"concurrencyMode"`
	InFlightLoadProducerName string          `json:"inFlightLoadProducerName"`
	EndpointOverrides        json.RawMessage `json:"endpointOverrides"`
}

type compositeParams struct {
	Detectors []string            `json:"detectors"`
	Stages    map[string][]string `json:"stages"`
}

// ParseEPPConfig is the gate an EPP of role runs, read from its
// EndpointPickerConfig as deployed (a ConfigMap's key, --config-text, or a
// file given to the planner), every value with source: the saturation
// detector flowControl names, or the router's default utilization detector
// where it names none; under a max-saturation-detector each child on the
// stages it is scoped to; and the request TTL. A field the configuration
// leaves unset reads as the router's default for it, with the same source
// and a note that says so: the router applies that value. A plugin the
// reader does not know is ignored and named in the gate's notes, as is a
// detector it cannot place. An error is a document that is not YAML or not
// an EndpointPickerConfig; nothing else is.
func ParseEPPConfig(data []byte, role string, source domain.ParamSource) (domain.EPPGate, error) {
	var doc eppConfig
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return domain.EPPGate{}, fmt.Errorf("the EPP configuration is not YAML: %w", err)
	}
	if doc.Kind != eppConfigKind {
		return domain.EPPGate{}, fmt.Errorf("the EPP configuration's kind is %q, want %s", doc.Kind, eppConfigKind)
	}
	out := domain.EPPGate{Role: role}
	unset := func(what string) string { return what + " not set: the router's default" }
	if !slices.Contains(doc.FeatureGates, "flowControl") {
		out.Notes = append(out.Notes, "the flowControl feature gate is not on: the EPP holds no request before dispatch")
	}

	byName := make(map[string]pluginSpec, len(doc.Plugins))
	for _, p := range doc.Plugins {
		name := p.Name
		if name == "" {
			name = p.Type
		}
		byName[name] = p
	}
	// The detector flowControl names, the deprecated top-level one where it
	// names none, and the router's default utilization detector otherwise.
	ref, inline := utilizationDetectorType, (*utilizationParams)(nil)
	for _, d := range []*legacyDetSpec{flowControlDetector(doc.FlowControl), doc.Saturation} {
		if d == nil {
			continue
		}
		if d.PluginRef != "" {
			ref = d.PluginRef
		} else if d.QueueDepthThreshold != nil || d.KVCacheUtilThreshold != nil || d.Headroom != nil {
			inline = &d.utilizationParams
		}
		break
	}
	if inline != nil {
		out.Stages = append(out.Stages, utilizationStage("", utilizationDetectorType, *inline, byName, source, unset))
	} else {
		stages, notes := detectorStages(ref, "", byName, source, unset, 0)
		out.Stages, out.Notes = append(out.Stages, stages...), append(out.Notes, notes...)
	}

	// An unset TTL is the router's default for its version, which this
	// document does not say: left unknown, noted, for the version read
	// beside it (domain.EPPGate.ResolveVersionDefaults, WithDefaults).
	out.TTLSeconds = domain.Param[float64]{Note: domain.TTLUnsetNote}
	if fc := doc.FlowControl; fc != nil && fc.DefaultRequestTTL != "" {
		d, err := time.ParseDuration(fc.DefaultRequestTTL)
		if err != nil || d < 0 {
			out.Notes = append(out.Notes, fmt.Sprintf("flowControl.defaultRequestTTL %q is not a duration: the router's default for its version applies", fc.DefaultRequestTTL))
		} else {
			out.TTLSeconds = domain.Param[float64]{Value: d.Seconds(), Source: source}
			if d == 0 {
				out.TTLSeconds.Note = "0s: eviction off"
			}
		}
	}
	// Unset, the no-endpoint TTL follows defaultRequestTTL, the version's
	// default where that is unset too (controller/config.go:134-140 at
	// v1.0.0).
	out.NoEndpointTTLSeconds = out.TTLSeconds
	if out.TTLSeconds.Known() {
		out.NoEndpointTTLSeconds.Note = "noEndpointRequestTTL not set: defaultRequestTTL"
	}
	if fc := doc.FlowControl; fc != nil && fc.NoEndpointTTL != "" {
		if d, err := time.ParseDuration(fc.NoEndpointTTL); err == nil && d >= 0 {
			out.NoEndpointTTLSeconds = domain.Param[float64]{Value: d.Seconds(), Source: source}
		} else {
			out.Notes = append(out.Notes, fmt.Sprintf("flowControl.noEndpointRequestTTL %q is not a duration", fc.NoEndpointTTL))
		}
	}
	if fc := doc.FlowControl; fc != nil {
		for _, b := range fc.PriorityBands {
			if b.DefaultRequestTTL != "" {
				out.Notes = append(out.Notes, fmt.Sprintf("priority band %d sets its own defaultRequestTTL %s", b.Priority, b.DefaultRequestTTL))
			}
		}
		if b := fc.DefaultPriorityBand; b != nil && b.DefaultRequestTTL != "" {
			out.Notes = append(out.Notes, "the default priority band sets its own defaultRequestTTL "+b.DefaultRequestTTL)
		}
	}
	for _, p := range doc.Plugins {
		if p.Type == disaggProfileHandlerType {
			out.Notes = append(out.Notes, "a prefill/decode profile handler runs in this EPP ("+disaggProfileHandlerType+")")
		}
	}
	return out, nil
}

// flowControlDetector is fc's saturationDetector, nil for none.
func flowControlDetector(fc *flowControl) *legacyDetSpec {
	if fc == nil {
		return nil
	}
	return fc.SaturationDetector
}

// maxCompositeDepth bounds a composite of composites.
const maxCompositeDepth = 4

// detectorStages is the stages the detector plugin ref gates, on stage
// ("" every stage): itself for a utilization or concurrency detector, each
// child on its stages for a max-saturation-detector. The router's default
// detector is registered with its defaults when the configuration does not
// define it.
func detectorStages(ref, stage string, byName map[string]pluginSpec, source domain.ParamSource,
	unset func(string) string, depth int) ([]domain.GateStage, []string) {
	p, ok := byName[ref]
	if !ok {
		if ref == utilizationDetectorType {
			return []domain.GateStage{utilizationStage(stage, ref, utilizationParams{}, byName, source, unset)}, nil
		}
		return []domain.GateStage{unknownStage(stage, ref, source)},
			[]string{fmt.Sprintf("the saturation detector %q is not defined in plugins", ref)}
	}
	switch p.Type {
	case utilizationDetectorType:
		var u utilizationParams
		if err := decodeParams(p.Parameters, &u); err != nil {
			return []domain.GateStage{unknownStage(stage, ref, source)}, []string{fmt.Sprintf("detector %s: %v", ref, err)}
		}
		return []domain.GateStage{utilizationStage(stage, ref, u, byName, source, unset)}, nil
	case concurrencyDetectorType:
		var c concurrencyParams
		if err := decodeParams(p.Parameters, &c); err != nil {
			return []domain.GateStage{unknownStage(stage, ref, source)}, []string{fmt.Sprintf("detector %s: %v", ref, err)}
		}
		s, notes := concurrencyStage(stage, ref, c, byName, source, unset)
		return []domain.GateStage{s}, notes
	case maxSaturationDetector:
		var c compositeParams
		if err := decodeParams(p.Parameters, &c); err != nil || depth >= maxCompositeDepth {
			return []domain.GateStage{unknownStage(stage, ref, source)}, []string{fmt.Sprintf("composite detector %s not read", ref)}
		}
		var out []domain.GateStage
		var notes []string
		for _, child := range c.Detectors {
			scoped := c.Stages[child]
			if len(scoped) == 0 {
				scoped = []string{stage}
			}
			for _, st := range scoped {
				if stage != "" && st != stage {
					continue
				}
				s, n := detectorStages(child, st, byName, source, unset, depth+1)
				out, notes = append(out, s...), append(notes, n...)
			}
		}
		return out, notes
	}
	return []domain.GateStage{unknownStage(stage, ref, source)},
		[]string{fmt.Sprintf("the saturation detector %s is a %s, which the gate reader does not know", ref, p.Type)}
}

func decodeParams(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("parameters not read: %w", err)
	}
	return nil
}

// producerResolves says the in-flight producer a detector names (name, ""
// for the default one) is defined in the configuration.
func producerResolves(name string, byName map[string]pluginSpec) bool {
	if name == "" {
		name = inFlightLoadProducerType
	}
	p, ok := byName[name]
	return ok && p.Type == inFlightLoadProducerType
}

func utilizationStage(stage, name string, u utilizationParams, byName map[string]pluginSpec,
	source domain.ParamSource, unset func(string) string) domain.GateStage {
	credit := producerResolves(u.InFlightLoadProducerName, byName)
	feed := domain.FeedEngineQueue
	creditNote := ""
	if !credit {
		creditNote = "no in-flight producer in this config: the waiting queue alone"
		if u.InFlightLoadProducerName != "" {
			creditNote = fmt.Sprintf("the in-flight producer %q is not in this config: the waiting queue alone", u.InFlightLoadProducerName)
		}
	}
	return domain.GateStage{
		Stage: stage, Name: name, Feed: feed,
		Detector: domain.Param[string]{Value: domain.DetectorUtilization, Source: source},
		Cap:      optional(u.QueueDepthThreshold, domain.DefaultGateQueueDepth, source, unset("queueDepthThreshold")),
		KV:       optional(u.KVCacheUtilThreshold, domain.DefaultGateKVThreshold, source, unset("kvCacheUtilThreshold")),
		Headroom: optional(u.Headroom, domain.DefaultGateHeadroom, source, unset("headroom")),
		Credit:   domain.Param[bool]{Value: credit, Source: source, Note: creditNote},
	}
}

func concurrencyStage(stage, name string, c concurrencyParams, byName map[string]pluginSpec,
	source domain.ParamSource, unset func(string) string) (domain.GateStage, []string) {
	var notes []string
	feed := domain.FeedOwnInFlight
	if !producerResolves(c.InFlightLoadProducerName, byName) {
		feed = domain.FeedUnresolved
	}
	mode := domain.Param[string]{Value: domain.ModeRequests, Source: source, Note: unset("concurrencyMode")}
	if c.ConcurrencyMode != "" {
		mode = domain.Param[string]{Value: c.ConcurrencyMode, Source: source}
	}
	switch mode.Value {
	case domain.ModeRequests, domain.ModeTokens, domain.ModeHybrid:
	default:
		notes = append(notes, fmt.Sprintf("detector %s: concurrencyMode %q is not one the reader knows", name, mode.Value))
	}
	if len(c.EndpointOverrides) > 0 && string(c.EndpointOverrides) != "null" {
		notes = append(notes, fmt.Sprintf("detector %s sets endpointOverrides: some endpoints' caps differ from maxConcurrency", name))
	}
	capParam := optional(c.MaxConcurrency, domain.DefaultGateConcurrency, source, unset("maxConcurrency"))
	if mode.Value == domain.ModeTokens {
		capParam.Note = strings.TrimPrefix(capParam.Note+"; ", "; ") + "tokens mode: the cap is maxTokenConcurrency, not counted here"
	}
	return domain.GateStage{
		Stage: stage, Name: name, Feed: feed,
		Detector: domain.Param[string]{Value: domain.DetectorConcurrency, Source: source},
		Cap:      capParam,
		TokenCap: optional(c.MaxTokenConcurrency, domain.DefaultGateTokenConcurrency, source, unset("maxTokenConcurrency")),
		Headroom: optional(c.Headroom, domain.DefaultGateHeadroom, source, unset("headroom")),
		Mode:     mode,
	}, notes
}

func unknownStage(stage, name string, source domain.ParamSource) domain.GateStage {
	return domain.GateStage{Stage: stage, Name: name, Detector: domain.Param[string]{Value: domain.DetectorUnknown, Source: source}}
}

// optional is v from source, or the router's default def from source with
// note where the configuration leaves it unset.
func optional(v *float64, def float64, source domain.ParamSource, note string) domain.Param[float64] {
	if v == nil {
		return domain.Param[float64]{Value: def, Source: source, Note: note}
	}
	return domain.Param[float64]{Value: *v, Source: source}
}

// coordinatorConfig is the part of the coordinator's configuration the
// gate reads: its pipeline's step types.
type coordinatorConfig struct {
	Pipeline *struct {
		Steps []struct {
			Type string `json:"type"`
		} `json:"steps"`
	} `json:"pipeline"`
}

// ParseCoordinatorConfig is the coordinator a configuration describes, as
// deployed (its --config file's ConfigMap key, or a file given to the
// planner): its pipeline's step types. It carries no gate of its own
// (llm-d-router v1.0.0): the gates are its EPPs'. An error is a document
// that is not YAML or has no pipeline.
func ParseCoordinatorConfig(data []byte) (domain.CoordinatorGate, error) {
	var doc coordinatorConfig
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return domain.CoordinatorGate{}, fmt.Errorf("the coordinator configuration is not YAML: %w", err)
	}
	if doc.Pipeline == nil || len(doc.Pipeline.Steps) == 0 {
		return domain.CoordinatorGate{}, errors.New("the coordinator configuration has no pipeline steps")
	}
	out := domain.CoordinatorGate{Read: domain.ConfigRead{Outcome: domain.ReadOK}, Steps: []string{}}
	for _, s := range doc.Pipeline.Steps {
		out.Steps = append(out.Steps, s.Type)
	}
	return out, nil
}

// RouterConfigFile is one --router-config entry: an EPP configuration for
// a role, or the coordinator's.
type RouterConfigFile struct {
	// Role is the EPP's role (domain.RouterRoleSingle, RolePrefill,
	// RoleDecode); empty for the coordinator's.
	Role string
	// Coordinator says the file is the coordinator's configuration.
	Coordinator bool
	Path        string
}

// ParseRouterConfigFlag reads one --router-config value: PATH (the one EPP
// of a single-EPP layout), role=prefill:PATH, role=decode:PATH,
// role=single:PATH, or coordinator=PATH.
func ParseRouterConfigFlag(v string) (RouterConfigFile, error) {
	switch {
	case strings.HasPrefix(v, "coordinator="):
		p := strings.TrimPrefix(v, "coordinator=")
		if p == "" {
			return RouterConfigFile{}, errors.New("coordinator= names no file")
		}
		return RouterConfigFile{Coordinator: true, Path: p}, nil
	case strings.HasPrefix(v, "role="):
		rest := strings.TrimPrefix(v, "role=")
		role, path, ok := strings.Cut(rest, ":")
		if !ok || path == "" {
			return RouterConfigFile{}, fmt.Errorf("%q: want role=prefill|decode|single:PATH", v)
		}
		switch role {
		case domain.RolePrefill, domain.RoleDecode, domain.RouterRoleSingle:
		default:
			return RouterConfigFile{}, fmt.Errorf("%q: role %q, want prefill, decode or single", v, role)
		}
		return RouterConfigFile{Role: role, Path: path}, nil
	case v == "":
		return RouterConfigFile{}, errors.New("an empty --router-config")
	}
	return RouterConfigFile{Role: domain.RouterRoleSingle, Path: v}, nil
}

// ProvidedRouterGate is the gate the --router-config files give, every value
// source domain.ParamProvided. A file is the configuration, or the ConfigMap
// that holds it as kubectl get -o yaml writes it: one EPP per role file, the coordinator's
// steps, and the layout the roles imply (role EPPs behind a coordinator, or
// one EPP, with a prefill/decode profile handler or without). read reads a
// file. Two files for one role, or a file that does not parse, is an error.
func ProvidedRouterGate(files []RouterConfigFile, read func(path string) ([]byte, error)) (domain.RouterGate, error) {
	var g domain.RouterGate
	if len(files) == 0 {
		return g, nil
	}
	seen := map[string]bool{}
	pd := false
	for _, f := range files {
		key := f.Role
		if f.Coordinator {
			key = "coordinator"
		}
		if seen[key] {
			return domain.RouterGate{}, fmt.Errorf("--router-config: two files for %s", key)
		}
		seen[key] = true
		data, err := read(f.Path)
		if err != nil {
			return domain.RouterGate{}, fmt.Errorf("--router-config %s: %w", f.Path, err)
		}
		what, holds := eppConfigKind, isEPPConfig
		if f.Coordinator {
			what, holds = "coordinator configuration", isCoordinatorConfig
		}
		if data, err = fromConfigMap(data, what, holds); err != nil {
			return domain.RouterGate{}, fmt.Errorf("--router-config %s: %w", f.Path, err)
		}
		if f.Coordinator {
			c, err := ParseCoordinatorConfig(data)
			if err != nil {
				return domain.RouterGate{}, fmt.Errorf("--router-config %s: %w", f.Path, err)
			}
			g.Coordinator = &c
			continue
		}
		e, err := ParseEPPConfig(data, f.Role, domain.ParamProvided)
		if err != nil {
			return domain.RouterGate{}, fmt.Errorf("--router-config %s: %w", f.Path, err)
		}
		e.Read = domain.ConfigRead{Outcome: domain.ReadOK}
		for _, n := range e.Notes {
			pd = pd || strings.Contains(n, disaggProfileHandlerType)
		}
		g.EPPs = append(g.EPPs, e)
	}
	layout := domain.RouterLayoutSingle
	switch {
	case seen[domain.RolePrefill] || seen[domain.RoleDecode]:
		layout = domain.RouterLayoutCoordinated
	case seen["coordinator"]:
		layout = domain.RouterLayoutCoordinatedOneEPP
	case pd:
		layout = domain.RouterLayoutSingleSidecar
	}
	g.Layout = domain.Param[string]{Value: layout, Source: domain.ParamProvided}
	return g, nil
}

// RouterGateOverrides are the single-parameter flags beside
// --router-config: each 0 or "" is not given.
type RouterGateOverrides struct {
	// DecodeCap and DecodeTTLSeconds are --decode-epp-cap and
	// --decode-epp-ttl: the decode EPP's concurrency cap a decode endpoint
	// and its request TTL.
	DecodeCap, DecodeTTLSeconds float64
	// PrefillTTLSeconds is --prefill-epp-ttl: the prefill (or the single)
	// EPP's request TTL.
	PrefillTTLSeconds float64
	// Threshold and KVThreshold are --gate-threshold and
	// --gate-kv-threshold: the score gate's queueDepthThreshold and
	// kvCacheUtilThreshold on the EPP that gates decode.
	Threshold, KVThreshold float64
	// Form is --gate-form.
	Form string
}

// CheckGateForm refuses a --gate-form the model does not name.
func CheckGateForm(form string) error {
	if form == "" || slices.Contains(domain.GateForms, form) {
		return nil
	}
	return fmt.Errorf("--gate-form %q, want one of %s", form, strings.Join(domain.GateForms, ", "))
}

// Apply is the provided gate g (ProvidedRouterGate) with the overrides o
// gives set on it, source domain.ParamProvided, each on the EPP it names,
// an EPP added where g has none for the role: a flag beats the file beside
// it, and both come after what the router's metrics and its configuration
// in the cluster read (domain.RouterGate.Fill). g is not changed.
func (o RouterGateOverrides) Apply(g domain.RouterGate) domain.RouterGate {
	out := g.Fill(domain.RouterGate{})
	provided := func(v float64, flag string) domain.Param[float64] {
		return domain.Param[float64]{Value: v, Source: domain.ParamProvided, Note: flag}
	}
	epp := func(role string) *domain.EPPGate {
		if e := out.EPP(role); e != nil {
			return e
		}
		out.EPPs = append(out.EPPs, domain.EPPGate{Role: role})
		return &out.EPPs[len(out.EPPs)-1]
	}
	gateStage := func(e *domain.EPPGate, detector, stage string) *domain.GateStage {
		for i := range e.Stages {
			s := &e.Stages[i]
			if s.Detector.Value == detector && (s.Stage == "" || s.Stage == stage) {
				return s
			}
		}
		e.Stages = append(e.Stages, domain.GateStage{Stage: stage, Name: detector + "-detector",
			Detector: domain.Param[string]{Value: detector, Source: domain.ParamProvided}})
		return &e.Stages[len(e.Stages)-1]
	}
	if o.DecodeCap > 0 || o.DecodeTTLSeconds > 0 {
		e := epp(domain.RoleDecode)
		if o.DecodeTTLSeconds > 0 {
			e.TTLSeconds = provided(o.DecodeTTLSeconds, "--decode-epp-ttl")
		}
		if o.DecodeCap > 0 {
			s := gateStage(e, domain.DetectorConcurrency, domain.RoleDecode)
			s.Cap = provided(o.DecodeCap, "--decode-epp-cap")
			if !s.Mode.Known() {
				s.Mode = domain.Param[string]{Value: domain.ModeRequests, Source: domain.ParamProvided, Note: "--decode-epp-cap"}
			}
		}
	}
	if o.PrefillTTLSeconds > 0 {
		role := domain.RolePrefill
		if out.EPP(role) == nil && out.EPP(domain.RoleDecode) == nil {
			role = domain.RouterRoleSingle
		}
		epp(role).TTLSeconds = provided(o.PrefillTTLSeconds, "--prefill-epp-ttl")
	}
	if o.Threshold > 0 || o.KVThreshold > 0 {
		role := domain.RouterRoleSingle
		if out.EPP(role) == nil && out.EPP(domain.RolePrefill) != nil {
			role = domain.RolePrefill
		}
		// The utilization detector that holds prefill: the one flow control
		// prices (domain.RouterGate.FlowControlRead).
		s := gateStage(epp(role), domain.DetectorUtilization, domain.RolePrefill)
		if o.Threshold > 0 {
			s.Cap = provided(o.Threshold, "--gate-threshold")
		}
		if o.KVThreshold > 0 {
			s.KV = provided(o.KVThreshold, "--gate-kv-threshold")
		}
	}
	if o.Form != "" {
		out.Form = domain.Param[string]{Value: o.Form, Source: domain.ParamProvided, Note: "--gate-form"}
	}
	return out
}
