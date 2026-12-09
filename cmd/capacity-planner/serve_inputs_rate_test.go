package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// rateSeries is n cycles a minute apart from t0, cycle i at rate(i), the
// router's where known(i).
func rateSeries(t0 time.Time, n int, rate func(int) float64, known func(int) bool) []whatifapi.SeriesSample {
	s := make([]whatifapi.SeriesSample, n)
	for i := range s {
		s[i] = whatifapi.SeriesSample{At: t0.Add(time.Duration(i) * time.Minute), Rate: rate(i), RateKnown: known(i)}
	}
	return s
}

// The observed rate is the source's measured request rate where it has
// one: the mean over the cycles up to the one read, as a day plan's
// bucket reads it, flagged where a cycle carried only the decode rows'
// rates; and a refusal in the source's own words where no cycle carried
// the router's rate.
func TestObservedRate(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	always := func(int) bool { return true }
	never := func(int) bool { return false }
	step := func(i int) float64 { return float64(i + 1) } // 1, 2, 3, ...

	t.Run("a Prometheus window with the router's rate is answered", func(t *testing.T) {
		s := rateSeries(t0, 4, step, always)
		r := observedRate(s, s[3].At, whatifapi.SourcePrometheus)
		require.Nil(t, r.Refused, "%+v", r.Refused)
		require.NotNil(t, r.Value)
		assert.InDelta(t, 2.5, *r.Value, 1e-12, "mean of 1, 2, 3, 4")
		assert.Equal(t, "r/s", r.Unit)
		assert.Empty(t, r.Flags)
	})
	t.Run("cycles after the one read are not counted", func(t *testing.T) {
		s := rateSeries(t0, 4, step, always)
		r := observedRate(s, s[1].At, whatifapi.SourcePrometheus)
		require.NotNil(t, r.Value)
		assert.InDelta(t, 1.5, *r.Value, 1e-12, "mean of 1, 2")
	})
	t.Run("a cycle with the decode rows' rate only is flagged", func(t *testing.T) {
		s := rateSeries(t0, 4, step, func(i int) bool { return i != 2 })
		r := observedRate(s, time.Time{}, whatifapi.SourcePrometheus)
		require.NotNil(t, r.Value)
		assert.InDelta(t, 2.5, *r.Value, 1e-12)
		assert.Equal(t, []string{whatifapi.FlagRateFromDecodeRows}, r.Flags)
	})
	t.Run("a recording with the router's rate is answered", func(t *testing.T) {
		s := rateSeries(t0, 2, step, always)
		r := observedRate(s, s[1].At, whatifapi.SourceRecording)
		require.NotNil(t, r.Value)
		assert.InDelta(t, 1.5, *r.Value, 1e-12)
	})
	for name, c := range map[string]struct {
		kind, words string
	}{
		"a recording without the router's rate is refused":         {whatifapi.SourceRecording, "the recording carries no router request rate"},
		"a Prometheus window without the router's rate is refused": {whatifapi.SourcePrometheus, "the Prometheus window carries no router request rate"},
	} {
		t.Run(name, func(t *testing.T) {
			s := rateSeries(t0, 3, step, never)
			r := observedRate(s, s[2].At, c.kind)
			require.NotNil(t, r.Refused)
			assert.Nil(t, r.Value)
			assert.Equal(t, reasonNotRecorded, r.Refused.Reason)
			assert.Contains(t, r.Refused.Detail, c.words)
			assert.Contains(t, r.Refused.Detail, "in any of its 3 cycles")
			assert.Contains(t, r.Refused.Detail, "defaults to the operating point")
			assert.NotContains(t, r.Refused.Detail, "replayed state")
		})
	}
	t.Run("no cycle read is refused in the window's words", func(t *testing.T) {
		r := observedRate(nil, t0, whatifapi.SourcePrometheus)
		require.NotNil(t, r.Refused)
		assert.Equal(t, reasonNotRecorded, r.Refused.Reason)
		assert.Contains(t, r.Refused.Detail, "the Prometheus window holds no cycle")
		assert.NotContains(t, r.Refused.Detail, "recording")
	})
}

// The CLI names its source by the flags: a Prometheus window with
// --prometheus, else a recording.
func TestAnswerFlagsSourceKind(t *testing.T) {
	var f answerFlags
	assert.Equal(t, whatifapi.SourceRecording, f.sourceKind())
	f.window.prometheus = "http://prometheus.test:9090"
	assert.Equal(t, whatifapi.SourcePrometheus, f.sourceKind())
}
