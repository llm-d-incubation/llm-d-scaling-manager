package whatifapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// swingReplayer replays a passive controller whose decode recommendation
// swings between 11 and 13 from one cycle to the next, while 5 prefill and
// 11 decode replicas keep running: what a bucket's median hides.
type swingReplayer struct{ n int }

func (r *swingReplayer) ReplayController(context.Context, InputsRequest, string, ControllerSLO) (ControllerStepper, error) {
	return &swingStepper{times: playTimes(r.n)}, nil
}

type swingStepper struct {
	times []time.Time
	i     int
}

// Next is cycle i: X decode 11 on odd cycles and 14 on even ones, Y the
// same held at 13 by maxReplicas; cycle 5 fails; cycles 1 and 2 are the
// warm-up.
func (s *swingStepper) Next(context.Context) (ReplayedCycle, bool, error) {
	if s.i >= len(s.times) {
		return ReplayedCycle{}, false, nil
	}
	s.i++
	at := s.times[s.i-1]
	if s.i == 5 {
		return ReplayedCycle{Cycle: s.i, At: at, Failed: "the analysis broke"}, true, nil
	}
	x := 11
	if s.i%2 == 0 {
		x = 14
	}
	c := SeriesController{PrefillSuggested: 5, DecodeSuggested: x, SuggestedRead: true,
		PrefillProvided: 5, DecodeProvided: min(x, 13), ProvidedRead: true,
		Paths: map[string][]string{"decode": {"C1-single"}}}
	if x > 13 {
		c.DecodeShort = map[string]int{"max-replicas": x - 13}
	}
	return ReplayedCycle{Cycle: s.i, At: at, WarmUp: s.i <= 2, Controller: c}, true, nil
}

func (s *swingStepper) Close() error { return nil }

// replayedCycles is the day plan's controllerCycles for a plan of two
// 5-minute buckets over a recording whose cursor sits at cycle 40, with
// the source's own cycles running 5 prefill and 11 decode from cycle 3.
func replayedCycles(t *testing.T) ([]map[string]any, map[string]any) {
	t.Helper()
	s, _ := newWarmedPlayback(t, 400, 4, 39*15*time.Second)
	s.playback.replayer = &swingReplayer{n: 400}
	e := &inputsEntry{doc: InputsResponse{Source: SourceInfo{Kind: SourceRecording, Name: "day.jsonl.gz"}}}
	for _, at := range playTimes(400)[2:] {
		e.series = append(e.series, SeriesSample{At: at, Prefill: 5, Decode: 11})
	}
	ask := func() []byte {
		step := 5 * time.Minute
		body, err := marshal(DayPlanResponse{Step: step.Seconds(), Buckets: []DayBucket{{Start: playT0}, {Start: playT0.Add(step)}}})
		require.NoError(t, err)
		out, err := s.withReplayedController(context.Background(), body, e, ControllerAsShipped, "")
		require.NoError(t, err)
		return out
	}
	ask()
	drain(s.playback)
	var plan map[string]any
	require.NoError(t, json.Unmarshal(ask(), &plan))
	raw, _ := plan["controllerCycles"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, c := range raw {
		m, _ := c.(map[string]any)
		out = append(out, m)
	}
	return out, plan
}

// counts is a FleetCounts read back from JSON, nil where absent.
func counts(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// The day plan gives every cycle the controller replayed, not only each
// bucket's median: in passive mode the recommendation swings while the
// running replicas stay put, and only the cycles show it.
func TestControllerReplay_GivesEveryCycle(t *testing.T) {
	cycles, plan := replayedCycles(t)
	require.Len(t, cycles, 40, "every cycle the replay reached, in the plan's buckets")
	for i, c := range cycles {
		assert.EqualValues(t, i+1, c["cycle"], "in order")
	}
	at, err := time.Parse(time.RFC3339, cycles[0]["at"].(string))
	require.NoError(t, err)
	assert.True(t, at.Equal(playT0), "each cycle has its time")

	// The swing: Y decode 11, 13, 11, 13 on cycles 6..9.
	for i, want := range []float64{13, 11, 13, 11} {
		c := cycles[5+i]
		assert.EqualValues(t, want, counts(c["recommended"])["decode"], "cycle %d recommended", 6+i)
		assert.EqualValues(t, 5, counts(c["recommended"])["prefill"])
		assert.EqualValues(t, 11, counts(c["running"])["decode"], "cycle %d running stays put", 6+i)
	}
	assert.EqualValues(t, 14, counts(cycles[5]["needed"])["decode"], "X beside Y")
	short, _ := cycles[5]["short"].(map[string]any)
	assert.Equal(t, []any{"max-replicas"}, short["decode"], "why Y is under X, at that cycle")
	assert.Nil(t, cycles[6]["short"], "a cycle with nothing short says none")
	paths, _ := cycles[6]["paths"].(map[string]any)
	assert.Equal(t, []any{"C1-single"}, paths["decode"])

	assert.Equal(t, true, cycles[0]["warmUp"])
	assert.Nil(t, cycles[2]["warmUp"])
	assert.Equal(t, "the analysis broke", cycles[4]["failed"])
	assert.Nil(t, cycles[4]["recommended"], "a failed cycle recommends nothing")
	assert.Nil(t, cycles[0]["running"], "no running count before the source's first cycle")
	assert.NotNil(t, cycles[2]["running"])

	// The bucket medians stay where they were.
	buckets, _ := plan["buckets"].([]any)
	require.Len(t, buckets, 2)
	b0, _ := buckets[0].(map[string]any)
	assert.NotNil(t, b0["controllerReplayed"], "bucket 0 keeps its median")
}

// A plan asked for no switch set gives no cycles.
func TestControllerReplay_NoSetNoCycles(t *testing.T) {
	s, _ := newWarmedPlayback(t, 40, 4, 39*15*time.Second)
	s.playback.replayer = &swingReplayer{n: 40}
	body, err := marshal(DayPlanResponse{Step: 300, Buckets: []DayBucket{{Start: playT0}}})
	require.NoError(t, err)
	out, err := s.withReplayedController(context.Background(), body, dayEntry(), "", "")
	require.NoError(t, err)
	assert.NotContains(t, string(out), "controllerCycles")
}
