package whatifapi

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeReplayer replays n cycles of playTimes: cycle i orders X = i (shipped)
// or 2i (the planner's recipe) decode replicas, plus 1000 at a TPOT target
// under 30 ms (the SLO binds), Y one fewer, the first warm cycles a
// warm-up. It counts each set's opens and the cycles stepped, and each
// SLO it was opened at, and the steppers closed.
type fakeReplayer struct {
	mu      sync.Mutex
	n, warm int
	// failAt is a cycle whose analysis fails (0: none), and unboundedFrom
	// the first cycle replayed with no ScaledObject floor or ceiling (0:
	// none).
	failAt, unboundedFrom int
	opens                 map[string]int
	stepped               map[string]int
	slos                  []ControllerSLO
	closed                int
}

func (f *fakeReplayer) ReplayController(_ context.Context, _ InputsRequest, set string, slo ControllerSLO) (ControllerStepper, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opens[set]++
	f.slos = append(f.slos, slo)
	return &fakeStepper{f: f, set: set, slo: slo, times: playTimes(f.n)}, nil
}

type fakeStepper struct {
	f     *fakeReplayer
	set   string
	slo   ControllerSLO
	times []time.Time
	i     int
}

func (s *fakeStepper) Next(context.Context) (ReplayedCycle, bool, error) {
	if s.i >= len(s.times) {
		return ReplayedCycle{}, false, nil
	}
	s.i++
	s.f.mu.Lock()
	s.f.stepped[s.set]++
	s.f.mu.Unlock()
	if s.i == s.f.failAt {
		return ReplayedCycle{Cycle: s.i, At: s.times[s.i-1], Failed: "the analysis broke"}, true, nil
	}
	x := s.i
	if s.set == ControllerPlannerRecipe {
		x = 2 * s.i
	}
	if s.slo.TPOT != nil && s.slo.TPOT.Seconds < 0.03 {
		x += 1000
	}
	return ReplayedCycle{Cycle: s.i, At: s.times[s.i-1], WarmUp: s.i <= s.f.warm, Unbounded: s.f.unboundedFrom > 0 && s.i >= s.f.unboundedFrom,
		Controller: SeriesController{DecodeSuggested: x, DecodeProvided: x - 1, SuggestedRead: true, ProvidedRead: true}}, true, nil
}

func (s *fakeStepper) Close() error {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	s.f.closed++
	return nil
}

// dayEntry is the inputs entry of the recording the fake playback plays.
func dayEntry() *inputsEntry {
	return &inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "day.jsonl.gz"}}}
}

// askReplay asks p for set's replay at slo, as a day plan does, and
// returns what it has replayed.
func askReplay(p *playback, set string, slo ControllerSLO) ([]ReplayedCycle, DayControllerReplay) {
	return p.controllerCycles(dayEntry(), set, slo)
}

// drain does the playback's work until there is none.
func drain(p *playback) {
	for p.work(context.Background()) {
	}
}

// newReplayedPlayback is a warmed fake playback of n cycles whose cursor
// sits at cycle at (paused), with a fake controller replayer.
func newReplayedPlayback(t *testing.T, n int, at int) (*Server, *fakeReplayer) {
	t.Helper()
	s, _ := newWarmedPlayback(t, n, 4, time.Duration(at-1)*15*time.Second)
	r := &fakeReplayer{n: n, warm: 3, opens: map[string]int{}, stepped: map[string]int{}}
	s.playback.replayer = r
	return s, r
}

// The replay follows the cursor, one switch set after the other, and keeps
// each set's cycles apart: a seek back reads what it kept, a seek forward
// steps on from where it stopped, and neither opens the recording again.
func TestControllerReplay_FollowsTheCursorPerSwitchSet(t *testing.T) {
	s, r := newReplayedPlayback(t, 400, 101)
	p := s.playback
	askReplay(p, ControllerAsShipped, ControllerSLO{})
	askReplay(p, ControllerPlannerRecipe, ControllerSLO{})
	drain(p)
	sh, _ := p.controllerCycles(&inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "day.jsonl.gz"}}}, ControllerAsShipped, ControllerSLO{})
	pl, st := p.controllerCycles(&inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "day.jsonl.gz"}}}, ControllerPlannerRecipe, ControllerSLO{})
	require.Len(t, sh, 101, "replayed to the cursor, no further")
	require.Len(t, pl, 101)
	assert.Equal(t, 101, sh[100].Controller.DecodeSuggested)
	assert.Equal(t, 202, pl[100].Controller.DecodeSuggested, "each switch set keeps its own cycles")
	assert.Equal(t, ControllerReplaying, st.Status)
	assert.Equal(t, 3, st.WarmUpCycles)

	require.NoError(t, p.move(PlaybackRequest{SeekCycle: 1}))
	for p.work(context.Background()) {
	}
	require.NoError(t, p.move(PlaybackRequest{SeekCycle: 400}))
	for p.work(context.Background()) {
	}
	sh, st = p.controllerCycles(&inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "day.jsonl.gz"}}}, ControllerAsShipped, ControllerSLO{})
	assert.Len(t, sh, 400)
	assert.Equal(t, ControllerDone, st.Status, "past the last cycle the replay is done")
	assert.Equal(t, map[string]int{ControllerAsShipped: 1, ControllerPlannerRecipe: 1}, r.opens, "one open per switch set")
	assert.Equal(t, map[string]int{ControllerAsShipped: 400, ControllerPlannerRecipe: 400}, r.stepped, "no cycle stepped twice")
}

// After a seek back the replay keeps every cycle it reached, but its state
// says how far it has replayed up to the cursor, not past it: the panel's
// note read "4400 cycles so far through 12:59" with the cursor at 22:49.
func TestControllerReplay_ASeekBackCountsToTheCursor(t *testing.T) {
	s, r := newReplayedPlayback(t, 400, 101)
	p := s.playback
	askReplay(p, ControllerAsShipped, ControllerSLO{})
	askReplay(p, ControllerPlannerRecipe, ControllerSLO{})
	drain(p)
	e := dayEntry()
	require.NoError(t, p.move(PlaybackRequest{SeekCycle: 40}))
	for p.work(context.Background()) {
	}
	cycles, st := p.controllerCycles(e, ControllerAsShipped, ControllerSLO{})
	assert.Len(t, cycles, 40, "the cycles up to the cursor")
	assert.Equal(t, 40, st.Cycles)
	require.NotNil(t, st.Through)
	assert.Equal(t, playTimes(400)[39], *st.Through, "through the cursor's cycle")
	assert.Equal(t, 3, st.WarmUpCycles)
	require.NotNil(t, st.WarmUpThrough)
	assert.Equal(t, playTimes(400)[2], *st.WarmUpThrough, "the warm-up ends at its last cycle")
	assert.Equal(t, map[string]int{ControllerAsShipped: 101, ControllerPlannerRecipe: 101}, r.stepped, "the cycles past the cursor are kept, not replayed again")
}

// A day plan asked for a switch set carries the replayed controller on the
// buckets it reached, medians as the recorded controller's, and its state;
// one of another source says it is unavailable, and one asked for none is
// unchanged.
func TestControllerReplay_OnTheDayPlanBuckets(t *testing.T) {
	s, _ := newReplayedPlayback(t, 400, 40)
	askReplay(s.playback, ControllerAsShipped, ControllerSLO{})
	askReplay(s.playback, ControllerPlannerRecipe, ControllerSLO{})
	drain(s.playback)
	step := 5 * time.Minute
	plan := DayPlanResponse{Step: step.Seconds(), Buckets: []DayBucket{{Start: playT0}, {Start: playT0.Add(step)}, {Start: playT0.Add(2 * step)}}}
	body, err := marshal(plan)
	require.NoError(t, err)
	e := &inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "day.jsonl.gz"}}}

	same, err := s.withReplayedController(context.Background(), body, e, "", "")
	require.NoError(t, err)
	assert.Equal(t, string(body), string(same), "a plan asked for no switch set is unchanged")

	got := patchedPlan(t, s, body, e, ControllerPlannerRecipe)
	require.NotNil(t, got.ControllerReplay)
	assert.Equal(t, LabelControllerReplayed, got.ControllerReplay.Label)
	assert.Equal(t, "controller with the planner's recipe", got.ControllerReplay.SetLabel)
	assert.Equal(t, 40, got.ControllerReplay.Cycles)
	b0, b1, b2 := got.Buckets[0], got.Buckets[1], got.Buckets[2]
	require.NotNil(t, b0.ControllerReplayed)
	// Bucket 0 is cycles 1..20, bucket 1 cycles 21..40, X = 2i.
	assert.Equal(t, medianInt(evens(1, 20)), b0.ControllerReplayed.Needed.Decode)
	assert.True(t, b0.ControllerReplayedWarmUp, "bucket 0 holds the warm-up cycles")
	require.NotNil(t, b1.ControllerReplayed)
	assert.Equal(t, medianInt(evens(21, 40)), b1.ControllerReplayed.Needed.Decode)
	assert.Equal(t, medianInt(evens(21, 40))-1, b1.ControllerReplayed.Planned.Decode)
	assert.False(t, b1.ControllerReplayedWarmUp)
	assert.Nil(t, b2.ControllerReplayed, "bucket 2 is past the cycles the replay reached")
	shipped := patchedPlan(t, s, body, e, ControllerAsShipped)
	assert.NotEqual(t, shipped.Buckets[1].ControllerReplayed.Needed.Decode, b1.ControllerReplayed.Needed.Decode,
		"the switch set asked is the one drawn")

	other := patchedPlan(t, s, body, &inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "other.jsonl.gz"}}}, ControllerAsShipped)
	assert.Equal(t, ControllerUnavailable, other.ControllerReplay.Status)
	assert.Nil(t, other.Buckets[0].ControllerReplayed)

	assert.Error(t, checkControllerSet("nosuch"))
	assert.NoError(t, checkControllerSet(ControllerAsShipped))

	// The page's SLO source is echoed, so the answer says which SLO the
	// replay ran at; one the page cannot send is refused.
	assert.Equal(t, "edited", shipped.ControllerReplay.SLOSource)
	assert.Error(t, checkControllerSLOSource("nosuch"))
	assert.NoError(t, checkControllerSLOSource(""))
	assert.NoError(t, checkControllerSLOSource("measured"))
}

// patchedPlan is body with set's replayed controller, decoded.
func patchedPlan(t *testing.T, s *Server, body []byte, e *inputsEntry, set string) DayPlanResponse {
	t.Helper()
	b, err := s.withReplayedController(context.Background(), body, e, set, "edited")
	require.NoError(t, err)
	var out DayPlanResponse
	require.NoError(t, json.Unmarshal(b, &out))
	return out
}

// evens is 2i for i from lo to hi.
func evens(lo, hi int) []int {
	var out []int
	for i := lo; i <= hi; i++ {
		out = append(out, 2*i)
	}
	return out
}

// The replayed controller and the snapshot fits take turns: a replay far
// behind the cursor does not hold the cursor's figures until it catches up.
func TestControllerReplay_TakesTurnsWithTheFits(t *testing.T) {
	s, f := newWarmedPlayback(t, 1000, 4, 999*15*time.Second)
	r := &fakeReplayer{n: 1000, opens: map[string]int{}, stepped: map[string]int{}}
	s.playback.replayer = r
	askReplay(s.playback, ControllerAsShipped, ControllerSLO{})
	for range 2 {
		require.True(t, s.playback.work(context.Background()))
	}
	f.mu.Lock()
	fitted := len(f.fitted)
	f.mu.Unlock()
	assert.Equal(t, 1, fitted, "one of the first two pieces of work is a fit")
	r.mu.Lock()
	defer r.mu.Unlock()
	assert.Equal(t, controllerChunk, r.stepped[ControllerAsShipped], "and the other a chunk of the replay")
}

// A cycle whose analysis fails decides nothing, is logged once, and the
// replay goes on, as the controller goes on at its next cycle.
func TestControllerReplay_GoesOnPastAFailedCycle(t *testing.T) {
	s, r := newReplayedPlayback(t, 100, 100)
	r.failAt = 7
	var logs []string
	s.playback.cfg.Log = func(line string) { logs = append(logs, line) }
	askReplay(s.playback, ControllerAsShipped, ControllerSLO{})
	askReplay(s.playback, ControllerPlannerRecipe, ControllerSLO{})
	drain(s.playback)
	e := &inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "day.jsonl.gz"}}}
	sh, st := s.playback.controllerCycles(e, ControllerAsShipped, ControllerSLO{})
	require.Len(t, sh, 100, "replayed past the failed cycle")
	assert.Equal(t, "the analysis broke", sh[6].Failed)
	assert.False(t, sh[6].Controller.SuggestedRead, "the failed cycle decided nothing")
	assert.True(t, sh[7].Controller.SuggestedRead)
	assert.NotEqual(t, ControllerFailed, st.Status)
	assert.Empty(t, st.Detail)
	var said []string
	for _, l := range logs {
		if strings.Contains(l, "decided nothing") {
			said = append(said, l)
		}
	}
	require.Len(t, said, 2, "logged once per switch set: %v", logs)
	assert.Contains(t, said[0], "decided nothing at cycle 7")
}

// A replay over cycles the recording carries no ScaledObject floor or
// ceiling for says so in its state, which the panel's note shows: the
// controller ran unbounded there. One with bounds says nothing.
func TestControllerReplay_SaysWhereItRanUnbounded(t *testing.T) {
	e := &inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "day.jsonl.gz"}}}
	s, r := newReplayedPlayback(t, 100, 100)
	r.unboundedFrom = 61
	// A replay runs once a day plan asks for it.
	askReplay(s.playback, ControllerAsShipped, ControllerSLO{})
	drain(s.playback)
	_, st := s.playback.controllerCycles(e, ControllerAsShipped, ControllerSLO{})
	assert.Equal(t, ControllerDone, st.Status)
	assert.Equal(t, "it ran with no ScaledObject floor or ceiling at 40 of the 100 cycles replayed, "+
		"where the recording carries none (no HPA in the capture)", st.Detail)

	s, _ = newReplayedPlayback(t, 100, 100)
	askReplay(s.playback, ControllerAsShipped, ControllerSLO{})
	drain(s.playback)
	_, st = s.playback.controllerCycles(e, ControllerAsShipped, ControllerSLO{})
	assert.Empty(t, st.Detail, "bounded at every cycle")
}

// A bucket whose samples carry a controller with no figure in it (replayed
// cycles that decided nothing, a zero short alone) has no controller
// reading: nil, never an empty one the page would draw as a source.
func TestControllerOf_AnEmptyReadingIsNone(t *testing.T) {
	at := playT0
	assert.Nil(t, controllerOf([]SeriesSample{{At: at, Controller: &SeriesController{}}}), "a cycle that decided nothing")
	assert.Nil(t, controllerOf([]SeriesSample{{At: at, Controller: &SeriesController{DecodeShort: map[string]int{"quota": 0}}}}),
		"a zero short alone")
	got := controllerOf([]SeriesSample{{At: at, Controller: &SeriesController{}},
		{At: at.Add(15 * time.Second), Controller: &SeriesController{DecodeSuggested: 3, SuggestedRead: true}}})
	require.NotNil(t, got, "one decided cycle is a reading")
	require.NotNil(t, got.Needed)
	assert.Equal(t, 3, got.Needed.Decode)
	assert.Nil(t, got.Planned)
}

// A seek fits the cursor's snapshot before the replayed controller steps
// toward the cursor: the page's figures wait on that fit, and the
// controller's replay of a production day to the cursor takes minutes.
func TestControllerReplay_WaitsForTheCursorsSnapshot(t *testing.T) {
	s, f := newWarmedPlayback(t, 5761, 6, 6*time.Hour)
	r := &fakeReplayer{n: 5761, warm: 3, opens: map[string]int{}, stepped: map[string]int{}}
	s.playback.replayer = r
	askReplay(s.playback, ControllerAsShipped, ControllerSLO{})
	require.NoError(t, s.playback.move(PlaybackRequest{SeekCycle: 4400}))
	require.True(t, s.playback.work(context.Background()))
	assert.Equal(t, []int{3844}, f.fitted, "the cursor's snapshot first")
	assert.Empty(t, r.stepped, "no controller cycle before it")
	require.True(t, s.playback.work(context.Background()))
	assert.Equal(t, []int{3844}, f.fitted, "then the controller, before the other snapshots")
	assert.NotEmpty(t, r.stepped)
}

// A day plan at another SLO is the controller whose SLO analyzer was set to
// it, replayed again: a replay of its own from the recording's first cycle,
// which says it has not caught up until it reaches the cursor, and whose
// figures are its own. The replay at the first SLO is kept: asked again, it
// is read, not replayed again.
func TestControllerReplay_AnotherSLOIsReplayedAgain(t *testing.T) {
	s, r := newReplayedPlayback(t, 400, 101)
	p := s.playback
	loose := ControllerSLO{TPOT: &PolicyObjective{Statistic: statisticMean, Seconds: 0.05}}
	tight := ControllerSLO{TPOT: &PolicyObjective{Statistic: statisticMean, Seconds: 0.02}}
	_, st := askReplay(p, ControllerAsShipped, loose)
	assert.False(t, st.CaughtUp, "asked, not replayed yet")
	drain(p)
	at, st := askReplay(p, ControllerAsShipped, loose)
	require.Len(t, at, 101)
	assert.True(t, st.CaughtUp)
	require.NotNil(t, st.SLO)
	assert.Equal(t, loose.key(), st.SLO.key(), "the state says the SLO it was replayed at")

	moved, st := askReplay(p, ControllerAsShipped, tight)
	assert.Empty(t, moved, "a new SLO starts from the first cycle")
	assert.False(t, st.CaughtUp, "and says it is still replaying")
	assert.Equal(t, ControllerReplaying, st.Status)
	drain(p)
	moved, st = askReplay(p, ControllerAsShipped, tight)
	require.Len(t, moved, 101)
	assert.True(t, st.CaughtUp)
	assert.Equal(t, 1101, moved[100].Controller.DecodeSuggested, "the tight SLO's own figures")
	again, _ := askReplay(p, ControllerAsShipped, loose)
	assert.Equal(t, 101, again[100].Controller.DecodeSuggested, "the first SLO's kept")
	assert.Equal(t, map[string]int{ControllerAsShipped: 2}, r.opens, "one open per SLO, none for the one asked again")
	assert.Equal(t, map[string]int{ControllerAsShipped: 202}, r.stepped)
	require.Len(t, r.slos, 2)
	assert.Equal(t, tight.key(), r.slos[1].key(), "the replayer was given the SLO asked")
}

// The replays kept are bounded: past controllerReplaysKept the least
// recently asked is dropped and its stepper closed by the work goroutine,
// and asked again it starts over.
func TestControllerReplay_KeepsABoundedNumberOfSLOs(t *testing.T) {
	s, r := newReplayedPlayback(t, 200, 200)
	p := s.playback
	slo := func(i int) ControllerSLO {
		return ControllerSLO{TTFT: &PolicyObjective{Statistic: "p90", Seconds: float64(i + 1)}}
	}
	for i := range controllerReplaysKept + 1 {
		askReplay(p, ControllerAsShipped, slo(i))
		// Each opened before the next is asked: every replay holds an
		// open stepper.
		for opened := false; !opened; {
			require.True(t, p.work(context.Background()), "replay %d never opened", i)
			r.mu.Lock()
			opened = len(r.slos) == i+1
			r.mu.Unlock()
		}
	}
	assert.Equal(t, controllerReplaysKept, p.ctl.len())
	drain(p)
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	assert.Equal(t, controllerReplaysKept+1, closed, "every stepper closed: the dropped one and each at its end")
	first, st := askReplay(p, ControllerAsShipped, slo(0))
	assert.Empty(t, first, "the dropped replay starts over")
	assert.False(t, st.CaughtUp)
}

// A plan's targets are carried as far as a controller's policy states them:
// a TTFT as a mean or at a whole percentile from p50 to p99, a TPOT as a
// mean; any other is named as left out, and two plans alike in what is
// carried share a key.
func TestControllerSLOOf(t *testing.T) {
	got := controllerSLOOf(&ResolvedObjective{Statistic: "p90", Target: 1}, &ResolvedObjective{Statistic: statisticMean, Target: 0.05})
	require.NotNil(t, got.TTFT)
	require.NotNil(t, got.TPOT)
	assert.Empty(t, got.Unstated)
	mean := controllerSLOOf(&ResolvedObjective{Statistic: statisticMean, Target: 1}, &ResolvedObjective{Statistic: "p90", Target: 0.05})
	require.NotNil(t, mean.TTFT, "a TTFT mean is carried")
	assert.Equal(t, statisticMean, mean.TTFT.Statistic)
	assert.Nil(t, mean.TPOT)
	assert.Equal(t, []string{"TPOT p90"}, mean.Unstated)
	odd := controllerSLOOf(&ResolvedObjective{Statistic: "p99.9", Target: 1}, &ResolvedObjective{Statistic: "p90", Target: 0.05})
	assert.Nil(t, odd.TTFT)
	assert.Nil(t, odd.TPOT)
	assert.Equal(t, []string{"TPOT p90", "TTFT p99.9"}, odd.Unstated)
	other := controllerSLOOf(&ResolvedObjective{Statistic: "p40", Target: 2}, &ResolvedObjective{Statistic: "p95", Target: 0.07})
	assert.Equal(t, odd.key(), other.key(), "nothing carried: one replay, at the recording's own SLO")
	assert.NotEqual(t, got.key(), odd.key())
	none := controllerSLOOf(nil, nil)
	assert.Equal(t, "-|-", none.key())
}

// A day plan's SLO is the replay's: the plan at a tight TPOT target reads
// that replay's figures, and the state names the SLO.
func TestControllerReplay_TheDayPlansSLOIsTheReplays(t *testing.T) {
	s, _ := newReplayedPlayback(t, 400, 40)
	step := 5 * time.Minute
	plan := DayPlanResponse{Step: step.Seconds(), Buckets: []DayBucket{{Start: playT0}, {Start: playT0.Add(step)}},
		TTFT: &ResolvedObjective{Statistic: "p90", Target: 1}, TPOT: &ResolvedObjective{Statistic: statisticMean, Target: 0.02}}
	body, err := marshal(plan)
	require.NoError(t, err)
	got := patchedPlan(t, s, body, dayEntry(), ControllerAsShipped)
	require.NotNil(t, got.ControllerReplay.SLO)
	assert.False(t, got.ControllerReplay.CaughtUp)
	drain(s.playback)
	got = patchedPlan(t, s, body, dayEntry(), ControllerAsShipped)
	assert.True(t, got.ControllerReplay.CaughtUp)
	require.NotNil(t, got.ControllerReplay.SLO.TPOT)
	assert.InDelta(t, 0.02, got.ControllerReplay.SLO.TPOT.Seconds, 1e-12)
	require.NotNil(t, got.Buckets[1].ControllerReplayed)
	assert.Equal(t, medianInt(seq(1021, 1040)), got.Buckets[1].ControllerReplayed.Needed.Decode, "X at the tight SLO")
}

// seq is lo through hi.
func seq(lo, hi int) []int {
	var out []int
	for i := lo; i <= hi; i++ {
		out = append(out, i)
	}
	return out
}
