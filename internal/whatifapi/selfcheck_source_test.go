package whatifapi

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A source is named by its kind: a Prometheus window as a window, a
// recording, or a source that does not say, as a recording.
func TestSourceNoun(t *testing.T) {
	assert.Equal(t, "Prometheus window", SourceNoun(SourcePrometheus))
	assert.Equal(t, "recording", SourceNoun(SourceRecording))
	assert.Equal(t, "recording", SourceNoun(""))
	var none *SelfCheck
	assert.Equal(t, "recording", none.SourceNoun())
}

// The self-check names the source it checked as the user asked for it: a
// Prometheus window is never called a recording, in the line, why, what to
// trust, the verdicts that rest on it, or why it did not run.
func TestSelfCheck_WordsTheSourceByKind(t *testing.T) {
	bias := 0.5
	// broken is a TTFT figure that fails its bias rule: the line, why and
	// trust are all written.
	broken := func() *SelfCheckFigure {
		return &SelfCheckFigure{Statistic: statP90, Steps: 12, Within: 2, Bias: &bias, Judged: 12, Refused: map[string]int{},
			Levels: selfCheckLevelsOK, WithinBound: ptr(2.0 / 12)}
	}
	for name, c := range map[string]struct {
		kind, noun, other string
	}{
		"prometheus": {SourcePrometheus, "Prometheus window", "recording"},
		"recording":  {SourceRecording, "recording", "window"},
	} {
		t.Run(name, func(t *testing.T) {
			e, folds := scEntry(t, 1, 1)
			e.doc.Source.Kind = c.kind

			sc := &SelfCheck{TTFT: broken(), Folds: []SelfCheckFold{}, Checks: []SelfCheckRule{}}
			sc.judge(e, 30*time.Minute, SelfCheckInfo{PlannerVersion: "vtest"})
			require.Equal(t, SelfCheckInconsistent, sc.Status, "%s: %s", sc.Line, sc.Why)
			assert.Contains(t, sc.Line, "tested on the last 30 min of this "+c.noun+",")
			assert.Contains(t, sc.Why, "the planner and this "+c.noun+" disagree")
			assert.Contains(t, sc.Trust, "from this "+c.noun+".")
			for _, s := range []string{sc.Line, sc.Why, sc.Trust} {
				assert.NotContains(t, s, c.other)
			}
			assert.Equal(t, c.noun, sc.SourceNoun())
			assert.Equal(t, TrustNot+": the self-check found this "+c.noun+"'s TTFT figures inconsistent with it, and this verdict rests on them",
				sc.notTrusted([]string{"ttft"}))
			// A copy the answer prints with its stated inputs keeps the words.
			assert.Equal(t, c.noun, sc.RanWithout(&Stated{}).SourceNoun())

			none := judgeNone(e)
			assert.Contains(t, none.Why, "a longer "+c.noun+",")

			short := *e
			short.series, short.latency = e.series[:200], e.latency[:200]
			notRun := selfCheckEntry(context.Background(), &short, folds, SelfCheckInfo{})
			require.Equal(t, SelfCheckNotRun, notRun.Status)
			assert.Contains(t, notRun.Why, "the "+c.noun+" spans")
			assert.Contains(t, notRun.Line, "the "+c.noun+" spans")
			assert.Equal(t, c.noun, notRun.SourceNoun())

			blind := *e
			blind.latency = make([]LatencySample, len(e.latency))
			assert.Contains(t, selfCheckEntry(context.Background(), &blind, folds, SelfCheckInfo{}).Why,
				"the "+c.noun+" carries no measured latency")
		})
	}
}

// judgeNone is a self-check of e judged with no figure scored: not run,
// too few steps.
func judgeNone(e *inputsEntry) *SelfCheck {
	out := &SelfCheck{Folds: []SelfCheckFold{}, Checks: []SelfCheckRule{}}
	out.judge(e, time.Hour, SelfCheckInfo{PlannerVersion: "vtest"})
	return out
}
