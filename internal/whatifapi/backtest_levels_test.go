package whatifapi

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lvStart is the synthetic staircase's first level: 70 s past the clock's
// five minutes, so that no level starts on a clock step.
var lvStart = btT0.Add(70 * time.Second)

// lvSeries is a staircase of levels of hold each, at rates, from lvStart,
// one cycle every btCycle from btT0, its router read over a window of
// window seconds; the levels as the driver's markers give them, with the
// prompt length 1000 or 4000 by turn (an alternating shape).
func lvSeries(rates []float64, hold time.Duration, window float64) ([]SeriesSample, []LatencySample, []BacktestLevel) {
	levels := make([]BacktestLevel, len(rates))
	for i, r := range rates {
		s := lvStart.Add(time.Duration(i) * hold)
		levels[i] = BacktestLevel{N: i + 1, Start: s, End: s.Add(hold), Rate: r, PromptTokens: 1000 + 3000*(i%2), OutputTokens: 100}
	}
	end := levels[len(levels)-1].End
	var s []SeriesSample
	var l []LatencySample
	for at := btT0; !at.After(end); at = at.Add(btCycle) {
		r := rates[0]
		for _, lv := range levels {
			if at.After(lv.Start) {
				r = lv.Rate
			}
		}
		s = append(s, SeriesSample{At: at, Rate: r, RateKnown: true, Prefill: 2, Decode: 2, PromptTokens: 1000, OutputTokens: 100, HasShape: true})
		router := btRouter(r, 0.1)
		router.WindowSeconds = window
		l = append(l, LatencySample{At: at, Router: router})
	}
	return s, l, levels
}

// lvFit is the fit the level tests price with.
func lvFit(t *testing.T, r *stubResolver) *inputsEntry {
	t.Helper()
	fitS, fitL := btEarlier(btSeries(240, 0, 1))
	return btEntry(t, r, "fit", fitS, fitL, btConfig("H100"))
}

// On a staircase with known levels that do not start on the clock, every
// level step is one level: its start is the level's, its inputs are read
// from that level's cycles alone, after the settle, and its measurement
// window lies inside the level (share 1). The clock's steps, on the same
// recording, straddle two levels: that is the problem the mode solves.
func TestBacktestLevelStepsInsideOneLevel(t *testing.T) {
	r := &stubResolver{}
	rates := []float64{4, 9, 4, 9, 4, 9}
	s, l, levels := lvSeries(rates, 300*time.Second, 60)
	test := btEntry(t, r, "t", s, l, btConfig("H100"))
	req := BacktestRequest{StepsBy: StepsByLevels, Levels: levels}
	q, err := backtestQuestionOf(lvFit(t, r), test, req, time.Time{}, "")
	require.NoError(t, err)
	q.source = q.measuredSource()
	steps, _, _ := q.layout()
	require.Len(t, steps, len(levels), "one step per level")
	for k, st := range steps {
		lv := levels[k]
		require.NotNil(t, st.level)
		assert.Equal(t, lv.Start, st.start, "level %d: the step starts with its level", lv.N)
		assert.InDelta(t, 1, st.level.Share, 1e-9, "level %d: its window inside the level", lv.N)
		assert.True(t, !st.windowStart.Before(lv.Start) && !test.series[st.anchor].At.After(lv.End), "level %d: window %s to %s",
			lv.N, st.windowStart, test.series[st.anchor].At)
		require.NotEmpty(t, st.window)
		for _, i := range st.window {
			at := test.series[i].At
			assert.True(t, at.After(lv.Start.Add(q.settle)) && !at.After(lv.End), "level %d: cycle %s outside its settled part", lv.N, at)
		}
	}

	out, err := q.run(context.Background())
	require.NoError(t, err)
	assert.Equal(t, StepsByLevels, out.StepsBy)
	require.NotNil(t, out.Levels)
	assert.Equal(t, LevelsGiven, out.Levels.Source)
	assert.Equal(t, len(levels), out.Levels.Levels)
	assert.Empty(t, out.Levels.Skipped)
	require.Len(t, out.Steps, len(levels))
	for k, st := range out.Steps {
		require.NotNil(t, st.Level, "step %d", k)
		assert.Equal(t, levels[k].N, st.Level.N)
		assert.InDelta(t, rates[k], st.Rate, 1e-9, "level %d: priced at its own rate alone", st.Level.N)
		assert.Equal(t, levels[k].shape(), st.Level.Shape)
	}
	assert.Equal(t, "in=1000 out=100", out.Steps[0].Level.Shape)
	assert.Equal(t, "in=4000 out=100", out.Steps[1].Level.Shape, "the shape is the markers', for the scoring scripts to group by")
	assert.Contains(t, out.Verdict, "level steps")
	assert.Contains(t, out.Notes[len(out.Notes)-1], "load levels (markers)")

	// The clock's steps on the same recording, read over the router's five
	// minutes: a window that holds two levels' requests.
	s5, l5, _ := lvSeries(rates, 300*time.Second, 300)
	q5, err := backtestQuestionOf(lvFit(t, r), btEntry(t, r, "t5", s5, l5, btConfig("H100")), BacktestRequest{}, time.Time{}, "")
	require.NoError(t, err)
	q5.source = q5.measuredSource()
	clock, _, _ := q5.layout()
	straddles := 0
	for _, st := range clock {
		if st.anchor < 0 {
			continue
		}
		end := s5[st.anchor].At
		for _, lv := range levels {
			if sh := overlapShare(st.windowStart, end, lv.Start, lv.End); sh > 0 && sh < 1 {
				straddles++
				break
			}
		}
	}
	assert.Positive(t, straddles, "the premise: clock steps straddle levels")
}

// A level shorter than the settle plus one cycle has no step, and the
// answer says which and why.
func TestBacktestLevelTooShortIsSkipped(t *testing.T) {
	r := &stubResolver{}
	s, l, levels := lvSeries([]float64{4, 9, 4}, 300*time.Second, 60)
	// Level 2 cut to 2 minutes and 10 seconds, against a settle of 2 minutes
	// and a 15 s cycle; level 3 starts where it ends.
	levels[1].End = levels[1].Start.Add(130 * time.Second)
	levels[2].Start = levels[1].End
	out := btRun(t, lvFit(t, r), btEntry(t, r, "t", s, l, btConfig("H100")), BacktestRequest{StepsBy: StepsByLevels, Levels: levels})
	require.Len(t, out.Steps, 2)
	assert.Equal(t, 1, out.Steps[0].Level.N)
	assert.Equal(t, 3, out.Steps[1].Level.N)
	require.Len(t, out.Levels.Skipped, 1)
	assert.Equal(t, 2, out.Levels.Skipped[0].N)
	assert.Contains(t, out.Levels.Skipped[0].Reason, "shorter than the settle (2m0s) plus one cycle (15s)")
	assert.Contains(t, out.Notes[len(out.Notes)-1], "1 of 3 levels have no step")
}

// Without markers the levels are the rate's changes, each found within a
// cycle or two of where it was made (the stub's rate steps at once).
func TestBacktestLevelsDetected(t *testing.T) {
	rates := []float64{4, 9, 4, 12, 2}
	s, _, levels := lvSeries(rates, 240*time.Second, 60)
	idx := make([]int, len(s))
	for i := range idx {
		idx[i] = i
	}
	got := detectLevels(s, idx)
	require.Len(t, got, len(levels), "one level per rate: %v", got)
	for k := 1; k < len(levels); k++ {
		assert.InDelta(t, 0, got[k].Start.Sub(levels[k].Start).Seconds(), 2*btCycle.Seconds(), "level %d", k+1)
	}
	assert.Equal(t, s[0].At, got[0].Start)
	assert.Equal(t, s[len(s)-1].At, got[len(got)-1].End)

	// Through the backtest: detected, one step per level.
	r := &stubResolver{}
	s2, l2, _ := lvSeries(rates, 240*time.Second, 60)
	out := btRun(t, lvFit(t, r), btEntry(t, r, "t", s2, l2, btConfig("H100")), BacktestRequest{StepsBy: StepsByLevels})
	assert.Equal(t, LevelsDetected, out.Levels.Source)
	assert.Equal(t, len(levels), out.Levels.Levels)
	assert.Empty(t, out.Steps[0].Level.Shape, "a detected level has no shape")

	// A flat rate is one level.
	flat, _, _ := lvSeries([]float64{5, 5, 5}, 240*time.Second, 60)
	assert.Len(t, detectLevels(flat, idx[:len(flat)]), 1)
}

// Off, the default, the answer is the clock's: stepsBy "clock" and absent
// are the same answer byte for byte, and neither names a level.
func TestBacktestLevelsOffIsUnchanged(t *testing.T) {
	r := &stubResolver{}
	s, l, _ := lvSeries([]float64{4, 9, 4, 9}, 300*time.Second, 300)
	fit := lvFit(t, r)
	a, err := json.Marshal(btRun(t, fit, btEntry(t, r, "t", s, l, btConfig("H100")), BacktestRequest{}))
	require.NoError(t, err)
	b, err := json.Marshal(btRun(t, fit, btEntry(t, r, "t", s, l, btConfig("H100")), BacktestRequest{StepsBy: StepsByClock}))
	require.NoError(t, err)
	assert.Equal(t, string(a), string(b))
	assert.NotContains(t, string(a), `"level`)
	assert.NotContains(t, string(a), `"stepsBy"`)
}

// The requests a level backtest refuses.
func TestBacktestLevelsRefused(t *testing.T) {
	r := &stubResolver{}
	s, l, levels := lvSeries([]float64{4, 9}, 300*time.Second, 60)
	fit := lvFit(t, r)
	test := btEntry(t, r, "t", s, l, btConfig("H100"))
	overlap := []BacktestLevel{levels[0], levels[1]}
	overlap[1].Start = overlap[0].End.Add(-time.Second)
	backwards := []BacktestLevel{{N: 1, Start: levels[0].End, End: levels[0].Start}}
	elsewhere := []BacktestLevel{{N: 1, Start: btT0.Add(48 * time.Hour), End: btT0.Add(49 * time.Hour)}}
	for _, c := range []struct {
		name string
		req  BacktestRequest
		want string
	}{
		{"levels without the mode", BacktestRequest{Levels: levels}, "give them with it"},
		{"an unknown mode", BacktestRequest{StepsBy: "hourly"}, `stepsBy "hourly"`},
		{"overlapping levels", BacktestRequest{StepsBy: StepsByLevels, Levels: overlap}, "overlap"},
		{"a level that ends first", BacktestRequest{StepsBy: StepsByLevels, Levels: backwards}, "before it starts"},
		{"levels of another run", BacktestRequest{StepsBy: StepsByLevels, Levels: elsewhere}, "no level overlaps the test"},
		{"with a split by load", BacktestRequest{StepsBy: StepsByLevels, FitBelow: "p50", TestAbove: "p75"}, "give one"},
	} {
		_, err := backtestQuestionOf(fit, test, c.req, time.Time{}, "")
		require.Error(t, err, c.name)
		assert.True(t, IsInputError(err), c.name)
		assert.Contains(t, err.Error(), c.want, c.name)
	}
}
