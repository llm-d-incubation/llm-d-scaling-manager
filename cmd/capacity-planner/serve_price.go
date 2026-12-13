package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The capacity planner's API (whatifapi) prices on the CLI's own code paths:
// a scenario's fleet is the fleet slo-to-rate and replicas-to-slo would read
// with the flags its knobs stand for, and each figure is the one those
// commands print. This file is that wiring; it adds no arithmetic.

// defaultWindow is a Prometheus source's window when the request names none:
// the last hour, ending now.
const defaultWindow = time.Hour

// servedSources resolves inputs from the server's sources: its Prometheus,
// read with capture's flags, and its recordings directory.
type servedSources struct {
	window     captureFlags
	recordings string
	warn       io.Writer
	// now is the clock a default window ends at; time.Now when nil.
	now func() time.Time
	// allowed is the namespaces a prometheus source may read, and
	// namespaceAllowed, with --auth=kubernetes, whether the request's user may
	// read one (whatifapi.Authenticator.NamespaceAllowed); nil with no auth.
	allowed          []string
	namespaceAllowed func(ctx context.Context, namespace string) error
	// uploads is the recordings uploaded (--allow-upload), nil with none;
	// maxUploadWeight bounds what one of them may keep loaded, in the
	// weight the inputs cache counts (--inputs-cache-size).
	uploads         *uploadStore
	maxUploadWeight int
	// experimentalTTFT is serve's --experimental-ttft: every source is read
	// with the experimental TTFT model, as if each request asked for it.
	experimentalTTFT bool
	// rankMixture and tpotDistribution are serve's --experimental-ttft=v2
	// and --experimental-tpot=v2: every source also gives the cycles the
	// experimental backtest models read (experimentalSeries).
	rankMixture, tpotDistribution bool
	// replay is serve's opt-in replay switches, each on for every source
	// (serve_replay.go).
	replay replayDefaults
	// onPass, when set, is called as each pass over a recording file opens,
	// with the pass's count (recordingSource.onPass): a test's hook.
	onPass func(pass int)
	// onOpen, when set, is called with a recording's path after the path is
	// checked and before the file is opened: a test's hook to swap the file.
	onOpen func(path string)
	// hashes bounds the versions hashed at once (SourceVersion), made once
	// by hashOnce.
	hashes   versionSlots
	hashOnce sync.Once
	// sloTTFT and sloTPOT are serve's --ttft-target and --tpot-target, set
	// on a source whose policy sets none (withServerSLO); nil when not
	// given.
	sloTTFT, sloTPOT *whatifapi.PolicyObjective
	// states is the replays kept (serve_states.go).
	states stateCache
	// windows is the Prometheus windows last captured, which the
	// controller is replayed over (serve_controller.go).
	windows windowCache
	// lives is the live windows and what was read of each Prometheus
	// window (serve_live_window.go); cacheDir is where that is kept on
	// disk, "" for memory only (--cache-dir, --no-cache).
	lives    liveWindows
	cacheDir string
	// learned is the live windows' learned states (serve_learned.go);
	// learnCap and shownSpan, when set, are the longest span one learns
	// over and the span the page shows, in place of
	// whatifapi.LearnedAnchorCap and defaultWindow: a test's.
	learned             learnedStates
	learnCap, shownSpan time.Duration
	// stateFile is --state-file as read and checked at start, and
	// stateFilePath its path; nil with none, or one refused (warmStart).
	stateFile     *learnedFile
	stateFilePath string
}

// apiError is a CLI error as the API's: a usage or input error is the
// caller's (400), anything else the server's.
func apiError(err error) error {
	var u usageError
	if errors.As(err, &u) {
		return whatifapi.InputError{Err: err}
	}
	return err
}

// Resolve reads the source, replays it to the cycle, and reads the fleet at
// the recorded counts as the CLI would, the TTFT at the policy's statistic.
func (s *servedSources) Resolve(ctx context.Context, req whatifapi.InputsRequest) (*whatifapi.Resolved, error) {
	res, _, err := s.resolveAt(ctx, req, nil)
	if src := req.Source; src != nil && src.Kind == whatifapi.SourcePrometheus && src.From == "" {
		// The live window's read ended: answered again for a while, or,
		// failed, dropped (liveDone).
		ns := s.window.namespace
		if src.Namespace != "" {
			ns = src.Namespace
		}
		if err == nil && res.Inputs.Source.From != nil && res.Inputs.Source.To != nil {
			s.liveDone(ns, *res.Inputs.Source.From, *res.Inputs.Source.To, true)
		} else {
			s.liveDone(ns, time.Time{}, time.Time{}, false)
		}
	}
	return res, err
}

// resolveAt is Resolve, and with also, the earlier cycles of a recording it
// picks given req's, each of them resolved as Resolve resolves req at that
// cycle, from the same replay (servedSources.ResolveCycles).
func (s *servedSources) resolveAt(ctx context.Context, req whatifapi.InputsRequest, also func(cycle int) []int) (*whatifapi.Resolved, map[int]*whatifapi.Resolved, error) {
	f := answerFlags{tpotAnalyticTail: plannerTPOTAnalyticTail, question: "serve", cycle: "last", model: req.Model, variant: req.DecodeVariant, prefillVariant: req.PrefillVariant,
		serveSelfCheck: req.SelfCheck != nil && *req.SelfCheck,
		seed:           whatif.DefaultResampling().Seed, vpPlateau: req.PrefillVPPlateau, hitAtCount: req.PrefillHitAtCount,
		vpServiceLine: req.PrefillVPServiceLine, chunkedTailPS: req.PrefillChunkedTailPS, queueTail: req.PrefillQueueTail, prefillV3: req.PrefillV3, fLoadCurve: req.PrefillFLoadCurve, decodeLoopGain: req.DecodeLoopGain,
		experimentalTTFT: req.ExperimentalTTFT || s.experimentalTTFT, set: map[string]bool{}, warn: s.warn, priceRouterWait: whatif.DefaultPriceRouterWait,
		routerWaitInPrefill: plannerRouterWaitInPrefill, psOnsets: whatif.DefaultPSOnsets, chargeDecodeGate: whatif.DefaultChargeDecodeGate, imbalanceAcrossCounts: plannerImbalanceAcrossCounts, loadAwareRouter: whatif.DefaultPlannerLoadAwareRouter}

	f.replayFleet = whatifapi.InPlayback(ctx)
	s.replay.apply(&f)
	// Every reader of the source reads the replay's own pass: the check and
	// the replay are the only two.
	f.readSeries = &learnreplay.SeriesWant{Latency: true, Mixture: s.rankMixture || req.TTFTModel != "",
		Decode: s.tpotDistribution || req.TPOTModel != ""}
	src := whatifapi.SourceRequest{Kind: whatifapi.SourcePrometheus}
	if req.Source != nil {
		src = *req.Source
	}
	info := whatifapi.SourceInfo{Kind: src.Kind}
	f.hint, f.hintSet = hintAPIPrometheus, true
	if src.Kind == whatifapi.SourceRecording {
		f.hint = hintAPIRecording
	}
	var hide string
	uploaded := false
	switch src.Kind {
	case whatifapi.SourceRecording:
		path, release, err := s.recordingPath(src)
		if err != nil {
			return nil, nil, err
		}
		if release != nil {
			uploaded = true
			defer release()
		}
		// The name was a regular file when checked; what is opened is judged
		// again, as opened (openRecording).
		f.recording, f.regularOnly, hide, info.Name = path, true, path, src.Name
		if src.Cycle > 0 {
			f.cycle = strconv.Itoa(src.Cycle)
		}
		if s.onOpen != nil {
			s.onOpen(path)
		}
	case whatifapi.SourcePrometheus:
		if err := s.windowOf(ctx, &f, src); err != nil {
			return nil, nil, err
		}
	default:
		return nil, nil, whatifapi.InputErrorf("source.kind %q, want %s or %s", src.Kind, whatifapi.SourcePrometheus, whatifapi.SourceRecording)
	}
	endSource := whatifapi.StageOf(ctx, whatifapi.StageSource)
	name, data, err := f.recordingSource(ctx)
	endSource()
	if err != nil {
		return nil, nil, hidePath(apiError(err), hide, info.Name)
	}
	defer func() { _ = data.Close() }()
	data.onPass = s.onPass
	if src.Cycles != nil {
		data.open = learnreplay.CyclesOf(data.open, src.Cycles.Keeps)
	}
	if also != nil {
		f.snapshotPick, f.serveSelfCheck = also, false
	}
	key := s.stateKey(ctx, &f, src, data)
	if key != "" {
		// Kept, the replay serves a later resolve with a model too.
		want := seriesWantAll
		f.readSeries = &want
	}
	var st *learnreplay.State
	if f.chartFrom.IsZero() {
		st, err = s.statesOf(ctx, key, name, &f, data)
	} else {
		st, err = s.learnedStateOf(ctx, name, &f, data)
	}
	if err != nil {
		return nil, nil, hidePath(apiError(err), hide, info.Name)
	}
	if o := f.captured; o != nil {
		s.windows.keep(f.window.namespace, o.from, o.to, data.data)
		info.Prometheus = redactedURL(f.window.prometheus)
		from, to := o.from, o.to
		if !f.chartFrom.IsZero() {
			// The window shown; the state learned from o.from.
			from = f.chartFrom
		}
		info.From, info.To = &from, &to
		if f.read != nil {
			info.Read = f.read.windowRead(from, to, s.clock(), s.liveFreshness())
		}
		info.Learned = f.learned
	}
	// one is the source resolved at a state read: the fleet, then the
	// experimental models' cycles.
	one := func(st *learnreplay.State) (*whatifapi.Resolved, error, error) {
		at := info
		at.Cycle, at.TotalCycles, at.FirstAt, at.LastAt = st.Cycle, st.Cycles, st.FirstAt, st.At
		res, err := s.resolved(ctx, &f, st, data, at)
		var serr error
		if err == nil {
			endV2 := whatifapi.StageOf(ctx, whatifapi.StageV2Series)
			serr = s.experimentalSeries(data, f.seriesSet, res, req.TTFTModel != "", req.TPOTModel != "")
			endV2()
			res.TPOTModel = req.TPOTModel
		}
		return res, err, serr
	}
	res, err, serr := one(st)
	var early map[int]*whatifapi.Resolved
	if err == nil && serr == nil && also != nil {
		early = make(map[int]*whatifapi.Resolved, len(f.snapshots))
		for _, c := range slices.Sorted(maps.Keys(f.snapshots)) {
			if early[c], err, serr = one(f.snapshots[c]); err != nil || serr != nil {
				break
			}
		}
	}
	// The series, and the experimental models' after it, are the last
	// passes: a file changed under them is refused, and nothing is kept
	// under the content id its first pass summed.
	if cerr := data.unchanged(); cerr != nil {
		return nil, nil, hidePath(apiError(cerr), hide, info.Name)
	}
	s.keepStates(key, &f, st, data)
	if err == nil && uploaded && s.maxUploadWeight > 0 && res.Bytes > s.maxUploadWeight {
		return nil, nil, whatifapi.TooLargeError{Err: fmt.Errorf("%s: loaded, it takes an estimated %s of memory, more than this server keeps for loaded sources "+
			"(--inputs-cache-size %s): load a shorter recording, or ask whoever runs the planner to raise --inputs-cache-size",
			info.Name, whatifapi.Quantity(int64(res.Bytes)), whatifapi.Quantity(int64(s.maxUploadWeight)))}
	}
	if serr != nil {
		return nil, nil, hidePath(apiError(serr), hide, info.Name)
	}
	if err != nil {
		return nil, nil, err
	}
	return res, early, nil
}

// ResolveCycles is Resolve of req's recording at its cycle and at each of
// the earlier cycles also picks given it, from one replay: the replay reads
// the state at every one of them as it passes (learnreplay.StatesRead), as
// a self-check reads its folds', and each is then resolved as Resolve
// resolves req at that cycle. The request is never self-checked. A cycle at
// or past req's, or below 1, is not read and is absent from the answer.
func (s *servedSources) ResolveCycles(ctx context.Context, req whatifapi.InputsRequest, also func(cycle int) []int) (*whatifapi.Resolved, map[int]*whatifapi.Resolved, error) {
	if req.Source == nil || req.Source.Kind != whatifapi.SourceRecording {
		return nil, nil, whatifapi.InputErrorf("cycles are read from a recording source")
	}
	if also == nil {
		also = func(int) []int { return nil }
	}
	off := false
	req.SelfCheck = &off
	return s.resolveAt(ctx, req, also)
}

// experimentalSeries reads, where serve prices every backtest with an
// experimental model (--experimental-ttft=v2, --experimental-tpot=v2), the
// cycles that model reads and the engines' flags it takes: the CLI's
// backtest reads the same (rankMixture, tpotDistribution). Neither changes
// the inputs' content id. ttftModel and tpotModel say the request asked for
// the experimental TTFT or TPOT model (whatifapi.InputsRequest.TTFTModel,
// TPOTModel), which read the same series. The cycles are the ones the
// replay's own pass collected (set), and are read in a pass of their own
// over data only where set does not hold them. A fleet with no prefill role
// reads the rank mixture's cycles whatever was asked: its day plan and its
// size are priced on the aggregated models fitted on them.
func (s *servedSources) experimentalSeries(data *recordingSource, set *learnreplay.SeriesSet, res *whatifapi.Resolved, ttftModel, tpotModel bool) error {
	if s.rankMixture || ttftModel || res.Inputs.Fleet.Prefill == nil {
		if err := rankMixtureOf(set, data.open, res); err != nil {
			return err
		}
		res.Engine.PrefillSlots = prefillSlotsOf(res)
		res.Engine.Aggregated = aggEngineOf(res)
	}
	if s.tpotDistribution || tpotModel {
		if err := decodeSeriesOf(set, data.open, res); err != nil {
			return err
		}
		res.Engine.DecodeSlots, res.Engine.SpecTokens = decodeEngineOf(res)
	}
	return nil
}

// recordingPath is the recording a source names: an upload's name, looked
// up and never joined to a path, or a file name in the recordings directory,
// never a path. For an upload, release is non-nil and the caller calls it
// when the load ends: until then the file is kept (uploadStore.load).
func (s *servedSources) recordingPath(src whatifapi.SourceRequest) (path string, release func(), err error) {
	if s.uploads != nil && strings.HasPrefix(src.Name, uploadPrefix) {
		if err := recordingFields(src); err != nil {
			return "", nil, err
		}
		path, release, ok := s.uploads.load(src.Name)
		if !ok {
			return "", nil, whatifapi.InputErrorf("source.name %q: no such upload: the server keeps the last %d uploads until it stops; upload it again",
				src.Name, maxKeptUploads)
		}
		return path, release, nil
	}
	if s.recordings == "" {
		return "", nil, whatifapi.InputErrorf("source.kind recording: the server reads no recordings (--recordings)")
	}
	if err := recordingFields(src); err != nil {
		return "", nil, err
	}
	if !recordingName(src.Name) {
		return "", nil, whatifapi.InputErrorf("source.name %q: want a file name in the server's recordings directory, not a path", src.Name)
	}
	path, ok := s.recordingFile(src.Name)
	if !ok {
		return "", nil, whatifapi.InputErrorf("source.name %q: no such recording in the server's recordings directory", src.Name)
	}
	return path, nil, nil
}

// recordingFields refuses the fields a recording source does not take, and a
// negative cycle.
func recordingFields(src whatifapi.SourceRequest) error {
	switch {
	case src.Namespace != "" || src.From != "" || src.To != "":
		return whatifapi.InputErrorf("source.namespace, from and to are a prometheus source's")
	case src.Cycle < 0:
		return whatifapi.InputErrorf("source.cycle %d, want a cycle from 1, or 0 for the last", src.Cycle)
	}
	return nil
}

// recordingName reports whether name is one a recording source may give: a
// file name, not a path, and not hidden.
func recordingName(name string) bool {
	return name != "" && name == filepath.Base(name) && !strings.ContainsAny(name, `/\:`) && !strings.HasPrefix(name, ".")
}

// recordingFile is name's path in the recordings directory, and whether it
// is a regular file there, a symbolic link followed.
func (s *servedSources) recordingFile(name string) (string, bool) {
	path := filepath.Join(s.recordings, name)
	fi, err := os.Stat(path)
	return path, err == nil && fi.Mode().IsRegular()
}

// maxListedRecordings bounds the recordings GET /v1/sources lists.
const maxListedRecordings = 1000

// Sources is what the server reads, for the page's source picker: whether it
// reads a Prometheus and in which namespaces, and the recordings a recording
// source may name: every name in --recordings that recordingPath accepts (a
// regular file, a link followed, under a name that is no path and not
// hidden), so that nothing listed is refused when picked. The uploads kept
// come first, newest first.
func (s *servedSources) Sources(context.Context) (whatifapi.SourcesResponse, error) {
	out := whatifapi.SourcesResponse{Prometheus: s.window.prometheus != "", Namespaces: slices.Clone(s.allowed), Recordings: []string{}}
	if out.Prometheus {
		out.Namespace = s.window.namespace
		if out.Namespace == "" && len(s.allowed) > 0 {
			out.Namespace = s.allowed[0]
		}
	}
	if s.uploads != nil {
		out.Uploads = s.uploads.list()
		for _, l := range out.Uploads {
			out.Recordings = append(out.Recordings, l.Name)
		}
	}
	if s.recordings == "" {
		return out, nil
	}
	entries, err := os.ReadDir(s.recordings)
	if err != nil {
		// The error would name the server's path: say only that it failed,
		// and log it where there is a log.
		if s.warn != nil {
			fmt.Fprintf(s.warn, "capacity-planner: listing recordings: %v\n", err)
		}
		return out, errors.New("the server could not list its recordings directory; see its log")
	}
	for _, e := range entries {
		// A directory is never a recording; a link is stat'ed below.
		if e.IsDir() || !recordingName(e.Name()) {
			continue
		}
		if _, ok := s.recordingFile(e.Name()); !ok {
			continue
		}
		if len(out.Recordings) == maxListedRecordings {
			out.RecordingsTruncated = true
			break
		}
		out.Recordings = append(out.Recordings, e.Name())
	}
	return out, nil
}

// checkNamespace refuses a namespace a request may not read through the
// server's Prometheus: one that is no DNS-1123 label, one not among the
// allowed, or, with Kubernetes authentication, one whose Pods the user may
// not get.
func (s *servedSources) checkNamespace(ctx context.Context, ns string) error {
	if errs := validation.IsDNS1123Label(ns); len(errs) > 0 {
		return whatifapi.InputErrorf("source.namespace %q: %s", ns, strings.Join(errs, "; "))
	}
	if !slices.Contains(s.allowed, ns) {
		return whatifapi.ForbiddenError{Err: fmt.Errorf("namespace %s: this server reads %s only (--allowed-namespaces)", ns, strings.Join(s.allowed, ", "))}
	}
	if s.namespaceAllowed != nil {
		return s.namespaceAllowed(ctx, ns)
	}
	return nil
}

// windowOf sets f to read a Prometheus window: the server's Prometheus and
// role map, the request's namespace (else the server's), checked
// (checkNamespace), and window (else the last hour, ending now).
func (s *servedSources) windowOf(ctx context.Context, f *answerFlags, src whatifapi.SourceRequest) error {
	switch {
	case s.window.prometheus == "":
		return whatifapi.InputErrorf("source.kind prometheus: the server reads no Prometheus (--prometheus)")
	case src.Name != "" || src.Cycle != 0:
		return whatifapi.InputErrorf("source.name and cycle are a recording source's")
	case (src.From == "") != (src.To == ""):
		return whatifapi.InputErrorf("source.from and source.to: give both, or neither for the last hour")
	}
	f.window = s.window
	if src.Namespace != "" {
		f.window.namespace = src.Namespace
	}
	if err := s.checkNamespace(ctx, f.window.namespace); err != nil {
		return err
	}
	f.window.from, f.window.to = src.From, src.To
	f.held, f.rangeSlots = s.heldFor(f.window.prometheus, f.window.namespace), s.rangeSlots()
	if src.From == "" {
		// The live window: the last hour is shown, and the capture reads
		// from its anchor (serve_learned.go).
		from, to := s.liveEnds(f.window.namespace, true)
		anchor := s.anchorFor(f.held, f.window.prometheus, f.window.namespace, from, to)
		f.chartFrom = from
		f.window.from, f.window.to = anchor.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano)
	}
	f.batchCap = int64(s.window.batchCap)
	return nil
}

// hidePath replaces the server's path to a recording in err by its name: an
// error names no server path.
func hidePath(err error, path, name string) error {
	if path == "" || err == nil || !strings.Contains(err.Error(), path) {
		return err
	}
	msg := errors.New(strings.ReplaceAll(err.Error(), path, name))
	if whatifapi.IsInputError(err) {
		return whatifapi.InputError{Err: msg}
	}
	return msg
}

// resolved reads the fleet from st as the CLI would at the recorded counts,
// and names the inputs by content: the recording's bytes, the cycle, the model
// and the variants.
func (s *servedSources) resolved(ctx context.Context, f *answerFlags, st *learnreplay.State, data *recordingSource, info whatifapi.SourceInfo) (*whatifapi.Resolved, error) {
	variants, err := f.decodeVariants(st)
	if err != nil {
		return nil, apiError(err)
	}
	if len(variants) != 1 {
		names := make([]string, len(variants))
		for i, pv := range variants {
			names[i] = pv.state.Variant
		}
		field := "decodeVariant"
		if f.replayFleet {
			field = "--" + replayDecodeVariantFlag
		}
		return nil, whatifapi.InputErrorf("the model has %d decode variants (%s) at cycle %d; a plan prices one P/D fleet: name one with %s%s",
			len(variants), strings.Join(names, ", "), st.Cycle, field, noRoleHint(variants))
	}
	ps, err := f.prefillState(st)
	if err != nil {
		return nil, apiError(err)
	}
	q := ttftQuestion{}
	q.policyPercentile(st)
	if q.q == 0 {
		q = ttftQuestion{q: 0.9}
	}
	endFleets := whatifapi.StageOf(ctx, whatifapi.StageFleets)
	fleets, err := f.ttftFleets(st, q, variants)
	endFleets()
	if err != nil {
		return nil, apiError(err)
	}
	sum := data.sum
	prefill := ""
	if ps != nil {
		prefill = ps.Variant
	}
	content := strings.Join([]string{hex.EncodeToString(sum[:]), st.Namespace, st.ModelID, strconv.Itoa(st.Cycle), prefill,
		variants[0].state.Variant, f.prefillVariant, f.variant}, "\x00")
	endSeries := whatifapi.StageOf(ctx, whatifapi.StageSeries)
	series, latency, err := f.seriesAndLatency(data.open, st, learnreplay.SeriesVariants{Prefill: prefill, Decode: variants[0].state.Variant})
	endSeries()
	if err != nil {
		return nil, apiError(err)
	}
	if why := whatifapi.EngineRowsShort(series); why != "" {
		// Every per-replica rate and knee would read low by the ranks the
		// rows leave out (issue llm-d-incubation/llm-d-scaling-manager#331).
		return nil, whatifapi.InputErrorf("%s; the planner reads a replica as its engine rows, so it prices nothing from this %s; %s", why, whatifapi.SourceNoun(info.Kind), engineRowsFix)
	}
	if !f.chartFrom.IsZero() && len(series) > 0 {
		// A live window: its cycles are the window shown's, of a state
		// learned from the anchor (serve_learned.go).
		info.Cycle, info.TotalCycles, info.FirstAt = len(series), len(series), series[0].At
	}
	pricer := &servedState{st: st, decodeVariant: f.variant, prefillVariant: f.prefillVariant, hint: f.hintSource(),
		imbalanceAcrossCounts: plannerImbalanceAcrossCounts, loadAwareRouter: whatif.DefaultPlannerLoadAwareRouter,
		experimentalTTFT: f.experimentalTTFT, vpServiceLine: f.vpServiceLine, chunkedTailPS: f.chunkedTailPS, queueTail: f.queueTail, prefillV3: f.prefillV3, fLoadCurve: f.fLoadCurve,
		decodeLoopGain: f.decodeLoopGain}
	res := &whatifapi.Resolved{
		Inputs:  inputsDoc(f, st, &variants[0], ps, fleets[0], info, series),
		Content: content,
		Pricer:  pricer,
		Series:  series,
		Latency: latency,
	}
	res.Inputs.Policy = withServerSLO(res.Inputs.Policy, s.sloTTFT, s.sloTPOT)
	res.Config = runConfigOf(st, variants[0].state.Variant, prefill)
	class := classSignalsOf(st, variants[0].state.Variant, ps)
	res.Inputs.ClassSignals = &class
	if f.selfCheckOn() {
		res.Folds, res.PlannerVersion = f.foldFits(variants[0].state.Variant, f.prefillVariant), selfCheckVersion()
		res.Content += "\x00self-check"
	}
	if f.vpPlateau {
		// Another replay, so other inputs: never the id of the default's.
		res.Inputs.PrefillVPPlateau = true
		res.Content += "\x00" + vpPlateauFlag
	}
	if st.AlwaysAnswer {
		// Always answer on: other figures, so other inputs, never the id
		// of the default's.
		res.Content += "\x00" + alwaysAnswerFlag
	}
	if f.hitAtCount {
		// Another replay, so other inputs: never the id of the default's.
		res.Inputs.PrefillHitAtCount = true
		res.Content += "\x00" + hitAtCountFlag
	}
	if f.queueTail {
		// Another replay, so other inputs: never the id of the default's.
		res.Inputs.PrefillQueueTail = true
		res.Content += "\x00" + queueTailFlag
	}
	if f.prefillV3 {
		res.Inputs.PrefillV3 = true
		res.Content += "\x00" + prefillV3Flag
	}
	if f.chunkedTailPS {
		// Another replay, so other inputs: never the id of the default's.
		res.Inputs.PrefillChunkedTailPS = true
		res.Content += "\x00" + chunkedTailPSFlag
	}
	if f.vpServiceLine {
		// Another replay, so other inputs: never the id of the default's.
		res.Inputs.PrefillVPServiceLine = true
		res.Content += "\x00" + vpServiceLineFlag
	}
	if f.fLoadCurve {
		// Another replay, so other inputs: never the id of the default's.
		res.Inputs.PrefillFLoadCurve = true
		res.Content += "\x00" + fLoadCurveFlag
	}
	if f.decodeLoopGain {
		// Other figures (flags and loop gains), so other inputs: never the
		// id of the default's.
		res.Inputs.DecodeLoopGain = true
		res.Content += "\x00" + decodeLoopGainFlag
	}
	if f.experimentalTTFT {
		// Another replay, so other inputs: never the id of the default's.
		res.Inputs.ExperimentalTTFT = true
		res.Content += "\x00" + experimentalTTFTFlag
	}
	if f.checkSpan != nil && f.selfCheckOn() {
		res.Check = checkSpanOf(f, res.Content, learnreplay.SeriesVariants{Prefill: prefill, Decode: variants[0].state.Variant})
	}
	endCosts := whatifapi.StageOf(ctx, whatifapi.StageCosts)
	f.fitCachedCosts(ctx, ps, res, pricer)
	endCosts()
	res.Bytes = heapEstimate(sizeOf(pricer) + sizeOf(series) + sizeOf(latency) + sizeOf(res.Inputs))
	return res, nil
}

// servedState prices fleets from one replayed state. The state is read only,
// so fleets may be priced from it at once.
type servedState struct {
	st                            *learnreplay.State
	decodeVariant, prefillVariant string
	// hint is the words a refusal names a calm cycle in: the source's.
	hint hintSource
	// imbalanceAcrossCounts is --imbalance-across-counts on at-replicas;
	// the server prices at the planner's default.
	imbalanceAcrossCounts bool
	// loadAwareRouter is --load-aware-router on at-replicas; a request's
	// assume.loadAwareRouter turns it on for the fleets it reads.
	loadAwareRouter bool
	// cachedCost is phi as fitted on the source (fitCachedCosts), nil
	// where none was.
	cachedCost *whatifapi.CachedTokenCost
	// experimentalTTFT is --experimental-ttft (the request's
	// experimentalTTFT): every fleet read is priced and flagged as the
	// experimental TTFT model's.
	experimentalTTFT bool
	// vpServiceLine is --prefill-vp-service-line (the request's
	// prefillVPServiceLine): the state was replayed with it, and every
	// fleet read states it (statedOutside).
	vpServiceLine bool
	// chunkedTailPS is --prefill-chunked-tail-ps (the request's
	// prefillChunkedTailPS): the state was replayed with it, a backtest
	// states each step's prompt body (PricesChunkedTail), and every fleet
	// read states it (statedOutside).
	chunkedTailPS bool
	// queueTail is --prefill-queue-tail (the request's
	// prefillQueueTail): the state was replayed with it, a backtest
	// states each step's prompt sizes (PricesQueueTail), and every fleet
	// read states it (statedOutside).
	queueTail bool
	// prefillV3 is --prefill-v3 (the request's prefillV3), as queueTail.
	prefillV3 bool
	// fLoadCurve is --prefill-f-load-curve (the request's
	// prefillFLoadCurve): the state was replayed with it, f is priced
	// against the load, and every fleet read states it (statedOutside).
	fLoadCurve bool
	// decodeLoopGain is --decode-loop-gain (the request's decodeLoopGain):
	// every decode TPOT a fleet prices carries its loop gain.
	decodeLoopGain bool
}

// seconds is x seconds as a duration, to the nanosecond.
func seconds(x float64) time.Duration { return time.Duration(math.Round(x * float64(time.Second))) }

// Fleet reads the fleet at k: the flags k stands for, checked as the CLI
// checks them, and the fleet slo-to-rate would read with them.
func (s *servedState) Fleet(k whatifapi.Knobs) (whatifapi.Fleet, error) {
	sf, err := s.fleetAt(k)
	if err != nil {
		return nil, err
	}
	return sf, nil
}

// AlwaysAnswer is slo.SwitchAlwaysAnswer as the replay read it
// (whatifapi.AlwaysAnswerer): the API's sizers answer the largest count
// searched where none meets the targets.
func (s *servedState) AlwaysAnswer() bool { return s.st != nil && s.st.AlwaysAnswer }

// fleetAt is Fleet as the fleet itself, for the report, which reads the
// variant and the prefill inputs it was priced from.
func (s *servedState) fleetAt(k whatifapi.Knobs) (*servedFleet, error) {
	return s.fleetAtImbalance(k, 0)
}

// fleetAtImbalance is fleetAt with f, above zero, at every prefill count
// above one (answerFlags.fixedImbalance): the report's sensitivity to f.
func (s *servedState) fleetAtImbalance(k whatifapi.Knobs, fixedF float64) (*servedFleet, error) {
	f := answerFlags{tpotAnalyticTail: plannerTPOTAnalyticTail, fixedImbalance: fixedF, question: rateQuestion, cycle: "last", variant: s.decodeVariant, prefillVariant: s.prefillVariant, hint: s.hint, hintSet: true,
		seed: whatif.DefaultResampling().Seed, set: map[string]bool{"ttft": true, "headroom": true}, warn: io.Discard,
		decode: k.Decode, prefill: k.Prefill, headroom: k.Headroom, priceRouterWait: whatif.DefaultPriceRouterWait,
		routerWaitInPrefill: plannerRouterWaitInPrefill, psOnsets: whatif.DefaultPSOnsets, chargeDecodeGate: whatif.DefaultChargeDecodeGate, imbalanceAcrossCounts: s.imbalanceAcrossCounts, loadAwareRouter: s.loadAwareRouter,
		experimentalTTFT: s.experimentalTTFT, vpServiceLine: s.vpServiceLine, chunkedTailPS: s.chunkedTailPS, queueTail: s.queueTail, prefillV3: s.prefillV3, fLoadCurve: s.fLoadCurve,
		decodeLoopGain: s.decodeLoopGain}
	set := func(name string) { f.set[name] = true }
	if k.PromptTokens > 0 {
		f.inputTokens, f.inputTokensRead = k.PromptTokens, k.PromptTokensRead
		// No flag states it: the request's mix, or the source's own cycles.
		f.inputTokensWords = requestMixWords
		if k.PromptTokensRead {
			f.inputTokensWords = readPromptWords
		}
		set("assume-input-tokens")
	}
	f.prefixHit, f.prefixHitRead = k.PrefixHit, k.PrefixHitRead
	f.prefillComputed, f.prefillComputedFrom = k.PrefillComputedTokens, k.PrefillComputedFrom
	f.promptMissScale = k.PromptMissScale
	if s.cachedCost != nil {
		f.cachedCost, f.cachedPhi = s.cachedCost, s.cachedCost.Phi
	}
	if k.CachedTokenCost != nil {
		f.cachedPhi, f.cachedPhiSet = *k.CachedTokenCost, true
	}
	if k.OutputTokens > 0 {
		f.outputTokens = k.OutputTokens
		set("assume-output-tokens")
	}
	f.stepOutputDispersion = k.OutputDispersion
	a := k.Assume
	if a.VP != nil {
		f.assumeVP = *a.VP
		set("assume-vp")
	}
	if a.A != nil {
		f.assumeA = seconds(*a.A)
		set("assume-a")
	}
	if a.PromptCV != nil {
		f.assumePromptCV = *a.PromptCV
		f.statedPromptMaxRatio = k.PromptMaxRatio
		set("assume-prompt-cv")
	}
	f.statedPromptBody = k.PromptBody
	f.statedPromptSizes = k.PromptSizes
	if a.RouterHop != nil {
		f.assumeRouterHop = seconds(*a.RouterHop)
		set("assume-router-hop")
	}
	if a.TPOTRatio != nil {
		f.tpotRatio = *a.TPOTRatio
		set("assume-tpot-ratio")
	}
	switch {
	case a.ITLBFromFloor:
		f.assumeITLB = itlBFloor
		set("assume-itl-b")
	case a.ITLB != nil:
		f.assumeITLB = seconds(*a.ITLB).String()
		set("assume-itl-b")
	}
	f.e2eTarget = k.E2E
	if k.ArrivalCV2 != nil {
		f.arrivalCV2 = *k.ArrivalCV2
		set("arrival-cv2")
	}
	if err := f.assumeFlowControl(a); err != nil {
		return nil, apiError(err)
	}
	if a.LoadAwareRouter {
		// --load-aware-router, marked set as the CLI's parse marks it, so the
		// envelope classes it alike (statedOutside).
		f.loadAwareRouter = true
		set("load-aware-router")
	}
	if err := f.checkTTFT(); err != nil {
		return nil, apiError(err)
	}
	variants, err := f.decodeVariants(s.st)
	if err != nil {
		return nil, apiError(err)
	}
	if len(variants) != 1 {
		return nil, fmt.Errorf("%d decode variants priced, want the one the inputs read", len(variants))
	}
	q := ttftQuestion{q: k.TTFTPercentile}
	fleets, err := f.ttftFleets(s.st, q, variants)
	if err != nil {
		return nil, apiError(err)
	}
	sf := &servedFleet{f: &f, st: s.st, pv: variants[0], pf: fleets[0], q: q, tpotQ: k.TPOTPercentile,
		assumed: slices.Clone(fleets[0].in.Assumed)}
	if k.TPOTPercentile != 0 {
		sf.ratio = f.ratioFor(s.st, k.TPOTPercentile)
		if r := k.TPOTRatioAnchor; r >= 1 && whatif.Finite(r) && !sf.ratio.ratio.Assumed {
			// The router's own R_q at the fleet that ran, in place of the
			// learned one, which a coarse bucket reads at its edge; an
			// assumed R_q is the operator's and governs.
			// It is read inside a bucket too wide to place the percentile,
			// so its lower edge stays the least R_q (whatif.TPOTRatio.Lower).
			anchored := whatif.TPOTRatio{Value: r}
			if lo := k.TPOTRatioAnchorLower; lo > 0 && whatif.Finite(lo) {
				anchored.Lower = min(lo, r)
			}
			sf.ratio, sf.ratioAnchored = resolvedRatio{ratio: anchored}, true
		}
	}
	if s := k.TPOTScale; s > 0 && whatif.Finite(s) && s != 1 {
		sf.pv = sf.pv.scaled(s)
		// The decode the TTFT prices its decode part on takes a scale over
		// 1 too: its steps measured slower, that part would read fast.
		// Under 1 it keeps the unscaled steps, the slower of the two, as
		// capacity does (whatif.Decode.StepScale).
		if d := sf.pf.fleet.Decode; d != nil && s > 1 {
			c := d.Scaled(s)
			sf.pf.fleet.Decode = &c
		}
	}
	if sv := k.DecodeServed; sv.Replicas > 0 {
		// The rate the fleet that ran served stably holds decode's knee,
		// on the decode priced and the one the TTFT is priced against.
		sf.pv.decode.Served = sv
		if d := sf.pf.fleet.Decode; d != nil {
			c := *d
			c.Served = sv
			sf.pf.fleet.Decode = &c
		}
	}
	if fb := sf.pf.fleet.Fallback; fb != nil && k.TTFTAnchor != nil {
		if a, ok := s.ttftAnchor(*k.TTFTAnchor, k.TTFTPercentile, fixedF); ok {
			c := *fb
			c.Anchor = &a
			sf.pf.fleet.Fallback = &c
		}
	}
	return sf, nil
}

// ttftAnchor is the TTFT fallback's anchor at a (whatif.AnchorAt): the
// fallback's own TTFT at a's fleet, shape and rate, at the percentile q,
// held against the TTFT measured there. False where that fleet prices no
// fallback figure.
func (s *servedState) ttftAnchor(a whatifapi.TTFTAnchor, q, fixedF float64) (whatif.FallbackAnchor, bool) {
	at := a.At
	at.TTFTAnchor, at.TTFTPercentile = nil, q
	sf, err := s.fleetAtImbalance(at, fixedF)
	if err != nil || sf.pf.refused != nil || sf.pf.fleet.Fallback == nil {
		return whatif.FallbackAnchor{}, false
	}
	t, ok := sf.pf.priced(func(fl whatif.TTFTFleet) whatif.Result { return whatif.TTFTAt(fl, a.Rate, q) }).(whatif.TTFT)
	if !ok {
		return whatif.FallbackAnchor{}, false
	}
	return whatif.AnchorAt(sf.pf.fleet.Prefill, a.Rate, t, a.Seconds)
}

// assumeFlowControl sets the flags assume's flow control stands for: the
// CLI's --flow-control, and --router-wait-in-prefill or --price-router-wait,
// each marked set as the CLI's parse marks it, so the envelope classes them
// alike (statedOutside): gateStage, --price-router-wait, puts the figures
// outside; inPrefill (the default) and none, --router-wait-in-prefill on or
// off, state nothing, a figure the switch prices carrying
// FlowControlWaitPriced, which is outside on its own.
func (f *answerFlags) assumeFlowControl(a whatifapi.Assume) error {
	if err := a.CheckFlowControl(); err != nil {
		return usageError{err}
	}
	if a.FlowControl != "" {
		f.flowControl = a.FlowControl
		f.set["flow-control"] = true
	}
	switch a.RouterWait {
	case whatifapi.RouterWaitNone:
		f.routerWaitInPrefill, f.priceRouterWait = false, false
	case whatifapi.RouterWaitInPrefill:
		f.routerWaitInPrefill, f.priceRouterWait = true, false
		f.set["router-wait-in-prefill"] = true
	case whatifapi.RouterWaitGateStage:
		f.priceRouterWait, f.routerWaitInPrefill = true, false
		f.set["price-router-wait"] = true
	}
	return nil
}

// servedFleet is one fleet, priced figure by figure as the CLI prices it. It
// is one request's, never shared.
type servedFleet struct {
	f     *answerFlags
	st    *learnreplay.State
	pv    pricedVariant
	pf    *pricedFleet
	q     ttftQuestion
	tpotQ float64
	ratio resolvedRatio
	// model is the experimental model's R_q priced in place of the fleet's
	// own (WithTPOTRatio); nil prices the fleet's.
	model *whatifapi.ModelRatio
	// ratioAnchored says ratio is the router's R_q at the fleet that ran
	// (Knobs.TPOTRatioAnchor), not the learned one.
	ratioAnchored bool
	// assumed is the fleet's assumed row as read, before any figure added to
	// it.
	assumed []string
}

// WithTPOTRatio is sf with its TPOT percentile priced at the experimental
// model's R_q, as an assumed R_q is priced, flagged r.Flag where the
// assumed one is flagged AssumedTPOTRatio: the percentile curve, its point
// and decode's limit at the target. The host-bound refusal, a coarse
// bucket's reading, does not apply: the model's spread is fitted on every
// bucket.
func (sf *servedFleet) WithTPOTRatio(r whatifapi.ModelRatio) whatifapi.Fleet {
	c := *sf
	c.ratio = resolvedRatio{ratio: whatif.TPOTRatio{Value: r.Value}, flags: append([]whatif.Flag{r.Flag}, r.More...)}
	c.model, c.ratioAnchored = &r, false
	c.assumed = append(slices.Clone(sf.assumed), r.Assumed)
	return &c
}

// WithTiming is sf charging the corners of its bands to t
// (whatifapi.TimedFleet). Only the timing differs: every figure is the same.
func (sf *servedFleet) WithTiming(t *whatifapi.Timing) whatifapi.Fleet {
	pf := *sf.pf
	pf.timing = t
	c := *sf
	c.pf = &pf
	return &c
}

// PrefillKnee is replicas-to-slo's prefill knee.
func (sf *servedFleet) PrefillKnee() whatif.Result { return sf.pf.knee() }

// DecodeKnee is replicas-to-slo's decode knee.
func (sf *servedFleet) DecodeKnee() whatif.Result {
	return sf.pv.answerRate(sf.modelDecodeKnee())
}

// DecodeHold is decode's knee as the fleet's limit holds it: the reading
// holdFor makes of it (pricedVariant.kneeReading), the same value.
func (sf *servedFleet) DecodeHold() whatif.KneeReading { return sf.pv.kneeReading() }

// modelDecodeKnee is the decode knee as the model priced it, a refusal not
// answered: the report judges a fleet against the knees the model priced
// (reporter.evaluateAt), since a knee stood in at 0 is no capacity to
// divide a load by; its needed fleet answers the refusal (reporter.needed).
func (sf *servedFleet) modelDecodeKnee() whatif.Result {
	return sf.pv.bandedKnee()
}

// Onsets is the fleet's flow-control onsets; nil with flow control off, or a
// fleet refused before pricing.
func (sf *servedFleet) Onsets() whatif.Result {
	if sf.pf.refused != nil || sf.pf.fleet.FlowControl.State != whatif.FlowControlOn {
		return nil
	}
	return whatif.FlowControlOnsets(sf.pf.fleet)
}

// TTFTAt is the TTFT at rate with its span, as replicas-to-slo --rate prices
// it, less the assumed words it adds.
func (sf *servedFleet) TTFTAt(rate float64) whatif.Result {
	price := func(fl whatif.TTFTFleet) whatif.Result { return whatif.TTFTAt(fl, rate, sf.q.q) }
	return sf.pf.answerTTFT(withSpan(sf.pf.priced(price), sf.pf.corners(price)), rate, sf.q.q)
}

// TTFTPoint is replicas-to-slo --rate's TTFT, and the words it adds to the
// assumed row.
func (sf *servedFleet) TTFTPoint(rate float64) (whatif.Result, []string) {
	n := len(sf.pf.in.Assumed)
	o, _ := sf.pf.atOperatingPoint(sf.q, whatif.ReplicasQuery{}, &rate, 0, nil)
	return o.ttft, slices.Clone(sf.pf.in.Assumed[n:])
}

// TPOTAt is replicas-to-slo --rate's mean TPOT and percentile.
func (sf *servedFleet) TPOTAt(rate float64) (mean, percentile whatif.Result) {
	query := whatif.ReplicasQuery{Rate: rate}
	if sf.tpotQ != 0 {
		query.PercentileTarget = percentileTarget(sf.tpotQ, sf.ratio)
	}
	a, _ := replicasAt(sf.pv, nil, nil, query, &rate, 0, sf.ratio)
	return a.slo.MeanTPOT, a.slo.PercentileTPOT
}

// decodeRate is slo-to-rate's decode rate at headroom. With no TPOT target it
// is nil, or decode's knee's refusal where the knee is refused
// (kneeRefusal): the fleet's limit is then that refusal too.
func (sf *servedFleet) decodeRate(tpotSeconds, headroom float64) whatif.Result {
	if !(tpotSeconds > 0) {
		return kneeRefusal(sf.pv)
	}
	target := whatif.TPOTTarget{Seconds: tpotSeconds, Percentile: sf.tpotQ, Ratio: sf.ratio.ratio}
	return decodeRate(sf.pv, rateQuery(target, headroom, sf.ratio), sf.ratio)
}

// Limits is slo-to-rate's decode, prefill and fleet rates, and the fleet's
// at headroom 1 from the same prefill rate.
func (sf *servedFleet) Limits(ttftSeconds, tpotSeconds, headroom float64) whatifapi.LimitSet {
	n := len(sf.pf.in.Assumed)
	t := ttftQuestion{q: sf.q.q, seconds: ttftSeconds}
	a := rateAnswer{pv: sf.pv, fleet: sf.pf, result: sf.pv.answerRate(sf.decodeRate(tpotSeconds, headroom))}
	corners := a.priceTTFTRate(t)
	a.ttft = sf.pf.answerRate(a.ttft)
	return whatifapi.LimitSet{Decode: a.result, Prefill: a.ttft, Fleet: a.answerFleet(a.fleetAt(t, headroom, a.result, corners), a.result, headroom),
		WithoutHeadroom: a.answerFleet(a.fleetAt(t, 1, sf.pv.answerRate(sf.decodeRate(tpotSeconds, 1)), corners), a.result, 1),
		Notes:           slices.Clone(sf.pf.in.Assumed[n:])}
}

// PlainLimits is Limits' rates at headroom with no span: the prefill role's
// rate is RateForTTFT's alone, not swept over V_P and f.
func (sf *servedFleet) PlainLimits(ttftSeconds, tpotSeconds, headroom float64) (decode, prefill, fleet whatif.Result) {
	t := ttftQuestion{q: sf.q.q, seconds: ttftSeconds}
	decode = sf.pv.answerRate(sf.decodeRate(tpotSeconds, headroom))
	prefill = sf.plainPrefill(ttftSeconds)
	a := rateAnswer{pv: sf.pv, fleet: sf.pf, result: decode, ttft: prefill}
	return decode, prefill, a.answerFleet(fleetRate(t, headroom, decode, a.fleetHold(), prefill, sf.pf.knee()), decode, headroom)
}

// plainPrefill is PlainLimits' prefill rate at ttftSeconds: RateForTTFT on
// the fleet as priced, no span, answered where refused and always answer is
// on. Its TTFT knee rate is Limits' prefill's: a span moves no basis.
func (sf *servedFleet) plainPrefill(ttftSeconds float64) whatif.Result {
	return sf.pf.answerRate(sf.pf.priced(func(fl whatif.TTFTFleet) whatif.Result {
		return whatif.RateForTargetTTFT(fl, whatif.TTFTTarget{Seconds: ttftSeconds, Percentile: sf.q.q})
	}))
}

// ttftKnee is the TTFT's own knee rate at ttftSeconds (whatifapi.TTFTKnee
// of the prefill limit, plainPrefill): the knee the fleet's limit is
// headroom times on the prefill side (fleetRate), and the plan's cap reads
// (whatifapi curveSet.capPrefill). nil where the limit carries none.
func (sf *servedFleet) ttftKnee(ttftSeconds float64) whatif.Result {
	return whatifapi.TTFTKnee(sf.plainPrefill(ttftSeconds))
}

// TPOTRatio is R_q as the percentile asked resolved it.
func (sf *servedFleet) TPOTRatio() whatifapi.Ratio {
	if sf.tpotQ == 0 {
		return whatifapi.Ratio{}
	}
	if u := sf.ratio.refused; u != nil {
		return whatifapi.Ratio{Refused: &whatifapi.Refusal{Reason: string(u.Reason), Detail: u.Detail, Flags: whatifapi.FlagNames(u.Flags)}}
	}
	r := sf.ratio.ratio.Value
	out := whatifapi.Ratio{Value: &r, Source: sourceLearned, Flags: whatifapi.FlagNames(sf.ratio.flags)}
	switch {
	case sf.model != nil:
		out.Source = sf.model.Source
	case sf.ratio.ratio.Assumed:
		out.Source = shapeAssumed
		out.Flags = append(out.Flags, string(whatif.AssumedTPOTRatio))
	case sf.ratioAnchored:
		out.Source = sourceRouterAtFleet
	case sf.f.engineTPOT:
		out.Source = "engine histogram"
	}
	return out
}

// Assumed is the fleet's assumed inputs as read, in the CLI's words.
func (sf *servedFleet) Assumed() []string { return sf.assumed }

// Class is the class of the fleet's figures, as the CLI judges them.
func (sf *servedFleet) Class() whatif.FigureClass { return sf.pf.class() }
