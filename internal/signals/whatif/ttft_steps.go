package whatif

import (
	"fmt"
	"strings"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The TTFT step by step (TTFT.Steps): one row per step a request passes on
// its way to its first token, each with its driver, its mean at the rate
// priced, and the role whose replica count changes it, if any. The planner
// and the controller read the same rows: priceOne builds them from the parts
// it priced and the decode term's learned rest (prefill.RestFit.Steps), which
// both learn in the same window (prefill.DecodeTermWindow). The rows move
// nothing that is priced: their means sum to the mean TTFT, Parts by Parts.
//
//	render           the router's request processing (EPP; behind a
//	                 coordinator the decode-phase EPPs'), a line in the prompt
//	prefill-api      the prefill pod's API server outside its engine
//	decode-api       the decode pod's API server outside its engine
//	coordinator      the coordinator's own time, behind a coordinator
//	prefill-routing  the prefill phase outside its engine and API server
//	decode-routing   the decode phase outside its engine, API server and render
//	network-sidecar  what no series places: the network, the sidecar and the
//	                 response path (prefill.RestSteps.Left)
//	router-hop       the hop as one step, where the rest is not learned
//	router-wait      the flow-control gate's wait (TTFTParts.RouterWait,
//	                 BurstWait)
//	prefill-front    the prefill pod's time before it queues (FrontQueue)
//	prefill-queue    the prefill pod's queue and the share of the pod a
//	                 prompt waits beyond its own work
//	prefill-compute  a and the prompt's own prefill, E[I]/V_P
//	kv-pull          the KV pull's stretch on the decode pod; its own work
//	                 is in the decode engine's measured TTFT
//	decode-wait      decode admission's wait
//	decode-ttft      the decode engine's TTFT, its per-token parts with it
//	non-streamed     a non-streamed share's generation, behind a coordinator
//
// The components and resources are the shared knee's keys (its
// whatif.ResourceRow): a step's Component and Resource name the same pod and
// the same resource as that table's row.

// The TTFT steps (TTFTStep.Step).
const (
	StepRender         = "render"
	StepPrefillAPI     = "prefill-api"
	StepDecodeAPI      = "decode-api"
	StepCoordinator    = "coordinator"
	StepPrefillRouting = "prefill-routing"
	StepDecodeRouting  = "decode-routing"
	StepNetwork        = "network-sidecar"
	StepRouterHop      = "router-hop"
	StepRouterWait     = "router-wait"
	StepPrefillFront   = "prefill-front"
	StepPrefillQueue   = "prefill-queue"
	StepPrefillCompute = "prefill-compute"
	StepKVPull         = "kv-pull"
	StepDecodeWait     = "decode-wait"
	StepDecodeTTFT     = "decode-ttft"
	StepNonStreamed    = "non-streamed"
)

// The shared knee's component and resource keys a step names, so that a
// step joins its resource row. They are the values of the shared knee's
// domain.ComponentEngine, ComponentEPP, ComponentCoordinator and
// ComponentRoutingProxy, and of whatif.BoundCompute, BoundCPU and
// BoundKVTransfer, held here by value until the two meet: map them to those
// names then (TestTTFTSteps_UseTheSharedKneeKeys).
const (
	stepComponentEngine       = "engine"
	stepComponentEPP          = "epp"
	stepComponentCoordinator  = "coordinator"
	stepComponentRoutingProxy = "routing-proxy"

	stepResourceCompute    Bound = "compute"
	stepResourceCPU        Bound = "cpu"
	stepResourceKVTransfer Bound = "kv transfer"
)

// How a step's mean was read (TTFTStep.Source).
const (
	// StepMeasured is a step read off its own series.
	StepMeasured = "measured"
	// StepLearned is a step learned as a level: what is left of a measured
	// difference once the measured steps are out of it.
	StepLearned = "learned"
	// StepPriced is a step the model prices from the learned inputs.
	StepPriced = "priced"
	// StepAssumed is a step no reading gives (AssumedRouterHopSeconds or
	// the operator's).
	StepAssumed = "assumed"
)

// TTFTStep is one step of a TTFT (the file's comment).
type TTFTStep struct {
	// Step is the step's name (Step*).
	Step string
	// Component is the pod the step runs in, and Role its role where the
	// component is an engine; Resource the resource it spends, where one is
	// named ("" none): the shared knee's keys.
	Component string
	Role      string
	Resource  Bound
	// Driver says, in words, what moves the step.
	Driver string
	// Seconds is the step's mean at the rate priced.
	Seconds float64
	// Replicas is the role whose replica count changes the step
	// (domain.RolePrefill, domain.RoleDecode); "" is a fixed step, which no
	// replica count moves: sizing takes it off the target first
	// (FixedSteps).
	Replicas string
	// Shift says the step is priced as a constant: every percentile moves
	// by its mean, so it comes off a percentile's target whole.
	Shift bool
	// Source is how the mean was read (StepMeasured, StepLearned,
	// StepPriced, StepAssumed).
	Source string
}

// stepInputs is what priceOne hands ttftSteps beside the parts.
type stepInputs struct {
	// a is the fixed latency priced (Prefill.FixedLatency less its overhead
	// under the front law, with the tier load), front the front's mean and
	// frontPriced whether a front law priced one.
	a, front    float64
	frontPriced bool
	// term is the decode term, nil without one; prompt the question's mean
	// prompt; decodeLine whether a decode line priced decode's part.
	term       *DecodeTerm
	prompt     float64
	decodeLine bool
	// laws says the measured queue and front laws price the prefill side
	// (Prefill.QueueTail and FrontQueue).
	laws bool
}

// ttftSteps is the TTFT's steps (the file's comment) from its parts: nil
// unless the measured laws or a learned rest price it (TTFT.Steps), so a
// figure priced otherwise reads as before.
func ttftSteps(p TTFTParts, in stepInputs) []TTFTStep {
	if !in.laws && (in.term == nil || !in.term.HopFromRest) {
		return nil
	}
	engine := func(step, role string, by Bound, driver string, s float64, replicas, source string) TTFTStep {
		return TTFTStep{Step: step, Component: stepComponentEngine, Role: role, Resource: by, Driver: driver, Seconds: s,
			Replicas: replicas, Source: source}
	}
	var steps []TTFTStep
	steps = append(steps, hopSteps(p.RouterHop, in)...)
	if w := p.RouterWait + p.BurstWait; w > 0 {
		steps = append(steps, TTFTStep{Step: StepRouterWait, Component: stepComponentEPP, Resource: BoundPrefillOnset,
			Driver: "the router's flow-control gate, closed past the prefill onset", Seconds: w, Replicas: domain.RolePrefill,
			Source: StepPriced})
	}
	queue := p.EngineWait
	if in.frontPriced {
		steps = append(steps, engine(StepPrefillFront, domain.RolePrefill, "",
			"the whole prompt (the front law), not the load", in.front, "", StepPriced))
		queue -= in.front
	}
	steps = append(steps,
		engine(StepPrefillQueue, domain.RolePrefill, stepResourceCompute,
			"the prefill load a replica carries: its queue and the pod it shares", max(queue, 0), domain.RolePrefill, StepPriced),
		engine(StepPrefillCompute, domain.RolePrefill, stepResourceCompute,
			"the prompt's computed tokens over V_P, and a", in.a+p.PrefillWork, "", StepPriced),
		engine(StepKVPull, domain.RoleDecode, stepResourceKVTransfer,
			"the decode pods' pull load (its own work is in decode-ttft)", p.KVPullWait, kvPullReplicas(p), StepPriced))
	if in.decodeLine {
		steps = append(steps, engine(StepDecodeWait, domain.RoleDecode, BoundDecodeAdmission,
			"decode admission at the decode fill", p.DecodeWait, domain.RoleDecode, StepPriced))
	}
	// The decode engine's TTFT, with the per-token parts priced in the own
	// time beside the prompt's prefill (the transfer and D's per-token part).
	dec := engine(StepDecodeTTFT, domain.RoleDecode, stepResourceCompute, "the decode engine's first step at its measured TTFT",
		p.DecodeEngine+p.FirstStep+max(p.OwnPrefill-in.a-p.PrefillWork, 0), "", StepMeasured)
	if in.decodeLine {
		dec.Driver, dec.Replicas, dec.Source = "the decode engine's first step at the ITL of the decode fill", domain.RoleDecode,
			StepPriced
	}
	steps = append(steps, dec)
	if t := in.term; t != nil && t.HopFromRest {
		ns := TTFTStep{Step: StepNonStreamed, Component: stepComponentCoordinator, Seconds: p.NonStreamed, Source: StepLearned,
			Driver: "the client's non-streamed share times its output tokens at the ITL of the fill"}
		switch {
		case t.RestFit.Source != domain.TTFTSourceCoordinator:
			ns.Component, ns.Driver = stepComponentEPP, "none: the router's TTFT is its streamed series alone"
		case t.StreamSplit:
			ns.Driver = "none: the non-streamed requests are priced apart, end to end"
		}
		if ns.Seconds > 0 {
			ns.Replicas = domain.RoleDecode
		}
		steps = append(steps, ns)
	}
	return steps
}

// kvPullReplicas is the role that moves the pull's stretch: decode, where
// one is priced.
func kvPullReplicas(p TTFTParts) string {
	if p.KVPullWait > 0 {
		return domain.RoleDecode
	}
	return ""
}

// hopSteps is the hop R step by step: with the router's learned rest, its
// steps (prefill.RestSteps) at the question's prompt, what no series places
// taking the rest so that they sum to the hop priced; else R as one step.
func hopSteps(hop float64, in stepInputs) []TTFTStep {
	t := in.term
	if t == nil {
		return nil
	}
	fixed := func(step, component, role string, by Bound, driver string, s float64, source string) TTFTStep {
		return TTFTStep{Step: step, Component: component, Role: role, Resource: by, Driver: driver, Seconds: s, Shift: true,
			Source: source}
	}
	if !t.HopFromRest {
		source := StepLearned
		if t.HopAssumed {
			source = StepAssumed
		}
		return []TTFTStep{fixed(StepRouterHop, stepComponentRoutingProxy, "", "", "the router's hop to the engines, a line in the prompt",
			hop, source)}
	}
	r := t.RestFit
	s := r.Steps
	var out []TTFTStep
	placed := 0.0
	add := func(st TTFTStep) {
		out = append(out, st)
		placed += st.Seconds
	}
	if s.ProcessingN > 0 {
		render := max(s.Processing+r.PerToken*(in.prompt-r.PromptTokens), 0)
		add(fixed(StepRender, stepComponentEPP, "", stepResourceCPU, "the prompt's tokens (the router's render, about linear)",
			render, StepMeasured))
	}
	if s.PrefillAPIN > 0 {
		add(fixed(StepPrefillAPI, stepComponentEngine, domain.RolePrefill, stepResourceCPU,
			"the prompt's tokens (HTTP intake, render and tokenize)", s.PrefillAPI, StepMeasured))
	}
	if s.DecodeAPIN > 0 {
		add(fixed(StepDecodeAPI, stepComponentEngine, domain.RoleDecode, stepResourceCPU,
			"the prompt's tokens (HTTP intake, render and tokenize; the stream's tail with it)", s.DecodeAPI, StepMeasured))
	}
	if s.CoordinatorN > 0 {
		add(fixed(StepCoordinator, stepComponentCoordinator, "", stepResourceCPU, "the coordinator's own work and its render call",
			s.Coordinator, StepMeasured))
		add(fixed(StepPrefillRouting, stepComponentRoutingProxy, "", "", "the prefill phase's routing and its answer's way back",
			s.PrefillRouting, StepMeasured))
		add(fixed(StepDecodeRouting, stepComponentRoutingProxy, "", "", "the decode phase's routing and admission",
			s.DecodeRouting, StepMeasured))
	}
	add(fixed(StepNetwork, stepComponentRoutingProxy, "", "", "none read: the network, the sidecar and the response path",
		hop-placed, StepLearned))
	return out
}

// FixedSteps is the steps no replica count moves, of the ones that come off
// a target at percentile q whole: for the mean (q 0) every fixed step, at a
// percentile the fixed steps priced as a constant (TTFTStep.Shift), whose
// means move every percentile by themselves. seconds is their sum.
func FixedSteps(steps []TTFTStep, q float64) (fixed []TTFTStep, seconds float64) {
	for _, s := range steps {
		if s.Replicas != "" || (q > 0 && !s.Shift) || !(s.Seconds > 0) {
			continue
		}
		fixed = append(fixed, s)
		seconds += s.Seconds
	}
	return fixed, seconds
}

// StepsWords is steps as one line: each step's name, mean in seconds, and
// the role whose replicas move it ("fixed" for none).
func StepsWords(steps []TTFTStep) string {
	parts := make([]string, 0, len(steps))
	for _, s := range steps {
		by := s.Replicas
		if by == "" {
			by = "fixed"
		}
		parts = append(parts, fmt.Sprintf("%s %.4g s (%s)", s.Step, s.Seconds, by))
	}
	return strings.Join(parts, ", ")
}
