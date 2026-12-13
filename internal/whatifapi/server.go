package whatifapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// maxBody is the largest request body the API reads: a scenario is a few
// hundred bytes.
const maxBody = 1 << 20

// Cache sizes: inputs are a replayed state each, so few are kept; plans and
// curve sets are small.
const (
	defaultInputs = 16
	defaultPlans  = 512
	defaultCurves = 256
	defaultSizes  = 128
	// defaultOpens is the inputs requests answered that are kept for a
	// reopen; each is answered again only while its inputs entry is held.
	defaultOpens = 4 * defaultInputs
	// defaultLiveChecks is the live windows' self-checks kept, one per
	// anchor span.
	defaultLiveChecks = 16
)

// defaultResponseBytes bounds the plan and the size responses kept, each
// cache on its own: a plan with the per-bucket view and 8 edges measured
// 548 KB on the worked recording, so 512 of them would hold some 280 MB
// with no bound in bytes; 64 MiB keeps about 120 of them.
const defaultResponseBytes = 64 << 20

// bodyBytes is a response's weight in a cache: its length.
func bodyBytes(b []byte) int { return len(b) }

// DefaultMaxInputs is how many sources are resolved at once by default: each
// is a replay or a Prometheus capture of seconds to minutes, and holds its
// memory while it runs.
const DefaultMaxInputs = 2

// DefaultInputsBytes bounds the inputs kept, by the weight each Resolved
// gives (Resolved.Bytes): a replayed state of a day-long recording of a
// 16-replica P/D fleet weighs some tens of MiB, so the cache's 16 entries
// fit in it whatever the recordings, and a larger one is evicted first.
const DefaultInputsBytes = 256 << 20

// retryAfterSeconds is what a busy server asks a client to wait.
const retryAfterSeconds = "1"

// Config is the server's configuration.
type Config struct {
	// Resolver resolves sources (cmd/capacity-planner's).
	Resolver Resolver
	// WhatifSchema names the CLI schema the answer, refusal and flag shapes
	// follow ("schema-v3").
	WhatifSchema string
	// PlannerVersion is the planner's release, stamped on a prediction.
	PlannerVersion string
	// Build is the server's build, which GET /v1/version answers and every
	// panel page shows.
	Build BuildInfo
	// SelfCheck is whether inputs self-check when the request does not say
	// (InputsRequest.SelfCheck): the CLI's serve sets it unless
	// --no-self-check.
	SelfCheck bool
	// MaxPlans and MaxInputs are how many plans and how many inputs are
	// priced at once; past them a request is 503 with Retry-After. 0 is the
	// default: GOMAXPROCS plans, DefaultMaxInputs inputs.
	MaxPlans, MaxInputs int
	// MaxInputsBytes bounds the inputs kept, in all, by the weight each
	// Resolved gives; the newest is kept whatever it weighs. 0 or less is
	// DefaultInputsBytes.
	MaxInputsBytes int
	// ControllerPolicy is the scaling policy a live source's controller
	// replay runs at (serve --policy, or the defaults), said on each
	// controllerReplay; nil says nothing of it.
	ControllerPolicy *ControllerPolicy
	// PlanBudget is how long one plan may be priced. Past it the plan stops
	// at its next figure and is refused with PlanBudgetExceeded. 0 or less is
	// DefaultPlanBudget. It must end before the HTTP server's write timeout,
	// or the refusal is written to a connection already closed.
	PlanBudget time.Duration
	// Uploader keeps the recordings uploaded with POST /v1/recordings; nil
	// takes none, and the endpoint is 403. UploadMaxBytes is the largest
	// upload; 0 or less is DefaultUploadBytes.
	Uploader       Uploader
	UploadMaxBytes int64
	// TTFTModel and TPOTModel are the experimental models a backtest that
	// names none is priced with (BacktestRequest.TTFTModel, TPOTModel), and
	// the main view of a source whose inputs request names none
	// (InputsRequest.TTFTModel, TPOTModel): "" is the model the fleet's
	// class earns (whatif.ModelByClass), whatif.ModelOff the planner's own
	// over that table. The CLI's serve sets them with
	// --experimental-ttft=v2 and --experimental-tpot=v2 (=off for
	// whatif.ModelOff); its Resolver then gives the cycles they read
	// (Resolved.Mixture, Decode).
	TTFTModel, TPOTModel string
	// NoRankMixtureStratified prices the rank mixture with each rank's
	// service moments read from its own draws where a request does not say
	// (BacktestRequest.RankMixtureStratified,
	// InputsRequest.RankMixtureStratified); false, the default, reads them
	// from the computed-token histogram (whatif.DefaultRankMixtureStratified).
	// The CLI's serve sets it with --rank-mixture-stratified=false.
	NoRankMixtureStratified bool
	// RankMixtureKVHold and RankMixtureRemainderSpread turn the variant's
	// modes on for every backtest and source priced with the variant
	// (whatif.QueueRankMixtureNLLine) where the request does not, and
	// RankMixtureMinFitWindow is the shortest fit window either model
	// prices from where the request names none: 0 is
	// whatif.MinSpreadFitWindow. The CLI's serve sets them with
	// --rank-mixture-kv-hold, --rank-mixture-remainder-spread and
	// --rank-mixture-min-fit-window.
	RankMixtureKVHold, RankMixtureRemainderSpread bool
	RankMixtureMinFitWindow                       time.Duration
	// RankMixtureRemainderServer turns the variant's remainder server on
	// where the request does not, for a request whose remainder spread is
	// on. The CLI's serve sets it with --rank-mixture-remainder-server.
	RankMixtureRemainderServer bool
	// TPOTDistMinFitSteps is the fewest fit steps the TPOT distribution
	// fits on where a backtest or a source's request names none: 0 is
	// MinTPOTDistFitSteps. The CLI's serve sets it with
	// --tpot-dist-min-fit-steps.
	TPOTDistMinFitSteps int
	// Estimates puts an estimate beside every TTFT and TPOT figure a plan
	// or a backtest that does not say asks for (Figure.Estimate): the CLI's
	// serve sets it from slo.SwitchLatencyEstimates in
	// learnreplay.PlannerSwitches. No figure moves.
	Estimates bool
	// Playback is replay mode's recording and cursor (playback.go): nil
	// serves no GET /v1/replay. The CLI's serve sets it with --replay.
	Playback *PlaybackConfig
}

// DefaultPlanBudget is the plan budget a server has when its Config names
// none: a cold plan of the worked recording takes under 20 s, and it ends
// well before LongRequestDeadline (capacity-planner serve refuses a
// --plan-budget past 9 minutes).
const DefaultPlanBudget = 5 * time.Minute

// LongRequestDeadline is how long a request that computes (POST /v1/inputs,
// /v1/plan, /v1/size, /v1/report, /v1/dayplan, /v1/backtest, /v1/predict and
// /v1/compare) may run once its body is read: the connection's write
// deadline moves to it, past the server's own write timeout. A replay of a
// 24 h recording with every model fitted takes over 5 minutes on an idle
// 22-CPU node and about twice that on a busy one, and the server's 10-minute
// write timeout cut the connection before the answer. The other routes keep
// the server's timeouts.
const LongRequestDeadline = 30 * time.Minute

// ReasonPlanBudgetExceeded is the reason an ErrorResponse gives for a plan
// stopped at the server's plan budget.
const ReasonPlanBudgetExceeded = "PlanBudgetExceeded"

// errPlanBudget is the cause a plan's context ends with at its budget.
var errPlanBudget = errors.New("plan budget reached")

// BudgetError is a plan stopped because it ran past the server's plan
// budget. Nothing of it is cached, so the same plan asked again runs again.
//
// It deliberately has no Unwrap to context.DeadlineExceeded: writeErr would
// then read it as a request that ended, and flight.doFor would have every
// caller sharing the plan price it again on its own context.
type BudgetError struct {
	// Budget is the server's plan budget.
	Budget time.Duration
	// Advice is what to ask instead on the route that ran out, ahead of the
	// server-side remedy every route shares; empty is a plan's
	// (budgetPlanAdvice).
	Advice string
}

// Advice of a BudgetError on each route: a plan's names the planner page's
// per-bucket view, which only a plan carries; the others name what their
// own requests can trim.
const (
	budgetPlanAdvice    = `ask without the per-bucket view (on the planner page, untick "Show if all traffic were bucket b") or with fewer bucket edges`
	budgetDayPlanAdvice = "ask with a longer step or over a shorter window, or run capacity-planner day-plan, which has no budget"
	budgetWindowAdvice  = "ask over a shorter window"
)

// Error says what ran out and what to do.
func (e BudgetError) Error() string {
	advice := e.Advice
	if advice == "" {
		advice = budgetPlanAdvice
	}
	return fmt.Sprintf("the plan was not priced within the server's plan budget of %s, and was stopped: "+
		"%s, or start the server with a larger --plan-budget", e.Budget, advice)
}

// Server serves the API. Its state is caches only: an inputs entry per
// inputsId, a response per scenarioId and per sizeId, a curve set per fleet,
// and the limits per fleet and targets.
type Server struct {
	resolver       Resolver
	whatifSchema   string
	plannerVersion string
	build          BuildInfo
	selfCheck      bool
	inputs         *lru[*inputsEntry]
	plans          *lru[[]byte]
	sizes          *lru[[]byte]
	// searches is each size's search, by sizeId, kept before its answer's
	// plan is priced: a size whose plan failed is not searched again.
	searches *lru[*SizeResponse]
	curves   *lru[*curveSet]
	limits   *lru[*limitEntry]
	// planSlots and inputSlots bound the work in flight: a token per request
	// priced.
	planSlots, inputSlots chan struct{}
	// controllerPolicy is Config.ControllerPolicy.
	controllerPolicy *ControllerPolicy
	// planBudget is how long one plan may be priced.
	planBudget time.Duration
	// planFlight, curveFlight and limitFlight price each key once at a time:
	// identical requests in flight share one pricing and one slot.
	planFlight  flight[[]byte]
	sizeFlight  flight[[]byte]
	curveFlight flight[*curveSet]
	limitFlight flight[*limitEntry]
	// opens is each inputs request answered from a source with a version
	// (SourceIdentifier), by the request and the version: the body it was
	// answered and the inputs id it keeps, so that a reopen is a lookup.
	// openFlight resolves each such key once at a time.
	opens      *lru[*openEntry]
	openFlight flight[[]byte]
	// onCurves and onLimits, when set, are called each time a curve set or a
	// limit entry is priced: the caching tests count them.
	onCurves, onLimits func()
	// onSearch, when set, is called each time a size searches.
	onSearch func()
	// uploader keeps uploads, nil for none; uploadMax is the largest, and
	// uploadSlots bounds them to one at a time.
	uploader    Uploader
	uploadMax   int64
	uploadSlots chan struct{}
	// uploadIdle is how long an upload may send nothing (uploadIdle), and
	// uploadDeadline how long it may take in all (uploadDeadline).
	uploadIdle     time.Duration
	uploadDeadline time.Duration
	// longDeadline is how long a request that computes may run once its body
	// is read (LongRequestDeadline).
	longDeadline time.Duration
	// ttftModel and tpotModel are Config's.
	ttftModel, tpotModel string
	// noStratified is Config.NoRankMixtureStratified.
	noStratified bool
	// kvHold, remainderSpread and minFitWindow are Config's
	// RankMixtureKVHold, RankMixtureRemainderSpread and
	// RankMixtureMinFitWindow.
	kvHold, remainderSpread bool
	minFitWindow            time.Duration
	// remainderServer is Config.RankMixtureRemainderServer.
	remainderServer bool
	// estimates is Config.Estimates.
	estimates bool
	// tpotMinFitSteps is Config.TPOTDistMinFitSteps.
	tpotMinFitSteps int
	// playback is replay mode's state, nil out of it (Config.Playback).
	playback *playback
	// liveCtl is the controller replayed over live windows
	// (controller_replay_live.go).
	liveCtl *lru[*liveReplay]
	// checks is the self-checks of live windows by their span's key
	// (CheckSpan.Key).
	checks *lru[*SelfCheck]
}

// inputsEntry is a source resolved: its id, the inputs a plan reads its
// defaults from, and its Pricer.
type inputsEntry struct {
	id     string
	doc    InputsResponse
	pricer Pricer
	// series is the source's cycles, for a day plan; nil where the
	// Resolver gave none.
	series []SeriesSample
	// latency and config are the source's for a backtest (Resolved.Latency,
	// Resolved.Config).
	latency []LatencySample
	config  RunConfig
	// mixture is the source's cycles for the rank-mixture model
	// (Resolved.Mixture); nil unless asked.
	mixture []whatif.MixtureCycle
	// decode is the source's cycles for the TPOT distribution
	// (Resolved.Decode); nil unless asked.
	decode []whatif.DecodeCycle
	// engine is the engines' flags those models read (Resolved.Engine).
	engine EngineSlots
	// ttftModel is the experimental TTFT model the main view prices with,
	// fitted on the source; nil unless asked (InputsRequest.TTFTModel).
	ttftModel *mainMixture
	// tpotModel is the experimental TPOT model the main view prices with,
	// fitted on the source; nil unless asked (InputsRequest.TPOTModel).
	tpotModel *mainTPOT
	// agg is the aggregated models a fleet with no prefill role is sized
	// on (dayplan_agg.go), fitted once on the first day plan, size or plan
	// that asks for them (aggModels); nil on an entry made for one answer,
	// which fits them then.
	agg *aggOnce
	// bytes is the entry's weight in the inputs cache (Resolved.Bytes).
	bytes int
	// trends keeps the source's measured trends the plans' latency
	// estimates read (measuredTrends), once per kept entry; nil for an
	// entry made for one answer.
	trends *trendsCache
}

// openEntry is an inputs request answered: the body, and the inputs id the
// body names, which must still be held for the body to be answered again.
type openEntry struct {
	id   string
	body []byte
}

// openBytes is an answered request's weight in the cache.
func openBytes(e *openEntry) int { return len(e.body) }

// entryBytes is an inputs entry's weight in the cache.
func entryBytes(e *inputsEntry) int { return e.bytes }

// New is a server with empty caches.
func New(c Config) *Server {
	plans, inputs := c.MaxPlans, c.MaxInputs
	if plans <= 0 {
		plans = runtime.GOMAXPROCS(0)
	}
	if inputs <= 0 {
		inputs = DefaultMaxInputs
	}
	inputsBytes := c.MaxInputsBytes
	if inputsBytes <= 0 {
		inputsBytes = DefaultInputsBytes
	}
	budget := c.PlanBudget
	if budget <= 0 {
		budget = DefaultPlanBudget
	}
	uploadMax := c.UploadMaxBytes
	if uploadMax <= 0 {
		uploadMax = DefaultUploadBytes
	}
	s := &Server{resolver: c.Resolver, whatifSchema: c.WhatifSchema, plannerVersion: c.PlannerVersion, build: c.Build, selfCheck: c.SelfCheck, inputs: newWeighedLRU(defaultInputs, inputsBytes, entryBytes),
		plans: newWeighedLRU(defaultPlans, defaultResponseBytes, bodyBytes), sizes: newWeighedLRU(defaultSizes, defaultResponseBytes, bodyBytes),
		searches: newLRU[*SizeResponse](defaultSizes), opens: newWeighedLRU(defaultOpens, defaultResponseBytes, openBytes), curves: newLRU[*curveSet](defaultCurves), limits: newLRU[*limitEntry](defaultCurves),
		planSlots: make(chan struct{}, plans), inputSlots: make(chan struct{}, inputs), planBudget: budget, controllerPolicy: c.ControllerPolicy,
		uploader: c.Uploader, uploadMax: uploadMax, uploadSlots: make(chan struct{}, 1), uploadIdle: uploadIdle, uploadDeadline: uploadDeadline,
		longDeadline: LongRequestDeadline, ttftModel: c.TTFTModel, tpotModel: c.TPOTModel, noStratified: c.NoRankMixtureStratified,
		kvHold: c.RankMixtureKVHold, remainderSpread: c.RankMixtureRemainderSpread, minFitWindow: c.RankMixtureMinFitWindow,
		remainderServer: c.RankMixtureRemainderServer,
		tpotMinFitSteps: c.TPOTDistMinFitSteps, estimates: c.Estimates}
	s.playback = s.newPlayback(c.Playback)
	s.liveCtl = newLiveReplays()
	s.checks = newLRU[*SelfCheck](defaultLiveChecks)
	return s
}

// stratified is whether the rank mixture is priced with stratified service
// moments where a request does not say.
func (s *Server) stratified() bool {
	return whatif.DefaultRankMixtureStratified && !s.noStratified
}

// errBusy is a request past the server's bound on work in flight.
var errBusy = errors.New("the server is pricing as many requests as it takes at once; retry shortly")

// acquire takes a slot, or reports false at once when none is free.
func acquire(slots chan struct{}) bool {
	select {
	case slots <- struct{}{}:
		return true
	default:
		return false
	}
}

// Handler is the API's routes, each response they write with a Server-Timing
// header naming the time its stages took (Timing). A request the caller's
// wrapper refuses never reaches the routes and carries none. The caller wraps it in
// authentication where the bind needs it (Authenticator.Wrap), or in
// LoopbackOnly.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/inputs", s.handleInputs)
	mux.HandleFunc("POST /v1/plan", s.handlePlan)
	mux.HandleFunc("POST /v1/size", s.handleSize)
	mux.HandleFunc("POST /v1/report", s.handleReport)
	mux.HandleFunc("POST /v1/dayplan", s.handleDayPlan)
	mux.HandleFunc("POST /v1/backtest", s.handleBacktest)
	mux.HandleFunc("POST /v1/predict", s.handlePredict)
	mux.HandleFunc("POST /v1/compare", s.handleCompare)
	mux.HandleFunc("GET /v1/sources", s.handleSources)
	mux.HandleFunc("GET "+VersionPath, s.handleVersion)
	mux.HandleFunc("GET /v1/state/export", s.handleStateExport)
	mux.HandleFunc("POST "+StateImportPath, s.handleStateImport)
	mux.HandleFunc("GET /v1/replay", s.handlePlayback)
	mux.HandleFunc("POST /v1/replay", s.handlePlayback)
	mux.HandleFunc("POST "+UploadPath, s.handleUpload)
	mux.HandleFunc("GET /{$}", servePage)
	mux.HandleFunc("GET /page/", servePage)
	mux.HandleFunc("GET /panel", servePage)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, fmt.Errorf("%s %s: no such endpoint; the server serves POST /v1/inputs, POST /v1/plan, POST /v1/size, POST /v1/report, POST /v1/dayplan, GET /v1/sources, POST /v1/recordings, the page at / and the capacity panel at /panel",
			r.Method, r.URL.Path))
	})
	return timed(mux, time.Now)
}

// handleSources is GET /v1/sources: the sources the resolver reads, or none
// when it cannot list them.
func (s *Server) handleSources(w http.ResponseWriter, r *http.Request) {
	out := SourcesResponse{Namespaces: []string{}, Recordings: []string{}}
	if l, ok := s.resolver.(SourceLister); ok {
		var err error
		if out, err = l.Sources(r.Context()); err != nil {
			writeErr(w, err)
			return
		}
		if out.Namespaces == nil {
			out.Namespaces = []string{}
		}
		if out.Recordings == nil {
			out.Recordings = []string{}
		}
	}
	if s.uploader != nil {
		out.Upload = &UploadInfo{MaxBytes: int(s.uploadMax)}
	}
	out.Replay = s.playback != nil
	out.ControllerPolicy = s.controllerPolicy
	out.SchemaVersion = SchemaVersion
	body, err := marshal(out)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeBody(w, body)
}

// handleInputs is POST /v1/inputs: the source resolved, kept under its id,
// and answered with the caller's own source. A request answered before from
// the same version of its source (SourceIdentifier) is answered the same
// bytes without resolving it again, while the inputs they name are held;
// requests for one version at once share one resolve.
func (s *Server) handleInputs(w http.ResponseWriter, r *http.Request) {
	var req InputsRequest
	if !s.readLongJSON(w, r, &req, maxBody) {
		return
	}
	body, err := s.openInputs(r.Context(), req)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeBody(w, body)
}

// openInputs is POST /v1/inputs's answer to req: a reopen's lookup, else
// the source resolved and kept. Replay mode's snapshots are opened here too
// (playback.go), so that the page's own request for one is a lookup.
func (s *Server) openInputs(ctx context.Context, req InputsRequest) ([]byte, error) {
	var body []byte
	var err error
	endVersion := StageOf(ctx, StageVersion)
	key, version := s.openKey(ctx, req, "")
	endVersion()
	if key == "" {
		body, _, _, err = s.resolveInputs(ctx, req)
	} else if b, ok := s.reopened(key); ok {
		body = b
	} else {
		body, err = s.openFlight.doFor(ctx, key, func() ([]byte, error) {
			if b, ok := s.reopened(key); ok {
				return b, nil
			}
			b, id, keep, err := s.resolveInputs(ctx, req)
			if err != nil {
				return nil, err
			}
			if err := ctx.Err(); err != nil {
				// This caller's client is gone, and the body may say so (a
				// self-check stopped by it): the callers that share it ask
				// again, on their own (flight.doFor).
				return nil, err
			}
			// Kept only under the version the resolve read: a source that
			// moved between the version and the resolve is resolved again
			// next time. The check reads the source's marks alone where they
			// did not move: a rewrite that keeps them, or a source that moved
			// and came back, is not seen here, and the next reopen's version
			// is read in full.
			endAgain := StageOf(ctx, StageVersion)
			again, _ := s.openKey(ctx, req, version)
			endAgain()
			if keep && again == key {
				s.opens.add(key, &openEntry{id: id, body: b})
			}
			return b, nil
		})
	}
	return body, err
}

// openKey is the key an inputs request is answered again under, the request
// and its source's version, and the version; "" where the source has none.
// previous is SourceIdentifier's.
func (s *Server) openKey(ctx context.Context, req InputsRequest, previous string) (key, version string) {
	si, ok := s.resolver.(SourceIdentifier)
	if !ok || req.Source != nil && req.Source.Cycles != nil {
		return "", ""
	}
	version, ok = si.SourceVersion(ctx, req, previous)
	if !ok {
		return "", ""
	}
	return contentID("open", struct {
		Request InputsRequest
		Version string
	}{req, version}), version
}

// reopened is the body a request was answered under key, while the inputs
// it names are held, so that a plan on its id finds them; the entry is
// marked used, as the resolve that kept it marked it.
func (s *Server) reopened(key string) ([]byte, bool) {
	o, ok := s.opens.get(key)
	if !ok {
		return nil, false
	}
	if _, ok := s.inputs.get(o.id); !ok {
		return nil, false
	}
	return o.body, true
}

// resolveInputs resolves one inputs request on one of the server's input
// slots (errBusy with none free), keeps its entry under its inputs id, and
// returns the body to answer, that id, and whether the body may be answered
// again to the same request on the same version of the source (keep).
func (s *Server) resolveInputs(ctx context.Context, req InputsRequest) ([]byte, string, bool, error) {
	if !acquire(s.inputSlots) {
		return nil, "", false, errBusy
	}
	defer func() { <-s.inputSlots }()
	defer StageOf(ctx, StageResolve)()
	p, err := s.prepareInputs(req)
	if err != nil {
		return nil, "", false, err
	}
	res, err := s.resolver.Resolve(ctx, p.req)
	if err != nil {
		return nil, "", false, err
	}
	// A model neither the request nor the server asked for is the one the
	// fleet's class earns (whatif.ModelByClass): the source is read again
	// with it, as if asked, since its series are read only then.
	p, again, err := s.classed(p, &res.Inputs)
	if err == nil && again {
		res, err = s.resolver.Resolve(ctx, p.req)
	}
	if err != nil {
		return nil, "", false, err
	}
	return s.admitInputs(ctx, p, res)
}

// preparedInputs is an inputs request with the server's defaults read into
// it, and the main view's models it names; askedTTFT and askedTPOT are the
// models asked before "off" is read (pricedModel), and sel is the models
// its fleet's class picked (classed).
type preparedInputs struct {
	req                  InputsRequest
	check                bool
	model, tpotModel     string
	askedTTFT, askedTPOT string
	tpotSteps            int
	opts                 TTFTModelOptions
	sel                  ModelSelections
}

// classed is p with the models the class of doc's fleet picks where neither
// the request nor the server asked for one (SelectModelsFor), and whether
// the request moved, so that the source must be read again with them.
func (s *Server) classed(p preparedInputs, doc *InputsResponse) (preparedInputs, bool, error) {
	p.sel = SelectModelsFor(ClassOfInputs(doc), p.askedTTFT, p.askedTPOT)
	again := byClass(&p.req, p.sel)
	if again {
		p.model, p.tpotModel = p.req.TTFTModel, p.req.TPOTModel
		var err error
		if p.tpotSteps, err = s.tpotMinFitStepsOf(p.req); err == nil {
			p.opts, err = s.mainTTFTOptions(p.req)
		}
		if err != nil {
			return p, true, err
		}
	}
	if !p.sel.TTFT.Asked && p.sel.TTFT.Model != "" {
		// The table's chain, and a variant it prices without its modes,
		// which takes none of the server's.
		p.opts.Fallback = p.sel.TTFT.Fallback
		if p.sel.TTFT.NoModes {
			p.opts.KVHold, p.opts.RemainderSpread, p.opts.RemainderServer = false, false, false
		}
	}
	return p, again, nil
}

// prepareInputs reads the server's defaults into req: the self-check, and
// the main view's models and their options.
func (s *Server) prepareInputs(req InputsRequest) (preparedInputs, error) {
	check := s.selfCheck
	if req.SelfCheck != nil {
		check = *req.SelfCheck
	}
	req.SelfCheck = &check
	model, err := ttftModelOf(req.TTFTModel, s.ttftModel)
	if err != nil {
		return preparedInputs{}, err
	}
	tpotModel, err := tpotModelOf(req.TPOTModel, s.tpotModel)
	if err != nil {
		return preparedInputs{}, err
	}
	// "off" asks for the classic model over the class table: the table
	// reads it, and the source is read with no model.
	askedTTFT, askedTPOT := model, tpotModel
	model, tpotModel = pricedModel(model), pricedModel(tpotModel)
	req.TTFTModel, req.TPOTModel = model, tpotModel
	tpotSteps, err := s.tpotMinFitStepsOf(req)
	if err != nil {
		return preparedInputs{}, err
	}
	opts, err := s.mainTTFTOptions(req)
	if err != nil {
		return preparedInputs{}, err
	}
	return preparedInputs{req: req, check: check, model: model, tpotModel: tpotModel,
		askedTTFT: askedTTFT, askedTPOT: askedTPOT, tpotSteps: tpotSteps, opts: opts}, nil
}

// admitInputs is res, the source p resolved to, given its id, fitted with
// the main view's models, self-checked where p asks, and kept: the body to
// answer, the id, and whether the body may be answered again (keep).
func (s *Server) admitInputs(ctx context.Context, p preparedInputs, res *Resolved) ([]byte, string, bool, error) {
	req, check, model, tpotModel, tpotSteps, opts, sel := p.req, p.check, p.model, p.tpotModel, p.tpotSteps, p.opts, p.sel
	cut := false
	doc := res.Inputs
	doc.SchemaVersion, doc.WhatifSchema = SchemaVersion, s.whatifSchema
	doc.InputsID = contentID("inputs", res.Content)
	doc.Measured = BusiestHourMeasured(res.Series, res.Latency)
	var mm *mainMixture
	stratified := stratifiedOf(req.RankMixtureStratified, s.stratified())
	if model != "" {
		// The same source priced with the model is another entry: its id
		// names the model.
		doc.InputsID = contentID("inputs", struct {
			Content   any
			TTFTModel string
		}{res.Content, model})
		opts.Stratified = stratified
		endFit := StageOf(ctx, StageFitTTFT)
		mm = fitMainMixtureOf(&inputsEntry{doc: doc, series: res.Series, latency: res.Latency, mixture: res.Mixture, engine: res.Engine},
			opts)
		endFit()
		info := mm.info
		doc.TTFTModel = &info
	}
	var mt *mainTPOT
	if tpotModel != "" {
		// So is the source priced with the TPOT model: its id names both.
		doc.InputsID = contentID("inputs", struct {
			Content              any
			TTFTModel, TPOTModel string
		}{res.Content, model, tpotModel})
		endFit := StageOf(ctx, StageFitTPOT)
		mt = fitMainTPOT(&inputsEntry{doc: doc, series: res.Series, latency: res.Latency, decode: res.Decode, engine: res.Engine}, tpotModel, tpotSteps)
		endFit()
		info := mt.info
		doc.TPOTModel = &info
	}
	if tpotModel != "" && tpotSteps > 0 {
		// And so is the distribution fitted on another fewest steps.
		doc.InputsID = contentID("inputs", struct {
			ID                  string
			TPOTDistMinFitSteps int
		}{doc.InputsID, tpotSteps})
	}
	if model != "" && !stratified {
		// And so is the model read from each rank's own draws.
		doc.InputsID = contentID("inputs", struct {
			ID           string
			Unstratified bool
		}{doc.InputsID, true})
	}
	if model != "" && opts.moved() {
		// And so is the model fitted with the variant's modes or another
		// shortest fit window.
		doc.InputsID = contentID("inputs", struct {
			ID                      string
			KVHold, RemainderSpread bool
			MinFitWindow            time.Duration
		}{doc.InputsID, opts.KVHold, opts.RemainderSpread, opts.MinFitWindow})
	}
	if model != "" && opts.Fallback != "" {
		// And so is the model with the table's fallback behind it.
		doc.InputsID = contentID("inputs", struct {
			ID       string
			Fallback string
		}{doc.InputsID, opts.Fallback})
	}
	if model != "" && opts.RemainderServer {
		// And so is the remainder drawn from the pods' API servers, hashed
		// apart so every inputsId without it stays as it was.
		doc.InputsID = contentID("inputs", struct {
			ID              string
			RemainderServer bool
		}{doc.InputsID, true})
	}
	// The models as fitted: one that abstained is named as the classic one
	// that priced in its place; none where neither latency chose a model.
	doc.Models = sel.Shown(sel.PricedBy(doc.TTFTModel, doc.TPOTModel))
	if check && (doc.Source.Kind == SourceRecording || doc.Source.Kind == SourcePrometheus) {
		// The self-check is bounded as a plan is; out of time it is not run,
		// and the inputs are still answered.
		// A live window's self-check is scored on its anchor's span
		// (Resolved.Check): the same span, folds and terms are the same
		// self-check, answered again until the anchor moves.
		ckey := ""
		if c := res.Check; c != nil && c.Key != "" {
			ckey = contentID("selfcheck", struct{ Key, Version, TPOTModel string }{c.Key, s.plannerVersion, tpotModel})
		}
		if sc, ok := s.checks.get(ckey); ok && ckey != "" {
			doc.SelfCheck = sc
		} else {
			sctx, cancel := context.WithTimeoutCause(ctx, s.planBudget, errPlanBudget)
			endCheck := StageOf(ctx, StageSelfCheck)
			doc.SelfCheck = SelfCheckOf(sctx, res, SelfCheckInfo{PlannerVersion: s.plannerVersion, TPOTModel: tpotModel})
			endCheck()
			// A self-check cut short by the budget or the request's end is this
			// answer's, not the source's: it is not answered again.
			cut = sctx.Err() != nil
			cancel()
			if ckey != "" && !cut {
				s.checks.put(ckey, doc.SelfCheck)
			}
		}
	}
	// The entry kept is the first caller's, but each caller is answered with
	// its own source: two recordings of the same bytes share an id, not a
	// name.
	e := &inputsEntry{id: doc.InputsID, doc: doc, pricer: res.Pricer, series: res.Series, latency: res.Latency,
		config: res.Config, bytes: res.Bytes, mixture: res.Mixture, decode: res.Decode, engine: res.Engine, ttftModel: mm, tpotModel: mt}
	// A fleet with no prefill role: the aggregated models its day plans,
	// sizes and plans price on, fitted once, when first asked.
	e.agg = &aggOnce{}
	s.inputs.add(doc.InputsID, withTrendsCache(e))
	body, err := marshal(doc)
	if err != nil {
		return nil, "", false, err
	}
	return body, doc.InputsID, !cut, nil
}

// handlePlan is POST /v1/plan: the scenario priced, or its cached bytes.
func (s *Server) handlePlan(w http.ResponseWriter, r *http.Request) {
	var req PlanRequest
	if !s.readLongJSON(w, r, &req, maxBody) {
		return
	}
	body, err := s.plan(r.Context(), req)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeBody(w, body)
}

// errUnknownInputs is an inputsId the server does not hold.
var errUnknownInputs = errors.New("unknown inputsId: resolve the source with POST /v1/inputs (ids are kept while in use, the least used dropped first)")

// plan prices req and returns the response body: from the cache when the same
// scenario was priced before, so the same scenario has the same bytes. A
// plan not cached is priced once however many ask for it at once, takes one
// of the server's plan slots (errBusy with none free), and stops between
// figures once ctx ends.
func (s *Server) plan(ctx context.Context, req PlanRequest) ([]byte, error) {
	return s.planHolding(ctx, req, false)
}

// planHolding is plan for a caller that may already hold a plan slot (held):
// a size prices its answer's plan on the slot its search took. A held caller
// that joined a plan already in flight shares that plan's result; when its
// leader, holding no slot, was turned away busy, the held caller asks once
// more and, with no plan in flight then, prices it on its own slot. So a
// finished search is lost to a busy server only when another request for the
// same plan is turned away busy twice in a row.
func (s *Server) planHolding(ctx context.Context, req PlanRequest, held bool) ([]byte, error) {
	body, err := s.planOnce(ctx, req, held)
	if held && errors.Is(err, errBusy) {
		body, err = s.planOnce(ctx, req, held)
	}
	return body, err
}

// planOnce is one ask of planHolding.
func (s *Server) planOnce(ctx context.Context, req PlanRequest, held bool) ([]byte, error) {
	e, ok := s.inputs.get(req.InputsID)
	if !ok {
		return nil, errUnknownInputs
	}
	sc, err := scenarioOf(&e.doc, req)
	if err != nil {
		return nil, err
	}
	id := contentID("scenario", sc)
	if b, ok := s.plans.get(id); ok {
		return b, nil
	}
	return s.planFlight.doFor(ctx, id, func() ([]byte, error) {
		if b, ok := s.plans.get(id); ok {
			return b, nil
		}
		if !held {
			if !acquire(s.planSlots) {
				return nil, errBusy
			}
			defer func() { <-s.planSlots }()
		}
		endPlan := StageOf(ctx, StagePlan)
		out, err := s.planWithin(ctx, &planner{s: s, e: e, sc: sc})
		endPlan()
		if err != nil {
			return nil, err
		}
		if out.Aggregated, err = planAggregatedOf(e, sc); err != nil {
			return nil, err
		}
		out.ScenarioID = id
		body, err := marshal(out)
		if err != nil {
			return nil, err
		}
		return s.plans.add(id, body), nil
	})
}

// planWithin prices p within the server's plan budget: past it, the plan
// stops at its next figure and is a BudgetError. A request that ended first
// is its context's error, as before.
func (s *Server) planWithin(ctx context.Context, p *planner) (*PlanResponse, error) {
	bctx, cancel := context.WithTimeoutCause(ctx, s.planBudget, errPlanBudget)
	defer cancel()
	out, err := p.plan(bctx)
	// Only the budget's own end is a BudgetError: an error the plan returned
	// for another reason as the budget ran out (a knob refused, a fleet that
	// failed) is that error.
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil && errors.Is(context.Cause(bctx), errPlanBudget) {
		return nil, BudgetError{Budget: s.planBudget}
	}
	return out, err
}

// LoopbackOnly answers only requests addressed to a loopback name, by the
// rule CheckListen binds by (isLoopback: localhost, 127.0.0.0/8, ::1, with
// any port): a server with no authentication must not answer a page that
// rebinds its own name to 127.0.0.1. Others are 403.
func LoopbackOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if !isLoopback(strings.Trim(host, "[]")) {
			writeError(w, http.StatusForbidden, fmt.Errorf("host %q: this server answers loopback names only (localhost, 127.0.0.0/8, [::1])", r.Host))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// readLongJSON is readJSONUpTo for a request that computes: once the body is
// read, within the server's read timeout, the connection's write deadline
// moves to longDeadline from now (LongRequestDeadline). The read deadline is
// left alone: once the body is read the server clears it, and its read of
// the idle connection ends the request's context when the client leaves. A
// recorder in a test has no connection to set a deadline on.
func (s *Server) readLongJSON(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	if !readJSONUpTo(w, r, v, limit) {
		return false
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(s.longDeadline))
	return true
}

// readJSONUpTo reads the request body into v strictly: a media type other
// than application/json (none included, so that no form a page posts across
// sites is read) is 415; an unknown field, a second value, or a body past
// limit bytes (maxBody for most routes) is a 400.
func readJSONUpTo(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, fmt.Errorf("content type %q, want application/json", r.Header.Get("Content-Type")))
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("request body: %w", err))
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, errors.New("request body: more than one JSON value"))
		return false
	}
	return true
}

// marshal is v as indented JSON with a final newline, HTML left unescaped.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// writeBody writes a JSON body with 200.
func writeBody(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}

// writeErr writes err with its status: 400 for the caller's input, 404 for
// an unknown inputsId, 413 for an upload past a bound, 503 for a busy server (with Retry-After), a plan past
// the plan budget (reason PlanBudgetExceeded) or a request that ended, 500
// for anything else.
func writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.As(err, new(ConfigMismatchError)):
		writeErrorReason(w, http.StatusBadRequest, err, ReasonConfigMismatch)
	case errors.As(err, new(NewerStateError)):
		writeErrorReason(w, http.StatusConflict, err, ReasonNewerState)
	case IsInputError(err):
		writeError(w, http.StatusBadRequest, err)
	case errors.Is(err, errUnknownInputs):
		writeError(w, http.StatusNotFound, err)
	case errors.As(err, new(ForbiddenError)):
		writeError(w, http.StatusForbidden, err)
	case errors.As(err, new(TooLargeError)):
		writeError(w, http.StatusRequestEntityTooLarge, err)
	case errors.Is(err, errBusy):
		w.Header().Set("Retry-After", retryAfterSeconds)
		writeError(w, http.StatusServiceUnavailable, err)
	case errors.As(err, new(BudgetError)):
		writeErrorReason(w, http.StatusServiceUnavailable, err, ReasonPlanBudgetExceeded)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusServiceUnavailable, fmt.Errorf("the request ended before it was priced: %w", err))
	default:
		writeError(w, http.StatusInternalServerError, err)
	}
}

// writeError writes an ErrorResponse.
func writeError(w http.ResponseWriter, status int, err error) {
	writeErrorReason(w, status, err, "")
}

// writeErrorReason writes an ErrorResponse with its reason, "" for none.
func writeErrorReason(w http.ResponseWriter, status int, err error, reason string) {
	body, merr := marshal(ErrorResponse{SchemaVersion: SchemaVersion, Error: err.Error(), Reason: reason})
	if merr != nil {
		body = []byte(`{"error": "internal"}` + "\n")
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
