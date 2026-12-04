package whatifapi

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"time"
)

// The ways a backtest cuts its test into steps (BacktestRequest.StepsBy).
const (
	// StepsByClock is a step of Step every Step on the clock: the default.
	StepsByClock = "clock"
	// StepsByLevels is one step per load level of a staircase recording
	// (backtest_levels.go): the levels given (BacktestRequest.Levels, the
	// load driver's LEVEL markers), else the rate changes detected in the
	// test's cycles.
	StepsByLevels = "levels"
)

// The sources of a backtest's levels (BacktestLevels.Source).
const (
	LevelsGiven    = "markers"
	LevelsDetected = "detected"
)

// The rate-change detector's terms (detectLevels): the window each side
// of a candidate change is averaged over, and the change, as a share of the
// larger side, that starts a new level. levelRateFloor keeps two near-idle
// windows from reading as a change.
const (
	levelProbe      = 2 * time.Minute
	levelChange     = 0.25
	levelRateFloor  = 0.05
	minLevelSamples = 2
)

// BacktestLevel is one load level of the test: when it ran, from Start to
// End, and, where the driver logged them, its number, the rate it sent and
// the prompt and output lengths it asked (its shape).
type BacktestLevel struct {
	N            int       `json:"n"`
	Start        time.Time `json:"start"`
	End          time.Time `json:"end"`
	Rate         float64   `json:"rate,omitempty"`
	PromptTokens int       `json:"promptTokens,omitempty"`
	OutputTokens int       `json:"outputTokens,omitempty"`
}

// shape is the level's prompt and output lengths in words ("in=4000
// out=200"), "" where neither is known.
func (l BacktestLevel) shape() string {
	if l.PromptTokens == 0 && l.OutputTokens == 0 {
		return ""
	}
	return fmt.Sprintf("in=%d out=%d", l.PromptTokens, l.OutputTokens)
}

// BacktestStepLevel is the level a step of a level backtest priced: the
// level, its shape, and how much of the step's measurement window, which
// ends at the step's last cycle, lies inside it (Share, 0 to 1). The
// step's inputs are read from the cycles from SettledFrom to its last
// cycle alone; a measurement window longer than that (the router's five
// minutes against a four-minute level) still reaches back past it, and
// Share says by how much.
type BacktestStepLevel struct {
	N           int       `json:"n"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	Shape       string    `json:"shape,omitempty"`
	Rate        float64   `json:"rate,omitempty"`
	SettledFrom time.Time `json:"settledFrom"`
	Share       float64   `json:"share"`
}

// BacktestLevels is how a level backtest cut its test: where the levels
// came from, how many fell in the test, and each one it skipped, with why.
type BacktestLevels struct {
	Source  string                 `json:"source"`
	Levels  int                    `json:"levels"`
	Skipped []BacktestSkippedLevel `json:"skipped"`
}

// BacktestSkippedLevel is a level that has no step: too short for the
// settle and one cycle, or holding no test cycle past its settle.
type BacktestSkippedLevel struct {
	N      int       `json:"n"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Reason string    `json:"reason"`
}

// levelsOf checks the request's stepsBy and levels and, for a level
// backtest, sets the levels of the test (q.levels, q.levelsReport): those
// given that overlap the test, in time order, else those detected. It
// runs once q.testIndices are sorted.
func (q *backtestQuestion) levelsOf(req BacktestRequest) error {
	switch req.StepsBy {
	case "", StepsByClock:
		if len(req.Levels) > 0 {
			return InputErrorf("levels are the steps of stepsBy %q: give them with it", StepsByLevels)
		}
		return nil
	case StepsByLevels:
	default:
		return InputErrorf("stepsBy %q, want %s or %s", req.StepsBy, StepsByClock, StepsByLevels)
	}
	levels := slices.Clone(req.Levels)
	source := LevelsGiven
	if len(levels) == 0 {
		levels, source = detectLevels(q.test.series, q.testIndices), LevelsDetected
	}
	sort.SliceStable(levels, func(a, b int) bool { return levels[a].Start.Before(levels[b].Start) })
	for i, l := range levels {
		if !l.End.After(l.Start) {
			return InputErrorf("level %d ends (%s) before it starts (%s)", l.N, l.End.UTC().Format(time.RFC3339), l.Start.UTC().Format(time.RFC3339))
		}
		if i > 0 && levels[i-1].End.After(l.Start) {
			return InputErrorf("levels %d and %d overlap: level %d ends at %s, after level %d starts at %s", levels[i-1].N, l.N,
				levels[i-1].N, levels[i-1].End.UTC().Format(time.RFC3339), l.N, l.Start.UTC().Format(time.RFC3339))
		}
	}
	first := q.test.series[q.testIndices[0]].At
	last := q.test.series[q.testIndices[len(q.testIndices)-1]].At
	in := levels[:0]
	for _, l := range levels {
		if l.End.After(first) && !l.Start.After(last) {
			in = append(in, l)
		}
	}
	if len(in) == 0 {
		return InputErrorf("no level overlaps the test (%s to %s): the levels are another run's, or the split left the test none",
			first.UTC().Format(time.RFC3339), last.UTC().Format(time.RFC3339))
	}
	if len(in) > maxBacktestSteps {
		return InputErrorf("%d levels: more than %d steps", len(in), maxBacktestSteps)
	}
	q.levels = in
	q.levelsReport = &BacktestLevels{Source: source, Levels: len(in), Skipped: []BacktestSkippedLevel{}}
	return nil
}

// levelLayout is layout for a level backtest: one step per level, its
// anchor the level's last test cycle, whose measurement window ends inside
// it, and its inputs the cycles from the level's start plus the settle to
// the anchor, within that window. A level shorter than the settle plus one
// cycle, or with no test cycle past its settle, has no step: it is
// recorded in q.levelsReport. The changes of replicas and the first cycle
// are layoutOf's.
func (q *backtestQuestion) levelLayout() ([]stepOf, []time.Time, time.Time) {
	_, changes, first := layoutOf(q.test, q.testIndices, q.step, q.measureWindow, q.source)
	test := q.test
	all := make([]int, len(test.series))
	for i := range all {
		all[i] = i
	}
	slices.SortStableFunc(all, func(a, b int) int { return test.series[a].At.Compare(test.series[b].At) })
	cycle := cycleOf(test.series, q.testIndices)
	q.levelsReport.Skipped = q.levelsReport.Skipped[:0]
	var steps []stepOf
	for _, l := range q.levels {
		settled := l.Start.Add(q.settle)
		skip := func(reason string) {
			q.levelsReport.Skipped = append(q.levelsReport.Skipped, BacktestSkippedLevel{N: l.N, Start: l.Start, End: l.End, Reason: reason})
		}
		if l.End.Sub(l.Start) < q.settle+cycle {
			skip(fmt.Sprintf("it ran %s, shorter than the settle (%s) plus one cycle (%s)", l.End.Sub(l.Start), q.settle, cycle))
			continue
		}
		st := stepOf{start: l.Start, anchor: -1}
		for _, i := range q.testIndices {
			if x := test.series[i].At; !x.Before(l.Start) && !x.After(l.End) {
				st.idx = append(st.idx, i)
				if x.After(settled) {
					st.anchor = i
				}
			}
		}
		if st.anchor < 0 {
			skip(fmt.Sprintf("no test cycle in it after its settle (%s from its start)", q.settle))
			continue
		}
		at := test.series[st.anchor].At
		st.windowSeconds = q.measureWindow
		if !(st.windowSeconds > 0) {
			st.windowSeconds = defaultMeasureWindow
			if st.anchor < len(test.latency) {
				st.windowSeconds = measureWindowOf(test.latency[st.anchor], q.source)
			}
		}
		st.windowStart = at.Add(-time.Duration(st.windowSeconds * float64(time.Second)))
		from := st.windowStart
		if from.Before(settled) {
			from = settled
		}
		for _, i := range all {
			if x := test.series[i].At; x.After(from) && !x.After(at) {
				st.window = append(st.window, i)
			}
		}
		st.dt = l.End.Sub(l.Start).Seconds()
		st.level = &BacktestStepLevel{N: l.N, Start: l.Start, End: l.End, Shape: l.shape(), Rate: l.Rate, SettledFrom: settled,
			Share: overlapShare(st.windowStart, at, l.Start, l.End)}
		steps = append(steps, st)
	}
	return steps, changes, first
}

// overlapShare is the share of [a0, a1] inside [b0, b1]: 0 for an empty
// first span.
func overlapShare(a0, a1, b0, b1 time.Time) float64 {
	span := a1.Sub(a0)
	if span <= 0 {
		return 0
	}
	lo, hi := a0, a1
	if b0.After(lo) {
		lo = b0
	}
	if b1.Before(hi) {
		hi = b1
	}
	if !hi.After(lo) {
		return 0
	}
	return float64(hi.Sub(lo)) / float64(span)
}

// cycleOf is the median interval between the cycles idx (in time order),
// a second where there is no interval.
func cycleOf(series []SeriesSample, idx []int) time.Duration {
	var gaps []time.Duration
	for j := 1; j < len(idx); j++ {
		if d := series[idx[j]].At.Sub(series[idx[j-1]].At); d > 0 {
			gaps = append(gaps, d)
		}
	}
	if len(gaps) == 0 {
		return time.Second
	}
	slices.Sort(gaps)
	return gaps[len(gaps)/2]
}

// detectLevels is the load levels of the cycles idx (in time order), where
// no marker gives them: a level starts where the mean arrival rate over
// levelProbe after a cycle differs from the mean over levelProbe before it
// by more than levelChange of the larger (each at least levelRateFloor),
// at the cycle where that difference peaks. It reads the rate alone: a
// change of prompt or output length at one rate is one level, which only
// the driver's markers split. The levels run from the first cycle to the
// last, each ending where the next starts, numbered from 1.
func detectLevels(series []SeriesSample, idx []int) []BacktestLevel {
	var ts []time.Time
	var rs []float64
	for _, i := range idx {
		if s := series[i]; s.RateKnown && !math.IsNaN(s.Rate) {
			ts, rs = append(ts, s.At), append(rs, s.Rate)
		}
	}
	if len(ts) == 0 {
		return nil
	}
	k := max(minLevelSamples, int(levelProbe/cycleOf(series, idx)))
	contrast := make([]float64, len(rs))
	for j := k; j+k <= len(rs); j++ {
		before, after := mean(rs[j-k:j]), mean(rs[j:j+k])
		if d := max(before, after, levelRateFloor); math.Abs(after-before) > levelChange*d {
			contrast[j] = math.Abs(after-before) / d
		}
	}
	starts := []time.Time{ts[0]}
	for j := 0; j < len(contrast); {
		if contrast[j] == 0 {
			j++
			continue
		}
		best := j
		for ; j < len(contrast) && contrast[j] > 0; j++ {
			if contrast[j] > contrast[best] {
				best = j
			}
		}
		starts = append(starts, ts[best])
	}
	out := make([]BacktestLevel, len(starts))
	for n, s := range starts {
		end := ts[len(ts)-1]
		if n+1 < len(starts) {
			end = starts[n+1]
		}
		out[n] = BacktestLevel{N: n + 1, Start: s, End: end}
	}
	return out
}

// mean is the mean of xs, which is not empty.
func mean(xs []float64) float64 {
	var s float64
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

// levelNote is the note a level backtest adds: how its steps were cut, and
// the levels it skipped.
func levelNote(r *BacktestLevels, settle time.Duration) string {
	n := fmt.Sprintf("Steps follow the test's load levels (%s): one step per level, priced from the cycles from %s after its start "+
		"to its last cycle, and measured at that cycle, over its histogram's rate window; each step's level.share is how much of "+
		"that window lies inside its level, and a window longer than the level's settled part reaches back past it.", r.Source, settle)
	if len(r.Skipped) > 0 {
		n += fmt.Sprintf(" %d of %d levels have no step (levels.skipped).", len(r.Skipped), r.Levels)
	}
	return n
}
