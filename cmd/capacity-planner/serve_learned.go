package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// A live window learns from a fixed anchor (whatifapi.LearnedInfo). The
// window a page shows is the last hour, and the capture reads from the
// anchor to the window's end: the anchor is set at the start of the window
// shown, and kept until the window's end is whatifapi.LearnedAnchorCap past
// it, when it moves to the start of the window shown again. The window
// cache keeps the samples from the anchor on (heldWindow.floor), so that
// each read asks Prometheus only for the cycles since the last.
//
// The recording generated from the anchor only grows from one read to the
// next, so a learnreplay.Follower per model and replay switches
// (learnedEntry) applies only its new cycles: a read replays the cycles
// since the last, not the whole span. The inputs' series are those of the
// window shown (SeriesSet.Span), so the charts, the day plan and the
// observed rates read the last hour as before; the state, and what it
// learned, is the anchor's.
//
// The self-check's folds are cut on the anchor's span as it stood when the
// anchor was set (its cycles then, foldsAt), and scored on that span alone
// (whatifapi.CheckSpan): they and the self-check stay the same from one
// read to the next, and move only when the anchor does.
//
// The follower's analyzers cannot be written down, so what is kept is the
// recording they learned from: in the window cache's directory
// (learnedFile), and as the file GET /v1/state/export answers. A server
// starting on that directory replays each kept recording before it
// answers (warmStart), and so does one given a file (--state-file, POST
// /v1/state/import): a warm start reads nothing from Prometheus for the
// span the cache holds. A file is checked before it is used, and a file
// refused is said on stderr, and the window learned cold.

// learnedFileSchema is the state file's layout; a file of another is
// refused.
const learnedFileSchema = 1

// learnedFileExt is a state file's name's end, in the window cache's
// directory.
const learnedFileExt = ".learned.gz"

// learnedVersion is the planner a state file must have been learned by: a
// replay of another planner may learn otherwise. Tests replace it.
var learnedVersion = plannerVersion

// learnedFile is a state file's content: what was learned from, and the
// recording itself. Source is the Prometheus' scheme and host alone
// (redactedURL); nothing in it is a credential.
type learnedFile struct {
	Schema         int    `json:"schema"`
	PlannerVersion string `json:"plannerVersion"`
	Source         string `json:"source"`
	Namespace      string `json:"namespace"`
	// Model is the model asked ("" the recording's only one), and ModelID
	// the one the state is of.
	Model    string                     `json:"model"`
	ModelID  string                     `json:"modelId"`
	Switches map[string]map[string]bool `json:"switches,omitempty"`
	// Anchor and To are the span learned from, Cycles the model's cycles
	// in it and FoldsAt the cycle the folds were cut at.
	Anchor  time.Time `json:"anchor"`
	To      time.Time `json:"to"`
	Cycles  int       `json:"cycles"`
	FoldsAt int       `json:"foldsAt"`
	// Fleet is each variant of the model at the last cycle, as
	// "variant/role", sorted.
	Fleet []string `json:"fleet"`
	// Recording is the recording generated from the span, its lines.
	Recording string `json:"recording"`
}

// learnedEntry is the learned state of one live window's model, read with
// one set of replay switches. mu is held for a whole read of it: one fit
// per entry at once.
type learnedEntry struct {
	mu        sync.Mutex
	key       string
	prom      string
	namespace string
	model     string
	switches  map[string]map[string]bool
	// follower is the replay kept, nil before a read; anchor and to the
	// span it read, recording that span's recording.
	follower   *learnreplay.Follower
	anchor, to time.Time
	recording  []byte
	// foldsAt and checkSpan are the folds' cut and the series they are
	// scored on (whatifapi.CheckSpan).
	foldsAt   int
	checkSpan *learnreplay.SeriesSet
	// origin is where the follower was first read from, "" for a read of
	// this server.
	origin string
	// used is when the entry was last read, for eviction.
	used time.Time
}

// learnedStates is the server's learned entries, by learnedKeyOf.
type learnedStates struct {
	mu      sync.Mutex
	entries map[string]*learnedEntry
}

// learnedKeyOf names the learned state of a model ("" the only one) of the
// window of prom and namespace, read with switches.
func learnedKeyOf(prom, namespace, model string, switches map[string]map[string]bool) string {
	b, err := json.Marshal(struct {
		Window, Model string
		Switches      map[string]map[string]bool
	}{windowKeyOf(prom, namespace), model, switches})
	if err != nil {
		// A struct of strings and maps of bools always marshals.
		panic(err)
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// entry is the entry under key, made with the fields of e where there is
// none; the least used past defaultStateEntries goes.
func (l *learnedStates) entry(key string, e *learnedEntry, now time.Time) *learnedEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = map[string]*learnedEntry{}
	}
	got, ok := l.entries[key]
	if !ok {
		got = e
		got.key = key
		l.entries[key] = got
	}
	got.used = now
	for len(l.entries) > defaultStateEntries {
		var oldest *learnedEntry
		for _, x := range l.entries {
			if x != got && (oldest == nil || x.used.Before(oldest.used)) {
				oldest = x
			}
		}
		delete(l.entries, oldest.key)
	}
	return got
}

// replace puts e under its key in place of any entry there.
func (l *learnedStates) replace(e *learnedEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = map[string]*learnedEntry{}
	}
	l.entries[e.key] = e
}

// anchorCap is the longest span a live window learns over.
func (s *servedSources) anchorCap() time.Duration {
	if s.learnCap > 0 {
		return s.learnCap
	}
	return whatifapi.LearnedAnchorCap
}

// liveSpan is the span of the live window a page shows.
func (s *servedSources) liveSpan() time.Duration {
	if s.shownSpan > 0 {
		return s.shownSpan
	}
	return defaultWindow
}

// anchorFor is the anchor of the live window of prom and namespace whose
// shown part is [from, to]: the one held, while to is within anchorCap of
// it, else from. h, the window's held samples, keeps them from the anchor
// on.
func (s *servedSources) anchorFor(h *heldWindow, prom, namespace string, from, to time.Time) time.Time {
	l := &s.lives
	l.mu.Lock()
	k := windowKeyOf(prom, namespace)
	a, ok := l.anchors[k]
	if !ok || a.After(from) || to.Sub(a) > s.anchorCap() {
		a = from
	}
	if l.anchors == nil {
		l.anchors = map[string]time.Time{}
	}
	l.anchors[k] = a
	l.mu.Unlock()
	h.mu.Lock()
	h.floor = a
	h.mu.Unlock()
	return a
}

// learnedStateOf is f.stateOf for a live window: the state of the learned
// entry of f's model and switches, fed the recording data (the span from
// the anchor, f.captured) where it read the span up to an earlier end,
// else replayed from the anchor (cold). It sets f's series to the window
// shown, its folds to the entry's, and what the answer says of it
// (f.learned); the entry is then kept on disk where serve keeps a cache.
func (s *servedSources) learnedStateOf(ctx context.Context, name string, f *answerFlags, data *recordingSource) (*learnreplay.State, error) {
	sw := f.replayOptions().Switches
	key := learnedKeyOf(f.window.prometheus, f.window.namespace, f.model, sw)
	e := s.learned.entry(key, &learnedEntry{prom: f.window.prometheus, namespace: f.window.namespace, model: f.model, switches: sw}, s.clock())
	e.mu.Lock()
	defer e.mu.Unlock()
	q := learnreplay.StateQuery{Namespace: f.window.namespace, ModelID: f.model}
	models := learnreplay.NewModelCounter(q)
	data.observe = models.Observe
	endCheck := whatifapi.StageOf(ctx, whatifapi.StageCheck)
	err := data.check(name, f.recording)
	endCheck()
	data.observe = nil
	if err != nil {
		return nil, err
	}
	anchor, to := f.captured.from, f.captured.to
	endReplay := whatifapi.StageOf(ctx, whatifapi.StageReplay)
	defer endReplay()
	warm := e.follower != nil && e.anchor.Equal(anchor) && !to.Before(e.to)
	if warm {
		if err := e.follower.Feed(ctx, data.open, models); err != nil {
			fmt.Fprintf(s.warn, "capacity-planner: learned state of %s/%s: not extended (%v); learned again from %s\n",
				f.window.namespace, e.modelName(), err, anchor.UTC().Format(time.RFC3339))
			warm = false
		}
	}
	if !warm {
		fol := learnreplay.NewFollower(f.replayOptions(), q, &seriesWantAll)
		fol.Also(whatifapi.SelfCheckCycles)
		if err := fol.Feed(ctx, data.open, models); err != nil {
			e.follower = nil
			return nil, stateError(name, err, f)
		}
		st, set := fol.State()
		if st == nil {
			e.follower = nil
			return nil, usagef("%s: no cycle of the model in the window", name)
		}
		e.follower, e.anchor, e.origin = fol, anchor, ""
		e.foldsAt, e.checkSpan = st.Cycles, set
	}
	e.to, e.recording = to, data.data
	st, set := e.follower.State()
	f.seriesSet = set.Span(f.chartFrom, 0)
	f.checkSpan = e.checkSpan
	f.checkKey = learnedCheckKey(e)
	f.setEarly(e.follower.Early())
	origin := e.origin
	if warm && origin == "" {
		origin = whatifapi.LearnedFromMemory
	}
	if !warm {
		origin = ""
	}
	f.learned = &whatifapi.LearnedInfo{Warm: warm, From: anchor.UTC(), Cycles: st.Cycles, Origin: origin, FoldsAt: e.foldsAt}
	s.saveLearned(e, st)
	return st, nil
}

// modelName is the model the entry asks, or "its only model".
func (e *learnedEntry) modelName() string {
	if e.model == "" {
		return "(its only model)"
	}
	return e.model
}

// learnedCheckKey names the entry's folds: its key, its anchor and the
// cycle the folds were cut at.
func learnedCheckKey(e *learnedEntry) string {
	return e.key + "\x00" + e.anchor.UTC().Format(time.RFC3339Nano) + "\x00" + strconv.Itoa(e.foldsAt)
}

// stateError is a replay's error as stateOf says it.
func stateError(name string, err error, f *answerFlags) error {
	var qe *learnreplay.QueryError
	switch {
	case errors.As(err, &qe) && qe.Models != nil && f.replayFleet:
		return usagef("%s: %s", name, replayModelRefusal(qe.Models, f.model))
	case errors.As(err, &qe):
		return usagef("%s: %v", name, err)
	}
	return fmt.Errorf("%s: %w", name, err)
}

// fleetShapeOf is each variant of st as "variant/role", sorted: the fleet's
// shape a state file is checked against.
func fleetShapeOf(st *learnreplay.State) []string {
	out := make([]string, 0, len(st.Variants))
	for _, v := range st.Variants {
		out = append(out, v.Variant+"/"+v.Role)
	}
	sort.Strings(out)
	return out
}

// fileOf is e as a state file, st its state at its last cycle.
func (e *learnedEntry) fileOf(st *learnreplay.State) *learnedFile {
	return &learnedFile{Schema: learnedFileSchema, PlannerVersion: learnedVersion(), Source: redactedURL(e.prom), Namespace: e.namespace,
		Model: e.model, ModelID: st.ModelID, Switches: e.switches, Anchor: e.anchor.UTC(), To: e.to.UTC(), Cycles: st.Cycles,
		FoldsAt: e.foldsAt, Fleet: fleetShapeOf(st), Recording: string(e.recording)}
}

// encodeLearned is lf gzipped: the same file for the same state.
func encodeLearned(lf *learnedFile, out io.Writer) error {
	gz := gzip.NewWriter(out)
	if err := json.NewEncoder(gz).Encode(lf); err != nil {
		return err
	}
	return gz.Close()
}

// decodeLearned reads a state file.
func decodeLearned(r io.Reader) (*learnedFile, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("not a state file (not gzip): %w", err)
	}
	var lf learnedFile
	if err := json.NewDecoder(io.LimitReader(gz, maxWindowFile)).Decode(&lf); err != nil {
		return nil, fmt.Errorf("not a state file: %w", err)
	}
	return &lf, nil
}

// learnedFileOf is the file e is kept in under the cache directory.
func (s *servedSources) learnedFileOf(e *learnedEntry) string {
	return filepath.Join(s.cacheDir, windowKeyOf(e.prom, e.namespace)+"-"+e.key[:16]+learnedFileExt)
}

// saveLearned keeps e on disk, where serve keeps a cache: a write that
// fails says so, and the state is still held in memory.
func (s *servedSources) saveLearned(e *learnedEntry, st *learnreplay.State) {
	if s.cacheDir == "" {
		return
	}
	lf := e.fileOf(st)
	file := s.learnedFileOf(e)
	if err := writePrivateFile(file, func(out io.Writer) error { return encodeLearned(lf, out) }); err != nil {
		fmt.Fprintf(s.warn, "capacity-planner: learned state %s: not written (%v); it is still held in memory\n", file, err)
	}
}

// checkLearned refuses a state file this server may not learn from: of
// another layout or planner, another Prometheus, a namespace the server
// may not read (--allowed-namespaces), a model other than the one asked
// (model, "" any), or a span that ends in the future or begins more than
// anchorCap back. A request's own right to the namespace is checked by
// its caller (ImportState).
func (s *servedSources) checkLearned(lf *learnedFile, model string) error {
	now := s.clock()
	switch {
	case lf.Schema != learnedFileSchema:
		return fmt.Errorf("layout %d, want %d", lf.Schema, learnedFileSchema)
	case lf.PlannerVersion != learnedVersion():
		return fmt.Errorf("learned by planner %s, not this one (%s): another planner may learn otherwise", lf.PlannerVersion, learnedVersion())
	case s.window.prometheus == "" || lf.Source != redactedURL(s.window.prometheus):
		return fmt.Errorf("learned from %s, not this server's Prometheus", lf.Source)
	case model != "" && model != lf.Model && model != lf.ModelID:
		return fmt.Errorf("the state of model %s, not %s", lf.ModelID, model)
	case lf.Anchor.IsZero() || lf.To.Before(lf.Anchor) || lf.Cycles < 1 || lf.FoldsAt < 1 || lf.FoldsAt > lf.Cycles || lf.Recording == "":
		return errors.New("no span, no cycle or no recording")
	case lf.To.After(now):
		return fmt.Errorf("its span ends at %s, after now", lf.To.Format(time.RFC3339))
	case now.Sub(lf.Anchor) > s.anchorCap():
		return fmt.Errorf("it learned from %s, more than %s ago: the window would learn again from its last hour", lf.Anchor.Format(time.RFC3339), s.anchorCap())
	}
	if !slices.Contains(s.allowed, lf.Namespace) {
		return fmt.Errorf("the state of namespace %s, which this server does not read", lf.Namespace)
	}
	return nil
}

// replayLearned is the entry lf holds: its recording replayed through a
// follower that reads the folds at lf.FoldsAt. A recording that does not
// replay to lf's model, cycles and fleet is refused.
func (s *servedSources) replayLearned(ctx context.Context, lf *learnedFile, origin string) (*learnedEntry, error) {
	// The switches are those the state was read with (answerFlags
	// replayOptions, the whole of a replay's options), so the entry is the
	// one a request with them reads.
	sw := lf.Switches
	opts := learnreplay.Options{Switches: sw}
	q := learnreplay.StateQuery{Namespace: lf.Namespace, ModelID: lf.Model}
	fol := learnreplay.NewFollower(opts, q, &seriesWantAll)
	at := lf.FoldsAt
	fol.Also(func(int) []int { return whatifapi.SelfCheckCycles(at) })
	rec := []byte(lf.Recording)
	if err := fol.Feed(ctx, learnreplay.BytesSource(rec), nil); err != nil {
		return nil, fmt.Errorf("its recording does not replay: %w", err)
	}
	st, set := fol.State()
	switch {
	case st == nil:
		return nil, errors.New("its recording holds no cycle of the model")
	case st.ModelID != lf.ModelID:
		return nil, fmt.Errorf("its recording is of model %s, not %s", st.ModelID, lf.ModelID)
	case st.Cycles != lf.Cycles:
		return nil, fmt.Errorf("its recording holds %d cycles, not %d", st.Cycles, lf.Cycles)
	case !slices.Equal(fleetShapeOf(st), lf.Fleet):
		return nil, fmt.Errorf("its recording's fleet is %s, not %s", strings.Join(fleetShapeOf(st), ", "), strings.Join(lf.Fleet, ", "))
	}
	e := &learnedEntry{key: learnedKeyOf(s.window.prometheus, lf.Namespace, lf.Model, sw), prom: s.window.prometheus, namespace: lf.Namespace,
		model: lf.Model, switches: sw, follower: fol, anchor: lf.Anchor, to: lf.To, recording: rec, foldsAt: lf.FoldsAt,
		checkSpan: set.Span(time.Time{}, lf.FoldsAt), origin: origin, used: s.clock()}
	return e, nil
}

// loadLearned checks and replays the state file lf, and puts it in place
// of the entry of its window, model and switches: the window's anchor is
// then lf's. A file whose fleet is not the one this server read last for
// the same entry is refused.
//
// A file older than the state held for the entry (heldSpan, olderThan)
// is refused with whatifapi.NewerStateError, before it is replayed,
// unless replaceNewer; replaced is the state that went, nil for none.
func (s *servedSources) loadLearned(ctx context.Context, lf *learnedFile, model, origin string, replaceNewer bool) (e *learnedEntry, replaced *whatifapi.LearnedReplaced, err error) {
	if err := s.checkLearned(lf, model); err != nil {
		return nil, nil, err
	}
	if err := s.checkNamespace(ctx, lf.Namespace); err != nil {
		return nil, nil, err
	}
	key := learnedKeyOf(s.window.prometheus, lf.Namespace, lf.Model, lf.Switches)
	file := whatifapi.LearnedReplaced{To: lf.To.UTC(), Cycles: lf.Cycles}
	if held, ok := s.heldSpan(key); ok {
		held.Newer = olderThan(file, held)
		if held.Newer && !replaceNewer {
			return nil, nil, whatifapi.NewerStateError{Held: held, File: file}
		}
		replaced = &held
	}
	e, err = s.replayLearned(ctx, lf, origin)
	if err != nil {
		return nil, nil, err
	}
	s.learned.mu.Lock()
	old := s.learned.entries[e.key]
	s.learned.mu.Unlock()
	if old != nil {
		old.mu.Lock()
		var was []string
		if old.follower != nil {
			if st, _ := old.follower.State(); st != nil {
				was = fleetShapeOf(st)
			}
		}
		old.mu.Unlock()
		if was != nil && !slices.Equal(was, lf.Fleet) {
			return nil, nil, fmt.Errorf("its fleet is %s, and the window's is %s now", strings.Join(lf.Fleet, ", "), strings.Join(was, ", "))
		}
	}
	s.install(e, s.heldFor(e.prom, e.namespace))
	return e, replaced, nil
}

// heldSpan is the span of the state held under key: where it ends and its
// cycles; false where none is held.
func (s *servedSources) heldSpan(key string) (whatifapi.LearnedReplaced, bool) {
	s.learned.mu.Lock()
	e := s.learned.entries[key]
	s.learned.mu.Unlock()
	if e == nil {
		return whatifapi.LearnedReplaced{}, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.follower == nil {
		return whatifapi.LearnedReplaced{}, false
	}
	st, _ := e.follower.State()
	if st == nil {
		return whatifapi.LearnedReplaced{}, false
	}
	return whatifapi.LearnedReplaced{To: e.to.UTC(), Cycles: st.Cycles}, true
}

// olderThan says the state a learned less recently than b: its span ends
// earlier, or at the same instant with fewer cycles.
func olderThan(a, b whatifapi.LearnedReplaced) bool {
	return a.To.Before(b.To) || (a.To.Equal(b.To) && a.Cycles < b.Cycles)
}

// install puts e in place of the entry of its window, model and switches,
// and sets the window's anchor to e's: h, the window's held samples, keeps
// them from it on.
func (s *servedSources) install(e *learnedEntry, h *heldWindow) {
	s.learned.replace(e)
	l := &s.lives
	l.mu.Lock()
	if l.anchors == nil {
		l.anchors = map[string]time.Time{}
	}
	l.anchors[windowKeyOf(e.prom, e.namespace)] = e.anchor
	l.mu.Unlock()
	h.mu.Lock()
	h.floor = e.anchor
	h.mu.Unlock()
}

// warmStart readies the server's learned states before it answers: the
// --state-file (path, "" none) is read and checked now, and the windows
// of the namespaces it may read are then warmed (warmWindow) on a
// goroutine of their own; a read of a window waits for its warm-up.
func (s *servedSources) warmStart(path string) {
	if s.window.prometheus == "" {
		return
	}
	if path != "" {
		lf, err := readLearnedFile(path)
		if err == nil {
			err = s.checkLearned(lf, "")
		}
		if err != nil {
			fmt.Fprintf(s.warn, "capacity-planner: --state-file %s: refused (%v); the window is learned cold\n", path, err)
		} else {
			s.stateFile, s.stateFilePath = lf, path
		}
	}
	namespaces := slices.Clone(s.allowed)
	go func() {
		for _, ns := range namespaces {
			s.heldFor(s.window.prometheus, ns)
		}
	}()
}

// warmWindow loads, once per window, the learned states of the window of
// prom and namespace: those the cache directory keeps for it, then the
// --state-file where it is that window's, each checked and replayed. The
// window's anchor is the newest one's. A cached file refused is said and
// removed, a --state-file refused is said; either way the window learns
// cold. h is the window's held samples. Callers wait for the first.
func (s *servedSources) warmWindow(prom, namespace string, h *heldWindow) {
	k := windowKeyOf(prom, namespace)
	l := &s.lives
	l.mu.Lock()
	if l.warmed == nil {
		l.warmed = map[string]*sync.Once{}
	}
	once, ok := l.warmed[k]
	if !ok {
		once = &sync.Once{}
		l.warmed[k] = once
	}
	l.mu.Unlock()
	once.Do(func() {
		type found struct {
			lf     *learnedFile
			path   string
			origin string
		}
		var files []found
		if s.cacheDir != "" {
			paths, _ := filepath.Glob(filepath.Join(s.cacheDir, k+"-*"+learnedFileExt))
			for _, p := range paths {
				lf, err := readLearnedFile(p)
				if err == nil {
					err = s.checkLearned(lf, "")
				}
				if err == nil && lf.Namespace != namespace {
					err = fmt.Errorf("the state of namespace %s, kept as %s's", lf.Namespace, namespace)
				}
				if err != nil {
					fmt.Fprintf(s.warn, "capacity-planner: learned state %s: dropped (%v); the window is learned cold\n", p, err)
					_ = os.Remove(p)
					continue
				}
				files = append(files, found{lf, p, whatifapi.LearnedFromDisk})
			}
			// The newest last: its anchor is the window's.
			slices.SortFunc(files, func(a, b found) int { return a.lf.To.Compare(b.lf.To) })
		}
		if lf := s.stateFile; lf != nil && lf.Namespace == namespace {
			files = append(files, found{lf, s.stateFilePath, whatifapi.LearnedFromImport})
		}
		for _, x := range files {
			t0 := time.Now()
			e, err := s.replayLearned(context.Background(), x.lf, x.origin)
			if err != nil {
				fmt.Fprintf(s.warn, "capacity-planner: learned state %s: refused (%v); the window is learned cold\n", x.path, err)
				if x.origin == whatifapi.LearnedFromDisk {
					_ = os.Remove(x.path)
				}
				continue
			}
			s.install(e, h)
			fmt.Fprintf(s.warn, "capacity-planner: learned state of %s/%s warm from %s: %d cycles from %s, replayed in %.1f s\n",
				x.lf.Namespace, x.lf.ModelID, x.origin, x.lf.Cycles, x.lf.Anchor.UTC().Format(time.RFC3339), time.Since(t0).Seconds())
		}
	})
}

// learnedInfoOf is what the page says of e once loaded.
func learnedInfoOf(e *learnedEntry) whatifapi.LearnedInfo {
	info := whatifapi.LearnedInfo{Warm: true, From: e.anchor.UTC(), FoldsAt: e.foldsAt, Origin: e.origin}
	if st, _ := e.follower.State(); st != nil {
		info.Cycles = st.Cycles
	}
	return info
}

// ImportState implements whatifapi.LearnedStates: the file checked and
// replayed, and the window learned from it from the next read on. A file
// refused is said on stderr, and the window learned cold.
func (s *servedSources) ImportState(ctx context.Context, file []byte, model string, replaceNewer bool) (whatifapi.LearnedInfo, error) {
	lf, err := decodeLearned(bytes.NewReader(file))
	if err == nil {
		var e *learnedEntry
		var replaced *whatifapi.LearnedReplaced
		if e, replaced, err = s.loadLearned(ctx, lf, model, whatifapi.LearnedFromImport, replaceNewer); err == nil {
			fmt.Fprintf(s.warn, "capacity-planner: learned state of %s/%s loaded: %d cycles from %s\n", lf.Namespace, lf.ModelID, lf.Cycles,
				lf.Anchor.Format(time.RFC3339))
			if replaced != nil && replaced.Newer {
				fmt.Fprintf(s.warn, "capacity-planner: it replaced a newer state (%d cycles to %s), as asked (%s=true)\n",
					replaced.Cycles, replaced.To.Format(time.RFC3339), whatifapi.StateReplaceNewerParam)
			}
			info := learnedInfoOf(e)
			info.Replaced = replaced
			return info, nil
		}
	}
	var newer whatifapi.NewerStateError
	if errors.As(err, &newer) {
		fmt.Fprintf(s.warn, "capacity-planner: learned state not loaded (%v); the window keeps its own\n", err)
		return whatifapi.LearnedInfo{}, err
	}
	fmt.Fprintf(s.warn, "capacity-planner: learned state refused (%v); the window is learned cold\n", err)
	var forbidden whatifapi.ForbiddenError
	if errors.As(err, &forbidden) {
		return whatifapi.LearnedInfo{}, err
	}
	return whatifapi.LearnedInfo{}, whatifapi.InputErrorf("the learned state is refused: %v", err)
}

// ExportState implements whatifapi.LearnedStates: the state file of the
// live window of namespace (the server's when "") and model ("" any), the
// one read last.
func (s *servedSources) ExportState(ctx context.Context, namespace, model string) ([]byte, string, error) {
	if s.window.prometheus == "" {
		return nil, "", whatifapi.InputErrorf("the server reads no Prometheus (--prometheus): no live window learns")
	}
	if namespace == "" {
		namespace = s.window.namespace
	}
	if err := s.checkNamespace(ctx, namespace); err != nil {
		return nil, "", err
	}
	s.learned.mu.Lock()
	var entries []*learnedEntry
	for _, e := range s.learned.entries {
		if e.prom == s.window.prometheus && e.namespace == namespace {
			entries = append(entries, e)
		}
	}
	s.learned.mu.Unlock()
	// The one read last first. An entry's model is the model asked ("" a
	// window's only one), and a page names the model the state is of (its
	// ModelID): either one picks it, as an import's model does
	// (checkLearned).
	slices.SortFunc(entries, func(a, b *learnedEntry) int { return b.used.Compare(a.used) })
	for _, e := range entries {
		e.mu.Lock()
		var st *learnreplay.State
		if e.follower != nil {
			st, _ = e.follower.State()
		}
		if st == nil || (model != "" && model != e.model && model != st.ModelID) {
			e.mu.Unlock()
			continue
		}
		var b bytes.Buffer
		err := encodeLearned(e.fileOf(st), &b)
		to := e.to
		e.mu.Unlock()
		if err != nil {
			return nil, "", err
		}
		return b.Bytes(), "learned-state-" + namespace + "-" + to.UTC().Format("20060102T150405Z") + ".json.gz", nil
	}
	if model != "" {
		return nil, "", whatifapi.InputErrorf("no learned state of model %s in namespace %s yet: read its live window first", model, namespace)
	}
	return nil, "", whatifapi.InputErrorf("no learned state of namespace %s yet: read its live window first", namespace)
}

// readLearnedFile reads the state file at path.
func readLearnedFile(path string) (*learnedFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return decodeLearned(f)
}

// checkSpanOf is the span f's self-check is scored on, for the variants v:
// f.checkSpan's series, named by f.checkKey and the terms content names
// past the recording's sum, namespace, model and cycle; nil where the span
// does not hold v, and the self-check is then scored on the inputs' own.
func checkSpanOf(f *answerFlags, content string, v learnreplay.SeriesVariants) *whatifapi.CheckSpan {
	cycles, lat, ok, err := f.checkSpan.Series(v)
	if !ok || err != nil {
		return nil
	}
	c := &whatifapi.CheckSpan{Series: seriesSamplesOf(cycles), Latency: latencySamplesOf(lat)}
	if d, ok, err := f.checkSpan.Decode(v); ok && err == nil {
		c.Decode = d
	}
	parts := strings.Split(content, "\x00")
	c.Key = strings.Join(append([]string{f.checkKey}, parts[min(4, len(parts)):]...), "\x00")
	return c
}
