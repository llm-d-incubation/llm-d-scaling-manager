package domain

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// RouterGate is the router's own gate as the TTFT model needs it: the
// layout, and per EPP role its version, its request TTL and, per stage, the
// saturation detector that gates dispatch with its parameters. Every
// parameter carries where it was read (Param.Source), so a reader can say
// which figure came from the router and which is a default.
//
// The collector fills it from the router's metrics first, then from the
// router's configuration read through the Kubernetes API (Fill); the
// planner adds the configuration it was given (--router-config), and a
// consumer then fills what is still unknown with the upstream defaults
// (WithDefaults). A recording carries it as the collector read it, without
// defaults, so the planner sees what the controller saw; a recording made
// before it existed reads as nil, which is unknown.
//
// The router exports no metric for its TTL or its thresholds (llm-d-router
// v1.0.0 and v1.1.0); v1.1.0's flow_control_detector_capacity carries a
// concurrency detector's cap summed over the endpoints it evaluated.
type RouterGate struct {
	// Layout is one of the RouterLayout values.
	Layout Param[string]
	// Form is the gate model's form, only ever provided (--gate-form) until
	// the forms are priced; empty and unknown otherwise.
	Form Param[string]
	// EPPs is one entry per EPP role: RouterRoleSingle for one EPP serving
	// every phase, RolePrefill and RoleDecode for a coordinator's role EPPs.
	EPPs []EPPGate
	// Coordinator is the coordinator in front of the EPPs; nil where none
	// was seen.
	Coordinator *CoordinatorGate
	// Notes is what the reading could not place, one line each: an unknown
	// plugin, a series that names no known stage.
	Notes []string
}

// The router layouts (Layout).
const (
	// RouterLayoutSingle is one EPP and no prefill/decode split.
	RouterLayoutSingle = "single"
	// RouterLayoutSingleSidecar is one EPP that runs a prefill/decode
	// profile handler, with the routing sidecar on the decode pods.
	RouterLayoutSingleSidecar = "single-sidecar"
	// RouterLayoutCoordinated is a coordinator in front of one EPP per role.
	RouterLayoutCoordinated = "coordinated"
	// RouterLayoutCoordinatedOneEPP is a coordinator in front of one EPP
	// that serves every phase.
	RouterLayoutCoordinatedOneEPP = "coordinated-one-epp"
	// RouterLayoutUnknown is the layout nothing read.
	RouterLayoutUnknown = "unknown"
)

// RouterRoleSingle is the role of an EPP that serves every phase.
const RouterRoleSingle = "single"

// The detector types (GateStage.Detector), by the router's plugin type.
const (
	// DetectorUtilization is utilization-detector: an endpoint's waiting
	// queue against queueDepthThreshold and its KV use against
	// kvCacheUtilThreshold.
	DetectorUtilization = "utilization"
	// DetectorConcurrency is concurrency-detector: the requests in flight
	// to an endpoint against maxConcurrency.
	DetectorConcurrency = "concurrency"
	// DetectorUnknown is a detector plugin of a type the reader does not
	// know.
	DetectorUnknown = "unknown"
)

// The feeds a detector counts (GateStage.Feed).
const (
	// FeedEngineQueue is the engines' scraped waiting queue and KV use (a
	// utilization detector).
	FeedEngineQueue = "engine queue"
	// FeedOwnInFlight is the EPP's own in-flight producer.
	FeedOwnInFlight = "own in-flight"
	// FeedUnresolved is an in-flight producer the detector names and the
	// EPP's configuration does not hold: a peer router's feed, or none.
	FeedUnresolved = "named producer not in this config"
)

// The concurrency detector's modes (GateStage.Mode).
const (
	ModeRequests = "requests"
	ModeTokens   = "tokens"
	ModeHybrid   = "hybrid"
)

// The router code's own defaults for a key its configuration omits, at the
// pinned release (llm-d-router v1.0.0, deploy/install-epp.sh
// LLM_D_ROUTER_VERSION). They are the only gate figures this code holds:
// every other value is read from the router's series or its configuration,
// or given. Paths are under the router's
// pkg/epp/framework/plugins/flowcontrol/saturationdetector/ unless named.
const (
	// DefaultGateQueueDepth is utilization-detector queueDepthThreshold:
	// utilization/config.go:31 (DefaultQueueDepthThreshold).
	DefaultGateQueueDepth = 5
	// DefaultGateKVThreshold is utilization-detector kvCacheUtilThreshold:
	// utilization/config.go:33 (DefaultKVCacheUtilThreshold).
	DefaultGateKVThreshold = 0.8
	// DefaultGateConcurrency is concurrency-detector maxConcurrency:
	// concurrency/config.go:106 (defaultMaxConcurrency).
	DefaultGateConcurrency = 100
	// DefaultGateTokenConcurrency is concurrency-detector
	// maxTokenConcurrency: concurrency/config.go:112.
	DefaultGateTokenConcurrency = 1000000
	// DefaultGateHeadroom is both detectors' headroom:
	// utilization/config.go:38, concurrency/config.go:108.
	DefaultGateHeadroom = 0
	// DefaultGateTTLSeconds is flowControl.defaultRequestTTL, and
	// noEndpointRequestTTL where neither is set, from llm-d-router v0.10.0
	// on: pkg/epp/flowcontrol/controller/config.go:34 and :39 at v1.0.0
	// (:33 at v0.10.0, :35 at v1.1.0). Before v0.10.0 the router sets none
	// (v0.9.0 controller/config.go:37-38: zero, no TTL, only the request's
	// context ends the wait). RouterDefaultTTLSeconds picks by version.
	DefaultGateTTLSeconds = 60
	// DefaultRouterVersion is the release this repository pins
	// (deploy/install-epp.sh LLM_D_ROUTER_VERSION), whose defaults these
	// are.
	DefaultRouterVersion = "v1.0.0"
	// defaultDetectorTypeWord is the detector the router registers when
	// flowControl names none: pkg/epp/config/loader/defaults.go:290-297.
	defaultDetectorTypeWord = DetectorUtilization
)

// GateForms are the gate model's forms a RouterGate.Form names
// (docs/plans/engine/router-config-gate.md).
var GateForms = []string{"a", "a'", "a''", "b1", "b2", "b3"}

// RouterGateWords is every value a RouterGate's word fields take: layouts,
// roles, detector types, feeds, modes, forms, sources, read outcomes, and
// the verbs and resources of the collector's configuration read
// (collector.CollectRouterGate). An export keeps them as they are; every
// other string of a gate is a name, renamed, or text, redacted.
func RouterGateWords() []string {
	return slices.Concat([]string{
		RouterLayoutSingle, RouterLayoutSingleSidecar, RouterLayoutCoordinated, RouterLayoutCoordinatedOneEPP, RouterLayoutUnknown,
		RouterRoleSingle, RolePrefill, RoleDecode,
		DetectorUtilization, DetectorConcurrency, DetectorUnknown,
		FeedEngineQueue, FeedOwnInFlight, FeedUnresolved,
		ModeRequests, ModeTokens, ModeHybrid,
		string(ParamMetric), string(ParamCluster), string(ParamProvided), string(ParamDefault),
		string(ReadOK), string(ReadForbidden), string(ReadNotFound), string(ReadUnreadable),
		"get", "list", "inferencepools", "services", "pods", "configmaps", "deployments",
	}, GateForms)
}

// firstTTLDefault is the first llm-d-router release whose flow controller
// sets a default request TTL ([major, minor]).
var firstTTLDefault = [2]int{0, 10}

// TTLUnsetNote is the note on a TTL an EndpointPickerConfig leaves unset:
// still unknown, the router's default for its version applies
// (EPPGate.ResolveVersionDefaults, WithDefaults).
const TTLUnsetNote = "defaultRequestTTL not set: the router's default for its version"

// RouterDefaultTTLSeconds is the request TTL llm-d-router release version
// applies where its configuration sets none: DefaultGateTTLSeconds from
// v0.10.0, none (0, eviction off) before; ok is false for a version that
// does not read as vMAJOR.MINOR (a branch build), and note says which.
func RouterDefaultTTLSeconds(version string) (ttl float64, note string, ok bool) {
	mm, ok := majorMinor(version)
	if !ok {
		return 0, "", false
	}
	if mm[0] > firstTTLDefault[0] || (mm[0] == firstTTLDefault[0] && mm[1] >= firstTTLDefault[1]) {
		return DefaultGateTTLSeconds, "the router's default at " + version, true
	}
	return 0, "no default TTL at " + version + " (before v0.10.0): only the request's context ends the wait", true
}

// majorMinor is version's [major, minor], version written vX.Y[.Z][-pre].
func majorMinor(version string) ([2]int, bool) {
	v, ok := strings.CutPrefix(version, "v")
	if !ok {
		return [2]int{}, false
	}
	v, _, _ = strings.Cut(v, "-")
	parts := strings.Split(v, ".")
	if len(parts) < 2 {
		return [2]int{}, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || maj < 0 || minor < 0 {
		return [2]int{}, false
	}
	return [2]int{maj, minor}, true
}

// ResolveVersionDefaults sets a TTL e's configuration left unset
// (TTLUnsetNote) to the default of e's version, from source: the router
// applies it, so it is as read as the configuration. Where e's version is
// not known it is left for WithDefaults.
func (e *EPPGate) ResolveVersionDefaults(source ParamSource) {
	if e.TTLSeconds.Known() || e.TTLSeconds.Note != TTLUnsetNote || !e.Version.Known() {
		return
	}
	ttl, note, ok := RouterDefaultTTLSeconds(e.Version.Value)
	if !ok {
		return
	}
	e.TTLSeconds = Param[float64]{Value: ttl, Source: source, Note: "defaultRequestTTL not set: " + note}
	if !e.NoEndpointTTLSeconds.Known() {
		e.NoEndpointTTLSeconds = Param[float64]{Value: ttl, Source: source, Note: "noEndpointRequestTTL not set: " + note}
	}
}

// ParamSource is where a router gate parameter was read.
type ParamSource string

// The sources, in the order a reader takes them.
const (
	// ParamUnknown is a parameter nothing set yet.
	ParamUnknown ParamSource = ""
	// ParamMetric is read from the router's own series.
	ParamMetric ParamSource = "metric"
	// ParamCluster is read from the router's configuration in the cluster.
	ParamCluster ParamSource = "cluster"
	// ParamProvided is given to the planner (--router-config, a flag).
	ParamProvided ParamSource = "provided"
	// ParamDefault is the upstream default of the router's version, read
	// from nothing: the model prices it on its band, flagged.
	ParamDefault ParamSource = "default"
)

// Param is one router gate parameter with its source.
type Param[T any] struct {
	Value  T
	Source ParamSource
	// Band is the span the model's answer brackets an unread value with;
	// zero where it has none of its own.
	Band ParamBand
	// Note says why the value is what it is, in words: the read that
	// failed before a default ("read forbidden: get configmaps in ns x"),
	// the router's default for a field the configuration leaves unset, a
	// provided value a read one shadowed.
	Note string
}

// ParamBand is a span [Low, High] of a parameter's value.
type ParamBand struct {
	Low, High float64
}

// Known reports whether anything set p.
func (p Param[T]) Known() bool { return p.Source != ParamUnknown }

// Read reports whether p was read or given, not defaulted.
func (p Param[T]) Read() bool { return p.Known() && p.Source != ParamDefault }

// SourceWords is p's source as the panel and the planner's assumption lines
// name it: metric, cluster, provided, or "default (band)" with the note of a
// read that failed. A value the configuration read leaves unset (its note
// says RouterDefaultUnset) is the router's default, said as one: the decode
// EPP that sets no maxTokenConcurrency read "token cap 1e+06, provided".
func (p Param[T]) SourceWords() string {
	switch p.Source {
	case ParamUnknown:
		return "unknown"
	case ParamDefault:
		if p.Note != "" {
			return "default (band; " + p.Note + ")"
		}
		return "default (band)"
	}
	if strings.Contains(p.Note, RouterDefaultUnset) {
		return "default (" + p.Note + "; the " + string(p.Source) + " configuration sets none)"
	}
	return string(p.Source)
}

// RouterDefaultUnset is what the note of a parameter the router's
// configuration leaves unset says: the value is the router's default.
const RouterDefaultUnset = "not set: the router's default"

// fill is p, or lower where p is unknown.
func fill[T any](p, lower Param[T]) Param[T] {
	if p.Known() {
		return p
	}
	return lower
}

// set is a Param of value from source.
func set[T any](value T, source ParamSource, note string) Param[T] {
	return Param[T]{Value: value, Source: source, Note: note}
}

// EPPGate is one EPP role's part of the gate.
type EPPGate struct {
	// Role is RouterRoleSingle, RolePrefill or RoleDecode.
	Role string
	// Version is the EPP's build (llm_d_epp_info build_ref, or the image
	// tag).
	Version Param[string]
	// TTLSeconds is flowControl.defaultRequestTTL: how long a request may
	// wait in the EPP's queue before it is evicted.
	TTLSeconds Param[float64]
	// NoEndpointTTLSeconds is flowControl.noEndpointRequestTTL: the TTL
	// while the pool has no endpoint; defaultRequestTTL where only that is
	// set (the router's controller/config.go:134-140).
	NoEndpointTTLSeconds Param[float64]
	// Stages is the EPP's gate per pipeline stage, in the configuration's
	// order.
	Stages []GateStage
	// Read is how the configuration's read through the API went.
	Read ConfigRead
	// Notes is what the configuration holds that the reader did not place.
	Notes []string
}

// GateStage is one detector's gate on one pipeline stage.
type GateStage struct {
	// Stage is prefill, decode, or "" for every stage (or none split).
	Stage string
	// Name is the detector plugin's name, the detector label of its series.
	Name string
	// Detector is one of the Detector values.
	Detector Param[string]
	// Feed is what the detector counts (the Feed values); "" unknown.
	Feed string
	// Cap is queueDepthThreshold for a utilization detector and
	// maxConcurrency for a concurrency detector, per endpoint.
	Cap Param[float64]
	// TokenCap is a concurrency detector's maxTokenConcurrency, the cap in
	// tokens mode and hybrid mode's second term.
	TokenCap Param[float64]
	// KV is a utilization detector's kvCacheUtilThreshold.
	KV Param[float64]
	// Headroom is the burst allowance above Cap an endpoint's filter takes.
	Headroom Param[float64]
	// Mode is a concurrency detector's concurrencyMode.
	Mode Param[string]
	// Credit says a utilization detector counts the in-flight producer's
	// requests beside the scraped waiting queue; false is waiting only.
	Credit Param[bool]
}

// CoordinatorGate is the coordinator in front of the EPPs.
type CoordinatorGate struct {
	// Version is its build (llm_d_coordinator_info build_ref, or the image
	// tag).
	Version Param[string]
	// Steps is its pipeline's step types in order (prefill, decode, ...);
	// nil where its configuration was not read.
	Steps []string
	// Read is how its configuration's read through the API went.
	Read ConfigRead
}

// ReadOutcome is how one read of the router's configuration through the
// Kubernetes API ended.
type ReadOutcome string

// The outcomes. A Forbidden read is never read as an absent object: each
// is its own state, and each falls through to provided and default.
const (
	// ReadNotTried is a read not made: no Kubernetes API (the planner), or
	// no pool to start from.
	ReadNotTried ReadOutcome = ""
	// ReadOK is the configuration read.
	ReadOK ReadOutcome = "ok"
	// ReadForbidden is a request the API refused the controller.
	ReadForbidden ReadOutcome = "forbidden"
	// ReadNotFound is an object the chain names that does not exist.
	ReadNotFound ReadOutcome = "notfound"
	// ReadUnreadable is a configuration the API cannot give: in a Secret
	// (no secrets verb, by design), baked into the image, or not parsed.
	ReadUnreadable ReadOutcome = "unreadable"
)

// ConfigRead is a read of the router's configuration and, when it did not
// end ReadOK, the request where it stopped.
type ConfigRead struct {
	Outcome ReadOutcome
	// Verb, Resource, Namespace and Name are the request that stopped the
	// read (get configmaps x in ns y).
	Verb, Resource, Namespace, Name string
	// Detail is the reason in words.
	Detail string
}

// Words is r in the words a default's note carries: "read forbidden: get
// configmaps x in ns y"; "" for a read that went through or was not tried.
func (r ConfigRead) Words() string {
	switch r.Outcome {
	case ReadNotTried, ReadOK:
		return ""
	}
	var b strings.Builder
	b.WriteString("read " + string(r.Outcome))
	if r.Verb != "" || r.Resource != "" {
		b.WriteString(": " + strings.TrimSpace(r.Verb+" "+r.Resource))
		if r.Name != "" {
			b.WriteString(" " + r.Name)
		}
		if r.Namespace != "" {
			b.WriteString(" in ns " + r.Namespace)
		}
	}
	if r.Detail != "" {
		b.WriteString(" (" + r.Detail + ")")
	}
	return b.String()
}

// EPP is the gate of role, nil where g has none.
func (g *RouterGate) EPP(role string) *EPPGate {
	if g == nil {
		return nil
	}
	for i := range g.EPPs {
		if g.EPPs[i].Role == role {
			return &g.EPPs[i]
		}
	}
	return nil
}

// Fill is g with every parameter g does not know taken from lower, the next
// source in the order (metric, cluster, provided): an EPP role or a stage
// only lower has is added, and a stage is matched by its detector's name on
// the same stage, or on lower's stage "" (a detector the configuration runs
// on every stage). A read state g does not have is lower's. Neither g nor
// lower is changed.
func (g RouterGate) Fill(lower RouterGate) RouterGate {
	out := g.clone()
	out.Layout = fill(out.Layout, lower.Layout)
	out.Form = fill(out.Form, lower.Form)
	for _, le := range lower.EPPs {
		e := out.EPP(le.Role)
		if e == nil {
			out.EPPs = append(out.EPPs, le.clone())
			continue
		}
		e.fill(le)
	}
	switch {
	case out.Coordinator == nil && lower.Coordinator != nil:
		c := lower.Coordinator.clone()
		out.Coordinator = &c
	case out.Coordinator != nil && lower.Coordinator != nil:
		out.Coordinator.Version = fill(out.Coordinator.Version, lower.Coordinator.Version)
		if out.Coordinator.Steps == nil {
			out.Coordinator.Steps = slices.Clone(lower.Coordinator.Steps)
		}
		if out.Coordinator.Read.Outcome == ReadNotTried {
			out.Coordinator.Read = lower.Coordinator.Read
		}
	}
	out.Notes = appendNew(out.Notes, lower.Notes...)
	return out
}

func (e *EPPGate) fill(lower EPPGate) {
	e.Version = fill(e.Version, lower.Version)
	e.TTLSeconds = fill(e.TTLSeconds, lower.TTLSeconds)
	e.NoEndpointTTLSeconds = fill(e.NoEndpointTTLSeconds, lower.NoEndpointTTLSeconds)
	if e.Read.Outcome == ReadNotTried {
		e.Read = lower.Read
	}
	e.Notes = appendNew(e.Notes, lower.Notes...)
	for _, ls := range lower.Stages {
		i := slices.IndexFunc(e.Stages, func(s GateStage) bool {
			return s.Name == ls.Name && (s.Stage == ls.Stage || ls.Stage == "")
		})
		if i < 0 {
			e.Stages = append(e.Stages, ls)
			continue
		}
		s := &e.Stages[i]
		s.Detector = fill(s.Detector, ls.Detector)
		if s.Feed == "" {
			s.Feed = ls.Feed
		}
		s.Cap, s.KV, s.Headroom = fill(s.Cap, ls.Cap), fill(s.KV, ls.KV), fill(s.Headroom, ls.Headroom)
		s.TokenCap = fill(s.TokenCap, ls.TokenCap)
		s.Mode, s.Credit = fill(s.Mode, ls.Mode), fill(s.Credit, ls.Credit)
	}
}

// WithDefaults is g with every parameter still unknown set to the upstream
// default (DefaultGate*), source ParamDefault, its note the read that
// failed where one did. A gate with no EPP gets the one its layout implies
// (one per role behind a coordinator), with the upstream default detector,
// the utilization detector on every stage. g is not changed.
func (g RouterGate) WithDefaults() RouterGate {
	out := g.clone()
	out.Layout = fill(out.Layout, set(RouterLayoutUnknown, ParamDefault, "not read"))
	if len(out.EPPs) == 0 {
		roles := []string{RouterRoleSingle}
		if out.Layout.Value == RouterLayoutCoordinated {
			roles = []string{RolePrefill, RoleDecode}
		}
		for _, r := range roles {
			out.EPPs = append(out.EPPs, EPPGate{Role: r})
		}
	}
	for i := range out.EPPs {
		e := &out.EPPs[i]
		why := e.Read.Words()
		if why == "" {
			why = "not read"
		}
		ttlWhy := why
		if e.TTLSeconds.Note == TTLUnsetNote {
			ttlWhy = "defaultRequestTTL not set"
		}
		e.Version = fill(e.Version, set(DefaultRouterVersion, ParamDefault, why+"; the pinned router release"))
		if !e.TTLSeconds.Known() {
			// The default of the version read, else the pinned release's;
			// none for a version that does not parse. The decode queue never
			// takes a default (DecodeQueueFeed): it prices an unread TTL on
			// the share's safe edge, flagged.
			ttl, note, ok := RouterDefaultTTLSeconds(e.Version.Value)
			if !ok {
				ttl, note, _ = RouterDefaultTTLSeconds(DefaultRouterVersion)
				note += " (the pinned release; " + e.Version.Value + " does not read as a release)"
			}
			e.TTLSeconds = set(ttl, ParamDefault, ttlWhy+"; "+note)
		}
		e.NoEndpointTTLSeconds = fill(e.NoEndpointTTLSeconds, e.TTLSeconds)
		if len(e.Stages) == 0 {
			e.Stages = []GateStage{{Name: defaultDetectorTypeWord + "-detector"}}
		}
		for j := range e.Stages {
			e.Stages[j].withDefaults(why)
		}
	}
	if c := out.Coordinator; c != nil {
		why := c.Read.Words()
		if why == "" {
			why = "not read"
		}
		c.Version = fill(c.Version, set(DefaultRouterVersion, ParamDefault, why+"; the pinned router release"))
	}
	return out
}

func (s *GateStage) withDefaults(why string) {
	s.Detector = fill(s.Detector, set(defaultDetectorTypeWord, ParamDefault, why+"; the router's default detector"))
	s.Headroom = fill(s.Headroom, set(float64(DefaultGateHeadroom), ParamDefault, why))
	switch s.Detector.Value {
	case DetectorConcurrency:
		s.Cap = fill(s.Cap, set(float64(DefaultGateConcurrency), ParamDefault, why))
		s.Mode = fill(s.Mode, set(ModeRequests, ParamDefault, why))
		s.TokenCap = fill(s.TokenCap, set(float64(DefaultGateTokenConcurrency), ParamDefault, why))
	default:
		s.Cap = fill(s.Cap, set(float64(DefaultGateQueueDepth), ParamDefault, why))
		s.KV = fill(s.KV, set(DefaultGateKVThreshold, ParamDefault, why))
		s.Credit = fill(s.Credit, set(false, ParamDefault, why+"; the in-flight credit not known"))
	}
}

// DecodeQueueFeed is the decode role-EPP's queue (whatif.DecodeQueue) as g
// gives it: the requests a decode endpoint may hold, from a concurrency
// detector on the decode EPP counting requests on its decode stage (or on
// every stage), and the decode EPP's TTL, in seconds. Each is 0, unknown,
// where g did not read or was not given it: a default is not a reading,
// and the queue prices an unknown cap at the engine's slots and an unknown
// TTL on the share's safe edge, flagged. A gate with no decode role-EPP
// gives none.
func (g *RouterGate) DecodeQueueFeed() (capPerEndpoint, ttlSeconds float64) {
	e := g.EPP(RoleDecode)
	if e == nil {
		return 0, 0
	}
	if e.TTLSeconds.Read() && e.TTLSeconds.Value > 0 {
		ttlSeconds = e.TTLSeconds.Value
	}
	for _, s := range e.Stages {
		if s.Stage != "" && s.Stage != RoleDecode {
			continue
		}
		if s.Detector.Value != DetectorConcurrency || !s.Detector.Read() {
			continue
		}
		if s.Mode.Known() && s.Mode.Value != ModeRequests {
			continue
		}
		if s.Cap.Read() && s.Cap.Value > 0 {
			capPerEndpoint = s.Cap.Value
			break
		}
	}
	return capPerEndpoint, ttlSeconds
}

// GateLine is one gate parameter in words, for the panel and the planner's
// assumption lines.
type GateLine struct {
	// Role is the EPP role, "" for the layout, "coordinator" for the
	// coordinator.
	Role string
	// Stage and Detector name the stage's detector; empty off a stage.
	Stage, Detector string
	// Param is the parameter's name: layout, form, version, ttl, detector,
	// cap, kv, headroom, mode, credit.
	Param string
	// Value is the value in words, Source its source in words
	// (Param.SourceWords), and FromSource the bare source.
	Value, Source string
	FromSource    ParamSource
}

// Lines is every parameter of g in words, in a fixed order: the layout and
// the form, then each EPP role's version and TTL and each stage's
// parameters, then the coordinator's version. A parameter nothing set is
// left out.
func (g *RouterGate) Lines() []GateLine {
	if g == nil {
		return nil
	}
	var out []GateLine
	str := func(p Param[string]) string { return p.Value }
	num := func(p Param[float64]) string { return strconv.FormatFloat(p.Value, 'g', -1, 64) }
	add := func(role, stage, det, name string, known bool, value string, words string, src ParamSource) {
		if known {
			out = append(out, GateLine{Role: role, Stage: stage, Detector: det, Param: name, Value: value, Source: words, FromSource: src})
		}
	}
	add("", "", "", "layout", g.Layout.Known(), str(g.Layout), g.Layout.SourceWords(), g.Layout.Source)
	add("", "", "", "form", g.Form.Known(), str(g.Form), g.Form.SourceWords(), g.Form.Source)
	for _, e := range g.EPPs {
		add(e.Role, "", "", "version", e.Version.Known(), str(e.Version), e.Version.SourceWords(), e.Version.Source)
		add(e.Role, "", "", "ttl", e.TTLSeconds.Known(), num(e.TTLSeconds)+" s", e.TTLSeconds.SourceWords(), e.TTLSeconds.Source)
		add(e.Role, "", "", "no-endpoint ttl", e.NoEndpointTTLSeconds.Known(), num(e.NoEndpointTTLSeconds)+" s", e.NoEndpointTTLSeconds.SourceWords(), e.NoEndpointTTLSeconds.Source)
		for _, s := range e.Stages {
			add(e.Role, s.Stage, s.Name, "detector", s.Detector.Known(), str(s.Detector), s.Detector.SourceWords(), s.Detector.Source)
			add(e.Role, s.Stage, s.Name, "cap", s.Cap.Known(), num(s.Cap), s.Cap.SourceWords(), s.Cap.Source)
			add(e.Role, s.Stage, s.Name, "token cap", s.TokenCap.Known(), num(s.TokenCap), s.TokenCap.SourceWords(), s.TokenCap.Source)
			add(e.Role, s.Stage, s.Name, "kv", s.KV.Known(), num(s.KV), s.KV.SourceWords(), s.KV.Source)
			add(e.Role, s.Stage, s.Name, "headroom", s.Headroom.Known(), num(s.Headroom), s.Headroom.SourceWords(), s.Headroom.Source)
			add(e.Role, s.Stage, s.Name, "mode", s.Mode.Known(), str(s.Mode), s.Mode.SourceWords(), s.Mode.Source)
			add(e.Role, s.Stage, s.Name, "credit", s.Credit.Known(), strconv.FormatBool(s.Credit.Value), s.Credit.SourceWords(), s.Credit.Source)
		}
	}
	if c := g.Coordinator; c != nil {
		add("coordinator", "", "", "version", c.Version.Known(), str(c.Version), c.Version.SourceWords(), c.Version.Source)
	}
	return out
}

// Words is l as one line: "decode EPP, stage decode, detector dc-cap: cap
// 20 (cluster)".
func (l GateLine) Words() string {
	var where []string
	switch l.Role {
	case "":
	case "coordinator":
		where = append(where, "coordinator")
	default:
		where = append(where, l.Role+" EPP")
	}
	if l.Stage != "" {
		where = append(where, "stage "+l.Stage)
	}
	if l.Detector != "" {
		where = append(where, "detector "+l.Detector)
	}
	head := "router"
	if len(where) > 0 {
		head += " " + strings.Join(where, ", ")
	}
	return fmt.Sprintf("%s: %s %s (%s)", head, l.Param, l.Value, l.Source)
}

func (g RouterGate) clone() RouterGate {
	out := g
	out.EPPs = nil
	for _, e := range g.EPPs {
		out.EPPs = append(out.EPPs, e.clone())
	}
	if g.Coordinator != nil {
		c := g.Coordinator.clone()
		out.Coordinator = &c
	}
	out.Notes = slices.Clone(g.Notes)
	return out
}

func (e EPPGate) clone() EPPGate {
	out := e
	out.Stages = slices.Clone(e.Stages)
	out.Notes = slices.Clone(e.Notes)
	return out
}

func (c CoordinatorGate) clone() CoordinatorGate {
	out := c
	out.Steps = slices.Clone(c.Steps)
	return out
}

// appendNew is to with each of from it does not hold appended.
func appendNew(to []string, from ...string) []string {
	for _, s := range from {
		if !slices.Contains(to, s) {
			to = append(to, s)
		}
	}
	return to
}
