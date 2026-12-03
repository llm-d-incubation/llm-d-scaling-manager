package learnreplay

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// A window fed a recording's events writes, from any time, the recording
// CyclesOf writes keeping the cycles whose last Analyze is at or after it:
// byte for byte, head and renumbering included. Trimmed, it keeps the same
// cycles from the trim on, and holds fewer.
func TestCycleWindow_IsCyclesOfTheTrailingCycles(t *testing.T) {
	data := cyclesRecording(t)
	all, err := SeriesFrom(BytesSource(data), StateQuery{}, SeriesVariants{})
	require.NoError(t, err)
	require.Greater(t, len(all), 20, "the golden holds cycles to keep")

	var w CycleWindow
	s := learnrec.NewScanner(bytes.NewReader(data))
	for s.Scan() {
		w.Add(s.Event())
	}
	require.NoError(t, s.Err())
	require.Equal(t, len(all), w.Cycles(), "one window cycle per series cycle")
	first, ok := w.First()
	require.True(t, ok)
	assert.Equal(t, all[0].At, first)

	whole, err := w.Recording(time.Time{})
	require.NoError(t, err)
	assert.Equal(t, string(data), string(whole), "the whole window is the recording")

	for _, i := range []int{1, len(all) / 2, len(all) - 1} {
		from := all[i].At
		got, err := w.Recording(from)
		require.NoError(t, err)
		want := readAll(t, CyclesOf(BytesSource(data), func(at []time.Time) bool { return !at[len(at)-1].Before(from) }))
		assert.Equal(t, string(want), string(got), "from cycle %d", i)
		series, err := SeriesFrom(BytesSource(got), StateQuery{}, SeriesVariants{})
		require.NoError(t, err)
		require.NotEmpty(t, series)
		assert.Equal(t, from, series[0].At, "from cycle %d: the window starts at it", i)
		assert.Len(t, series, len(all)-i)
	}

	mid := all[len(all)/2].At
	before := w.Cycles()
	want, err := w.Recording(mid)
	require.NoError(t, err)
	w.Trim(mid)
	assert.Less(t, w.Cycles(), before, "a trim drops the cycles before it")
	got, err := w.Recording(time.Time{})
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got), "trimmed, the window holds the cycles from the trim on")

	none, err := w.Recording(all[len(all)-1].At.Add(time.Hour))
	require.NoError(t, err)
	assert.Nil(t, none, "no cycle after the last")
}
