package registration

import "strings"

// The router layouts every query on the router's series must read
// correctly, and the rule each kind of series follows in them. The layouts
// are llm-d router's (the llm-d/llm-d-router repository's operations.md,
// "High Availability (HA)"; its coordinator_architecture.md, metrics.md and
// metrics.coord.md):
//
//   - one EPP, one replica: the baseline every rule below leaves unchanged;
//   - one EPP, several replicas (HA): active-active replicas share the
//     requests, and an active-passive standby (priority routing, GKE
//     preferred backends, or a leader-elected standby) serves none, so it
//     exports zeros or nothing on its request series;
//   - several EPPs in one namespace, one per InferencePool: each serves its
//     own pool's requests, so its series are its pool's and its model's;
//   - a coordinator in front of the EPPs (llm_d_coordinator_*): it sends
//     each client request to the gateway once per disaggregation phase
//     (x-llm-d-epp-profile encode, prefill, decode), so an EPP request
//     counter, summed over the EPPs, counts a disaggregated request once per
//     phase it took. That holds whether one EPP runs every phase's profile
//     or each phase has its own role-scoped EPP. The coordinator is
//     stateless and runs active-active (coordinator_architecture.md), so
//     its counters sum over its replicas.
//
// The rules:
//
//   - A request is counted once. Where a coordinator serves the model, its
//     own counter (llm_d_coordinator_request_total, one per inbound client
//     request, model_name from the body) is the model's request rate;
//     elsewhere the EPPs' counters summed over replicas and EPPs, as before
//     (coordinatorRequestRate, preferCoordinator).
//   - A per-request EPP series (a latency or token histogram, one
//     observation per request) is read from the EPPs that serve decode-phase
//     calls. Every coordinated request takes exactly one decode call
//     (llm_d_coordinator_execution_path_total: decode-only, prefill-decode,
//     encode-prefill-decode), so the decode phase counts each request once.
//     A prefill-phase call is a non-streaming request for one output token
//     (pkg/coordinator/steps/prefill.go: stream false, max_tokens 1), so an
//     EPP that serves prefill-phase calls only reports at most one output
//     token a request: prefillPhaseEPPs reads that, and only in a namespace
//     whose coordinator serves requests, and only while some EPP there
//     reports more (a model whose own outputs are one token keeps its
//     series). An EPP that runs every phase's profile serves both, and its
//     series cannot be split: its per-request histograms keep one
//     observation per phase.
//   - Where the coordinator exports the client's time to first token
//     (llm_d_coordinator_request_ttft_seconds), it is the model's TTFT; the
//     decode-phase EPP's TTFT starts when the prefill phase has ended, so
//     it reads low by the prefill phase. Where the coordinator does not
//     export it and the phases have their own EPPs, the collector combines
//     the client's TTFT from the phases (collector combineTTFTPhases): the
//     prefill-phase EPPs' request duration, the decode-phase EPPs'
//     streaming TTFT, and the coordinator's time outside the EPPs
//     (coordinatorOverhead). Where one EPP serves both phases the prefill
//     phase cannot be told apart, and the TTFT is the decode phase's alone,
//     which the collector says (domain.TTFTSourceDecodePhase).
//   - A gauge each replica holds for itself (a queue, the requests in
//     flight) is summed over the replicas: a standby holds none. A gauge
//     every replica reads from the same model servers (a pool's average, an
//     endpoint's queue, a saturation score) is the highest replica's, never
//     the sum.
//   - A per-pool or per-endpoint series is its pool's or endpoint's: the
//     role-scoped EPPs schedule disjoint pools and endpoints, so nothing is
//     counted twice by keeping them apart.

// coordinatorRequestTotal is the coordinator's per-request counter
// (llm-d-router's metrics.coord.md, "Request family").
const coordinatorRequestTotal = "llm_d_coordinator_request_total"

// coordinatorUnknownModel is the model_name the coordinator records for a
// request it could not parse (llm-d-router's metrics.coord.md): no model's
// request.
const coordinatorUnknownModel = `model_name!="unknown"`

// coordinatorRate is the rate of a coordinator series per model over
// window, summed over the coordinator's replicas and labeled the way the
// EPP's series are: target_model_name set to the request's model_name, the
// coordinator having no model rewrite of its own. by is the grouping
// (namespace, model_name, target_model_name, le as the caller's query
// groups).
func coordinatorRate(metric, window string, by ...string) string {
	return `sum by (` + strings.Join(by, ", ") + `) (label_replace(rate(` + metric +
		`{namespace="{{.namespace}}",` + coordinatorUnknownModel + `}[` + window + `]), ` +
		`"target_model_name", "$1", "model_name", "(.+)"))`
}

// coordinatorServes is the models a coordinator in the namespace served
// requests for over window, keyed by by: the presence test
// preferCoordinator joins on. A coordinator that served none (idle, or
// left running with its traffic sent past it) does not take the model
// over.
func coordinatorServes(window string, by ...string) string {
	return coordinatorRate(coordinatorRequestTotal, window, by...) + ` > 0`
}

// preferCoordinator reads coord for the models present names, and epp for
// every other model, matched on the labels on. Both arms must be grouped by
// the same labels. A model is read from one arm only, so two histograms
// with different bucket bounds are never mixed.
func preferCoordinator(on []string, coord, present, epp string) string {
	keys := strings.Join(on, ", ")
	return `((` + coord + `) and on (` + keys + `) (` + present + `)) or ((` + epp + `) unless on (` + keys + `) (` + present + `))`
}

// prefillPhaseEPPs is the EPPs (namespace, job) of a coordinated
// namespace that serve prefill-phase calls only, over SLORouterWindow: at
// most one output token a request, while another EPP in the namespace
// reports more. See the rules above.
func prefillPhaseEPPs() string {
	out := func(suffix string) string {
		return `sum by (namespace, job) (rate(llm_d_epp_request_output_tokens_` + suffix +
			`{namespace="{{.namespace}}"}[` + SLORouterWindow + `]))`
	}
	return `((` + out("sum") + ` <= ` + out("count") + `)` +
		` and on (namespace) (count by (namespace) (` + out("sum") + ` > ` + out("count") + `))` +
		` and on (namespace) (sum by (namespace) (rate(` + coordinatorRequestTotal +
		`{namespace="{{.namespace}}"}[` + SLORouterWindow + `])) > 0))`
}

// eppDecodePhaseRate is the rate over SLORouterWindow (the router latency's
// window, and the flow-control queries', FlowControlWindow) of an EPP
// per-request series, selected by metric and matchers (comma-led), without
// the EPPs that serve prefill-phase calls only (prefillPhaseEPPs). Outside
// a coordinated namespace it is the plain rate.
func eppDecodePhaseRate(metric, matchers string) string {
	return `(rate(` + metric + `{namespace="{{.namespace}}"` + matchers + `}[` + SLORouterWindow + `])` +
		` unless on (namespace, job) ` + prefillPhaseEPPs() + `)`
}

// eppPrefillPhaseRate is the rate over SLORouterWindow of an EPP
// per-request series, selected by metric and matchers (comma-led), from the
// EPPs that serve prefill-phase calls only (prefillPhaseEPPs): nothing
// outside a coordinated namespace with role-scoped EPPs.
func eppPrefillPhaseRate(metric, matchers string) string {
	return `(rate(` + metric + `{namespace="{{.namespace}}"` + matchers + `}[` + SLORouterWindow + `])` +
		` and on (namespace, job) ` + prefillPhaseEPPs() + `)`
}

// coordinatorOverhead is a coordinated model's mean time per client request
// spent outside every EPP, seconds, over SLORouterWindow: the coordinator's
// request duration less the request durations of every EPP call the
// request made (each phase's), over the coordinator's requests. It is the
// coordinator's own work, its render call and the gateway hops, all ahead
// of the first token but the last byte's hop back. Summed over the EPPs, so
// it reads the same whether one EPP serves both phases or each phase has its
// own. Nothing where no coordinator served the model, or where the EPP's
// model labels are not the coordinator's (a model rewrite).
func coordinatorOverhead() string {
	by := []string{"model_name", "target_model_name"}
	keys := strings.Join(by, ", ")
	coordSum := coordinatorRate("llm_d_coordinator_request_duration_seconds_sum", SLORouterWindow, by...)
	coordCount := coordinatorRate("llm_d_coordinator_request_duration_seconds_count", SLORouterWindow, by...)
	epp := `sum by (` + keys + `) (rate(llm_d_epp_request_duration_seconds_sum{namespace="{{.namespace}}"}[` + SLORouterWindow + `]))`
	return `((` + coordSum + `) - on (` + keys + `) (` + epp + `)) / on (` + keys + `) ((` + coordCount + `) > 0)`
}
