package registration

// The router's gate as its own series show it (collector CollectRouterGate,
// domain.RouterGate): which EPPs serve a model and in which role, their
// builds, the detectors each runs per stage and, from llm-d-router v1.1.0,
// a concurrency detector's capacity. No release exports the request TTL,
// the thresholds or the detector's type; the configuration read through the
// Kubernetes API gives those. Issued only while a learner recording reads
// the gate (collector RecordRouterGate), each once per namespace a cycle.
//
// Every series is kept apart by the EPP's job, never summed over EPPs: a
// role EPP's detectors are its own (router_layout.go). Replicas of one EPP
// (HA) share the job and read the same configuration, so they are taken at
// their highest.
const (
	// QueryRouterEPPModels is the EPPs (job) that served each model over
	// SLORouterWindow: one series per (job, model_name, target_model_name).
	QueryRouterEPPModels = "router_epp_models"
	// QueryRouterPrefillEPPs is the EPPs of a coordinated namespace that
	// serve prefill-phase calls only (prefillPhaseEPPs): one series per job.
	QueryRouterPrefillEPPs = "router_prefill_epps"
	// QueryRouterCoordinatorServes is the namespaces a coordinator served
	// requests in over SLORouterWindow.
	QueryRouterCoordinatorServes = "router_coordinator_serves"
	// QueryRouterEPPInfo is each EPP's build (llm_d_epp_info build_ref).
	QueryRouterEPPInfo = "router_epp_info"
	// QueryRouterCoordinatorInfo is the coordinator's build
	// (llm_d_coordinator_info build_ref, v1.1.0 and newer).
	QueryRouterCoordinatorInfo = "router_coordinator_info"
	// QueryRouterDetectors is the detectors each EPP runs per stage, by
	// their plugin names (llm_d_epp_flow_control_detector_saturation, which
	// a max-saturation-detector's children export).
	QueryRouterDetectors = "router_detectors"
	// QueryRouterDetectorCapacity is a concurrency detector's capacity in
	// requests per EPP and stage: maxConcurrency summed over the endpoints
	// it evaluated (llm_d_epp_flow_control_detector_capacity, v1.1.0 and
	// newer), so a cap per endpoint is it over the stage's endpoints.
	QueryRouterDetectorCapacity = "router_detector_capacity"
	// QueryRouterDisagg is the EPPs that run a prefill/decode profile
	// handler (llm_d_epp_disagg_decision_total).
	QueryRouterDisagg = "router_disagg"
)

var (
	routerEPPModels = `sum by (job, model_name, target_model_name) (` +
		`rate(llm_d_epp_request_total{namespace="{{.namespace}}"}[` + SLORouterWindow + `])) > 0`
	routerPrefillEPPs       = `count by (job) (` + prefillPhaseEPPs() + `)`
	routerCoordinatorServes = `count by (namespace) (` + coordinatorServes(SLORouterWindow, "namespace") + `)`
)

const (
	routerEPPInfo         = `max by (job, build_ref) (llm_d_epp_info{namespace="{{.namespace}}"})`
	routerCoordinatorInfo = `max by (build_ref) (llm_d_coordinator_info{namespace="{{.namespace}}"})`
	routerDetectors       = `count by (job, detector, stage) (llm_d_epp_flow_control_detector_saturation{namespace="{{.namespace}}"})`
	routerDetectorCap     = `max by (job, detector, stage) (` +
		`llm_d_epp_flow_control_detector_capacity{namespace="{{.namespace}}",unit="requests"})`
	routerDisagg = `count by (job) (llm_d_epp_disagg_decision_total{namespace="{{.namespace}}"})`
)

// RouterGateQueries is every query CollectRouterGate issues, the pool join
// (QueryFlowControlPoolModels) first: it names the pools whose
// configuration the API read starts from.
var RouterGateQueries = []string{
	QueryFlowControlPoolModels,
	QueryRouterEPPModels, QueryRouterPrefillEPPs, QueryRouterCoordinatorServes,
	QueryRouterEPPInfo, QueryRouterCoordinatorInfo,
	QueryRouterDetectors, QueryRouterDetectorCapacity, QueryRouterDisagg,
}

// routerGateTemplates are the router gate's queries for
// RegisterFlowControlPoolQueries.
func routerGateTemplates() []struct{ name, template, description string } {
	return []struct{ name, template, description string }{
		{QueryRouterEPPModels, routerEPPModels, "Router (EPP) jobs serving each model, to join an EPP's configuration to a model"},
		{QueryRouterPrefillEPPs, routerPrefillEPPs, "Router (EPP) jobs that serve prefill-phase calls only behind a coordinator"},
		{QueryRouterCoordinatorServes, routerCoordinatorServes, "Namespaces where a coordinator served requests"},
		{QueryRouterEPPInfo, routerEPPInfo, "Router (EPP) build per job"},
		{QueryRouterCoordinatorInfo, routerCoordinatorInfo, "Coordinator build"},
		{QueryRouterDetectors, routerDetectors, "Router (EPP) saturation detectors per job and stage, by plugin name"},
		{QueryRouterDetectorCapacity, routerDetectorCap, "Router (EPP) concurrency detector capacity in requests per job and stage"},
		{QueryRouterDisagg, routerDisagg, "Router (EPP) jobs running a prefill/decode profile handler"},
	}
}
