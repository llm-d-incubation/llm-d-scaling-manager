package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"sync"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The server keeps the states a replay of a recording read (stateCache), so
// that a resolve of the same bytes with the same replay reads them in place
// of reading the recording again. Without it each of these replayed the
// whole recording once more: the second resolve of a source whose fleet's
// class earns a model (whatifapi Server.classed), each of replay mode's
// snapshots after the one replay that read them all (it is that second
// resolve, at the snapshot's cycle), and a snapshot the inputs cache
// dropped. On a production day each was a few minutes.
//
// A state depends on the recording's bytes, the model, the replay's
// switches and the cycle, and on nothing else a request names
// (stateKeyOf): every other field is read from the state after it
// (servedSources.resolved), or by the fit after the resolve
// (whatifapi.Server.admitInputs), on every resolve as before. The bytes are
// named by their version (servedSources.fileVersion): the file's identity,
// size, time and the SHA-256 of its bytes on disk, read from the file the
// resolve opened. A file that changes while it is read is still refused
// (recordingSource.unchanged), and nothing is kept from it.
//
// A replay the cache may keep collects every series a model may read
// (seriesWantAll), so that the resolve with the model the class earned
// finds them. The series collected and not asked for are kept, never
// answered: the inputs are those the parent commit answered.

// defaultStateEntries bounds the replays kept by count, beside their
// weight: one per recording, model and switch set.
const defaultStateEntries = 8

// replayedStates is what one replay of a recording read, or the states of
// several replays of the same bytes merged: each state by its cycle, the
// series collected, and the recording's sum and model's cycle count. It is
// never changed once kept: a merge keeps a new value.
type replayedStates struct {
	sum    [sha256.Size]byte
	total  int
	states map[int]*learnreplay.State
	set    *learnreplay.SeriesSet
	want   learnreplay.SeriesWant
	// bytes is the entry's weight in the cache, as the inputs cache weighs
	// a resolved source (heapEstimate).
	bytes int
}

// at is the state at cycle (0 the last) and the earlier ones also picks
// given it, as learnreplay.StatesRead reads them, where every one is held.
func (r *replayedStates) at(cycle int, also func(int) []int) (*learnreplay.State, map[int]*learnreplay.State, bool) {
	if cycle == 0 {
		cycle = r.total
	}
	st, ok := r.states[cycle]
	if !ok {
		return nil, nil, false
	}
	if also == nil {
		return st, nil, true
	}
	early := map[int]*learnreplay.State{}
	for _, c := range also(cycle) {
		if c < 1 || c >= cycle {
			continue
		}
		e, ok := r.states[c]
		if !ok {
			return nil, nil, false
		}
		early[c] = e
	}
	return st, early, true
}

// covers reports whether a set collected with w holds every series want
// names.
func covers(w, want learnreplay.SeriesWant) bool {
	return (w.Latency || !want.Latency) && (w.Mixture || !want.Mixture) && (w.Decode || !want.Decode)
}

// seriesWantAll is every series a resolve reads, for any model.
var seriesWantAll = learnreplay.SeriesWant{Latency: true, Mixture: true, Decode: true}

// stateCache is the server's kept replays, by stateKeyOf.
type stateCache struct {
	once sync.Once
	c    *whatifapi.Cache[*replayedStates]
	// maxBytes is the most the kept replays weigh in all, the newest kept
	// whatever it weighs; 0 is whatifapi.DefaultInputsBytes.
	maxBytes int
	// off keeps no replay: every resolve reads the recording, as before
	// the cache (a test's reference).
	off bool
}

// cache is the cache, made on first use.
func (s *stateCache) cache() *whatifapi.Cache[*replayedStates] {
	s.once.Do(func() {
		n := s.maxBytes
		if n <= 0 {
			n = whatifapi.DefaultInputsBytes
		}
		s.c = whatifapi.NewCache(defaultStateEntries, n, func(r *replayedStates) int { return r.bytes })
	})
	return s.c
}

// stateKeyOf names the replay f reads of the bytes version names: the
// model and namespace it asks, and the replay's switches
// (answerFlags.replayOptions). The cycle is not in it: one replay reads the
// states of several cycles (replayedStates.at).
func stateKeyOf(version string, f *answerFlags) string {
	b, err := json.Marshal(struct {
		Version, Namespace, Model string
		Switches                  map[string]map[string]bool
	}{version, f.window.namespace, f.model, f.replayOptions().Switches})
	if err != nil {
		// A struct of strings and maps of bools always marshals.
		panic(err)
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// stateKey is the key f's replay of data is kept under, "" where it is not
// kept: a recording in memory (a Prometheus window), one read with only
// some of its cycles (whatifapi.SourceRequest.Cycles), or a file whose
// version cannot be read.
func (s *servedSources) stateKey(ctx context.Context, f *answerFlags, src whatifapi.SourceRequest, data *recordingSource) string {
	if s.states.off || f.prometheus() || src.Cycles != nil || data.file == nil {
		return ""
	}
	version, ok := s.fileVersion(ctx, data.file, data.path, "")
	if !ok {
		return ""
	}
	return stateKeyOf(version, f)
}

// statesOf is f.stateOf, read from the replay kept under key where it
// holds every state f reads and every series it asks: the recording is
// then not read at all, and data's sum is the one the replay summed.
func (s *servedSources) statesOf(ctx context.Context, key, name string, f *answerFlags, data *recordingSource) (*learnreplay.State, error) {
	cycle, _ := f.cycleNumber()
	also := f.alsoCycles()
	if key != "" {
		if r, ok := s.states.cache().Get(key); ok && covers(r.want, *f.readSeries) {
			if st, early, ok := r.at(cycle, also); ok {
				data.sum = r.sum
				f.seriesSet = r.set
				f.setEarly(early)
				return st, nil
			}
		}
	}
	return f.stateOf(ctx, name, data)
}

// keepStates keeps what f's replay of data read under key, beside the
// states of the same bytes already kept there. The caller has checked that
// the file did not change while it was read.
func (s *servedSources) keepStates(key string, f *answerFlags, st *learnreplay.State, data *recordingSource) {
	if key == "" || f.seriesSet == nil {
		return
	}
	states := map[int]*learnreplay.State{st.Cycle: st}
	maps.Copy(states, f.early())
	r := &replayedStates{sum: data.sum, total: st.Cycles, states: states, set: f.seriesSet, want: *f.readSeries}
	c := s.states.cache()
	if old, ok := c.Get(key); ok && old.sum == r.sum && old.total == r.total && old.want == r.want {
		// The same bytes, read again at other cycles: one set of series
		// serves every cycle (learnreplay.StatesRead), so the old one is
		// kept with every state.
		merged := maps.Clone(old.states)
		maps.Copy(merged, states)
		r.states, r.set = merged, old.set
	}
	r.bytes = heapEstimate(sizeOf(r.states) + sizeOf(r.set))
	c.Put(key, r)
}
