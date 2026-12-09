package whatifapi

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// liveResolver is a Resolver that replays the controller over a live
// window with fakeReplayer, records each request it was opened with, and
// fails to open where openErr is set.
type liveResolver struct {
	*fakeReplayer
	openErr error
	rmu     sync.Mutex
	reqs    []InputsRequest
}

func (l *liveResolver) Resolve(context.Context, InputsRequest) (*Resolved, error) {
	return nil, errors.New("not used")
}

func (l *liveResolver) ReplayController(ctx context.Context, req InputsRequest, set string, slo ControllerSLO) (ControllerStepper, error) {
	l.rmu.Lock()
	l.reqs = append(l.reqs, req)
	l.rmu.Unlock()
	if l.openErr != nil {
		return nil, l.openErr
	}
	return l.fakeReplayer.ReplayController(ctx, req, set, slo)
}

// newLiveServer is a live-mode server (no playback) whose sources replay
// the controller over n cycles.
func newLiveServer(n int) (*Server, *liveResolver) {
	r := &liveResolver{fakeReplayer: &fakeReplayer{n: n, warm: 3, opens: map[string]int{}, stepped: map[string]int{}}}
	return New(Config{Resolver: r}), r
}

// liveEntry is the inputs of a Prometheus window that carries none of the
// controller's own series.
func liveEntry() *inputsEntry {
	from, to := playT0, playT0.Add(time.Hour)
	return &inputsEntry{id: "sha256:live", doc: InputsResponse{Model: "m", Namespace: "ns",
		Source: SourceInfo{Kind: SourcePrometheus, From: &from, To: &to},
		Fleet:  FleetInfo{Decode: RoleInfo{Variant: "d"}}}}
}

// livePlan is a day plan of three five-minute buckets from playT0, at a
// TPOT mean target of tpot seconds (none at 0).
func livePlan(t *testing.T, tpot float64) []byte {
	t.Helper()
	step := 5 * time.Minute
	plan := DayPlanResponse{Step: step.Seconds(), Buckets: []DayBucket{{Start: playT0}, {Start: playT0.Add(step)}, {Start: playT0.Add(2 * step)}}}
	if tpot > 0 {
		plan.TPOT = &ResolvedObjective{Statistic: statisticMean, Target: tpot}
	}
	body, err := marshal(plan)
	require.NoError(t, err)
	return body
}

// settled is the day plan with the controller as shipped replayed, once
// the replay is no longer replaying.
func settled(t *testing.T, s *Server, body []byte, e *inputsEntry) DayPlanResponse {
	t.Helper()
	var got DayPlanResponse
	require.Eventually(t, func() bool {
		got = patchedPlan(t, s, body, e, ControllerAsShipped)
		return got.ControllerReplay != nil && got.ControllerReplay.Status != ControllerReplaying
	}, 10*time.Second, 5*time.Millisecond)
	return got
}

// A live window with none of the controller's series: the day plan carries
// the controller replayed over the window the inputs read, labelled as the
// replayed one, on every bucket; asked again it is a lookup.
func TestLiveControllerReplay_OnALiveWindow(t *testing.T) {
	s, r := newLiveServer(40)
	e := liveEntry()
	got := settled(t, s, livePlan(t, 0), e)
	st := got.ControllerReplay
	assert.Equal(t, LabelControllerReplayed, st.Label)
	assert.Equal(t, ControllerDone, st.Status, st.Detail)
	assert.True(t, st.CaughtUp)
	assert.Equal(t, 40, st.Cycles)
	assert.Equal(t, 3, st.WarmUpCycles)
	require.NotNil(t, got.Buckets[0].ControllerReplayed)
	require.NotNil(t, got.Buckets[1].ControllerReplayed)
	assert.Equal(t, medianInt(seq(21, 40)), got.Buckets[1].ControllerReplayed.Needed.Decode)
	assert.True(t, got.Buckets[0].ControllerReplayedWarmUp)
	assert.Nil(t, got.Buckets[2].ControllerReplayed, "no cycle of the window there")

	r.rmu.Lock()
	require.Len(t, r.reqs, 1)
	req := r.reqs[0]
	r.rmu.Unlock()
	require.NotNil(t, req.Source)
	assert.Equal(t, InputsRequest{Model: "m", DecodeVariant: "d", Source: &SourceRequest{Kind: SourcePrometheus, Namespace: "ns",
		From: "2026-11-17T18:40:00Z", To: "2026-11-17T19:40:00Z"}}, req, "the window the inputs read, not a later last hour")

	settled(t, s, livePlan(t, 0), e)
	assert.Equal(t, map[string]int{ControllerAsShipped: 1}, r.opens, "asked again, the replay kept is read")
}

// A live window that carries the controller's own series keeps them: no
// replay is run, and none is drawn beside them.
func TestLiveControllerReplay_TheControllersOwnSeriesWin(t *testing.T) {
	s, r := newLiveServer(40)
	e := liveEntry()
	e.series = []SeriesSample{{At: playT0, Controller: &SeriesController{DecodeSuggested: 2, DecodeProvided: 2, SuggestedRead: true, ProvidedRead: true}}}
	got := patchedPlan(t, s, livePlan(t, 0), e, ControllerAsShipped)
	assert.Equal(t, ControllerUnavailable, got.ControllerReplay.Status)
	assert.Contains(t, got.ControllerReplay.Detail, "controller's own figures")
	for _, b := range got.Buckets {
		assert.Nil(t, b.ControllerReplayed)
	}
	assert.Empty(t, r.opens, "no replay opened")
}

// A new SLO replays the controller again over the window, at that SLO; the
// SLO asked before is still kept.
func TestLiveControllerReplay_AnSLOChangeReplaysAgain(t *testing.T) {
	s, r := newLiveServer(40)
	e := liveEntry()
	loose := settled(t, s, livePlan(t, 0), e)
	tight := settled(t, s, livePlan(t, 0.02), e)
	require.NotNil(t, tight.ControllerReplay.SLO)
	require.NotNil(t, tight.ControllerReplay.SLO.TPOT)
	assert.InDelta(t, 0.02, tight.ControllerReplay.SLO.TPOT.Seconds, 1e-12)
	assert.Equal(t, loose.Buckets[1].ControllerReplayed.Needed.Decode+1000, tight.Buckets[1].ControllerReplayed.Needed.Decode,
		"the tight target binds in the replay at it")
	assert.Equal(t, map[string]int{ControllerAsShipped: 2}, r.opens, "one replay per SLO")
	settled(t, s, livePlan(t, 0), e)
	assert.Equal(t, map[string]int{ControllerAsShipped: 2}, r.opens, "back at the first SLO, a lookup")
}

// A replay that cannot run, or decides nothing over the window, fails with
// why and draws nothing: the panel falls back to the planner's figure and
// says why, never an empty controller line.
func TestLiveControllerReplay_AFailureSaysWhy(t *testing.T) {
	s, r := newLiveServer(40)
	r.openErr = errors.New("prometheus: connection refused")
	got := settled(t, s, livePlan(t, 0), liveEntry())
	assert.Equal(t, ControllerFailed, got.ControllerReplay.Status)
	assert.Equal(t, "prometheus: connection refused", got.ControllerReplay.Detail)
	for _, b := range got.Buckets {
		assert.Nil(t, b.ControllerReplayed)
	}

	s, _ = newLiveServer(0)
	got = settled(t, s, livePlan(t, 0), liveEntry())
	assert.Equal(t, ControllerFailed, got.ControllerReplay.Status)
	assert.Equal(t, "the window holds no cycle of the model to replay", got.ControllerReplay.Detail)

	assert.Contains(t, liveReplayVerdict([]ReplayedCycle{{Cycle: 1, Failed: "too little data"}, {Cycle: 2}}),
		"decided nothing at any of the window's 2 cycles (the first failure: too little data)")
	assert.Empty(t, liveReplayVerdict([]ReplayedCycle{{Cycle: 1}, {Cycle: 2, Controller: SeriesController{ProvidedRead: true}}}))
}

// The live replay says the scaling policy it runs at, as the server was
// given it (Config.ControllerPolicy): the page states the band and whether
// it was read.
func TestLiveControllerReplay_SaysItsScalingPolicy(t *testing.T) {
	r := &liveResolver{fakeReplayer: &fakeReplayer{n: 4, warm: 0, opens: map[string]int{}, stepped: map[string]int{}}}
	want := &ControllerPolicy{ScaleUpThreshold: 0.85, ScaleDownBoundary: 0.7, Source: "defaults", Words: "scaling policy: defaults"}
	s := New(Config{Resolver: r, ControllerPolicy: want})
	got := settled(t, s, livePlan(t, 0), liveEntry())
	require.NotNil(t, got.ControllerReplay.Policy)
	assert.Equal(t, *want, *got.ControllerReplay.Policy)
}
