package domain

import (
	"fmt"
	"math"
	"strings"
)

// FlowControlRead is the router's flow-control gate as the TTFT model prices
// it on every answer (whatif.FlowControl): the detectors that hold the
// prefill stage of the EPP that dispatches, and the request TTLs. Every value
// carries its source.
//
// The dispatching EPP is the prefill role-EPP behind a coordinator, else the
// one EPP. Its detectors on the prefill stage, or on every stage, are read
// as the router combines them: a max-saturation detector is saturated when
// any child is (the router's max-saturation-detector), so of two detectors
// of one type the stricter is priced, the lower threshold or cap of each
// parameter, and a utilization and a concurrency detector are both priced,
// the stage's score the larger of theirs.
type FlowControlRead struct {
	// QueueThreshold and KVThreshold are the utilization detectors'
	// queueDepthThreshold and kvCacheUtilThreshold, the lowest of each. A key
	// the configuration leaves unset is the router's default with the
	// configuration's source: the router applies it.
	QueueThreshold, KVThreshold Param[float64]
	// RequestCap and TokenCap are the concurrency detectors' maxConcurrency
	// (requests and hybrid modes) and maxTokenConcurrency (tokens and hybrid
	// modes) per endpoint, the lowest of each. Unknown where no concurrency
	// detector holds the prefill stage.
	RequestCap, TokenCap Param[float64]
	// TTLSeconds is the dispatching EPP's flowControl.defaultRequestTTL, and
	// DecodeTTLSeconds the decode role-EPP's behind a coordinator (unknown
	// without one). The router's default for its version where unset.
	TTLSeconds, DecodeTTLSeconds Param[float64]
	// Role is the dispatching EPP's role, and Detectors the names of the
	// detectors priced, in the configuration's order; empty where nothing
	// was read.
	Role      string
	Detectors []string
	// Assumed says why the utilization thresholds are the pinned release's
	// defaults with nothing read: no gate, a read that failed (forbidden,
	// not found, unreadable), or no utilization detector read on the
	// prefill stage. Empty where they were read. A caller flags it.
	Assumed string
}

// FlowControlRead is what the TTFT model's flow control reads of g. A nil g
// is a configuration not read: the pinned release's defaults (DefaultGate*),
// source ParamDefault, Assumed saying why. g is read as given, without
// defaults; WithDefaults fills only the TTLs.
func (g *RouterGate) FlowControlRead() FlowControlRead {
	var out FlowControlRead
	var e *EPPGate
	if g != nil {
		e = g.EPP(RolePrefill)
		if e == nil {
			e = g.EPP(RouterRoleSingle)
		}
	}
	why := "the router's configuration was not given or read"
	if g != nil && e == nil {
		why = "no EPP that holds prefill was read"
	}
	if e != nil {
		out.Role = e.Role
		why = out.readStages(e)
	}
	out.Assumed = why
	if why != "" {
		out.QueueThreshold = set(float64(DefaultGateQueueDepth), ParamDefault, why)
		out.KVThreshold = set(DefaultGateKVThreshold, ParamDefault, why)
	}
	var full RouterGate
	if g != nil {
		full = *g
	}
	full = full.WithDefaults()
	role := RouterRoleSingle
	if e != nil {
		role = e.Role
	}
	if fe := full.EPP(role); fe != nil {
		out.TTLSeconds = fe.TTLSeconds
	} else if len(full.EPPs) > 0 {
		out.TTLSeconds = full.EPPs[0].TTLSeconds
	}
	if role == RolePrefill {
		if de := full.EPP(RoleDecode); de != nil {
			out.DecodeTTLSeconds = de.TTLSeconds
		}
	}
	return out
}

// readStages reads e's detectors on the prefill stage into r, and says why
// its utilization thresholds were not read, "" where they were.
func (r *FlowControlRead) readStages(e *EPPGate) string {
	var other []string
	for _, s := range e.Stages {
		if (s.Stage != "" && s.Stage != RolePrefill) || !s.Detector.Read() {
			continue
		}
		switch s.Detector.Value {
		case DetectorUtilization:
			r.QueueThreshold = lower(r.QueueThreshold, s.Cap)
			r.KVThreshold = lower(r.KVThreshold, s.KV)
		case DetectorConcurrency:
			mode := s.Mode.Value
			if mode == "" {
				mode = ModeRequests
			}
			if mode == ModeRequests || mode == ModeHybrid {
				r.RequestCap = lower(r.RequestCap, s.Cap)
			}
			if mode == ModeTokens || mode == ModeHybrid {
				r.TokenCap = lower(r.TokenCap, s.TokenCap)
			}
		default:
			other = append(other, s.Name)
			continue
		}
		r.Detectors = append(r.Detectors, s.Name)
	}
	switch {
	case r.QueueThreshold.Known() || r.KVThreshold.Known():
		// A threshold one source gave without the other: the other is the
		// router's default.
		if !r.QueueThreshold.Known() {
			r.QueueThreshold = set(float64(DefaultGateQueueDepth), ParamDefault, "queueDepthThreshold not given: the router's default")
		}
		if !r.KVThreshold.Known() {
			r.KVThreshold = set(DefaultGateKVThreshold, ParamDefault, "kvCacheUtilThreshold not given: the router's default")
		}
		return ""
	case e.Read.Words() != "":
		return e.Read.Words()
	case len(other) > 0:
		return fmt.Sprintf("the prefill stage's detector %s is of a type the model does not price", strings.Join(other, ", "))
	case len(r.Detectors) > 0:
		return "no utilization detector holds the prefill stage"
	}
	return "no detector read on the prefill stage"
}

// lower is the stricter of p and q: the lower value, a known one over an
// unknown one; a non-positive or non-finite value is not a threshold.
func lower(p, q Param[float64]) Param[float64] {
	if !q.Known() || !(q.Value > 0) || math.IsInf(q.Value, 0) || math.IsNaN(q.Value) {
		return p
	}
	if !p.Known() || q.Value < p.Value {
		return q
	}
	return p
}

// Words is r in one line for a log or an assumed line: each value with its
// source.
func (r FlowControlRead) Words() string {
	num := func(p Param[float64]) string { return fmt.Sprintf("%g (%s)", p.Value, p.SourceWords()) }
	parts := []string{"queueDepthThreshold " + num(r.QueueThreshold), "kvCacheUtilThreshold " + num(r.KVThreshold)}
	if r.RequestCap.Known() {
		parts = append(parts, "maxConcurrency "+num(r.RequestCap))
	}
	if r.TokenCap.Known() {
		parts = append(parts, "maxTokenConcurrency "+num(r.TokenCap))
	}
	if r.TTLSeconds.Known() {
		parts = append(parts, "request TTL "+fmt.Sprintf("%gs (%s)", r.TTLSeconds.Value, r.TTLSeconds.SourceWords()))
	}
	if r.DecodeTTLSeconds.Known() {
		parts = append(parts, "decode EPP request TTL "+fmt.Sprintf("%gs (%s)", r.DecodeTTLSeconds.Value, r.DecodeTTLSeconds.SourceWords()))
	}
	return strings.Join(parts, ", ")
}
