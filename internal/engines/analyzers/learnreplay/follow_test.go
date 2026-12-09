package learnreplay

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// followCuts are the points a growing recording is read at, as shares of its
// bytes: some fall mid-line (a line still being written), and the last is
// the whole recording.
var followCuts = []float64{0.2, 0.35, 0.351, 0.5, 0.72, 0.9, 1}

// cutAt is the first share of rec's bytes.
func cutAt(rec []byte, share float64) []byte {
	return rec[:int(share*float64(len(rec)))]
}

// A follower fed a recording as it grows gives, at each point, the state and
// the series a replay of the recording as it stood then gives from its
// first line (StatesRead at its last cycle): on golden recordings of a
// single fleet, a P/D fleet with a restart, and a TTFT staircase.
func TestFollowerEqualsAFullReplayAtEachCut(t *testing.T) {
	want := SeriesWant{Latency: true, Mixture: true, Decode: true}
	compared := 0
	for _, fixture := range []string{"ols-sweep", "pd-restart", "ttft-staircase-b-on", "throughput-sweep"} {
		t.Run(fixture, func(t *testing.T) {
			rec := readGoldenRecording(t, fixture)
			id := analyzedModels(t, rec)[0]
			q := StateQuery{Namespace: id[0], ModelID: id[1]}
			f := NewFollower(Options{}, q, &want)
			for _, share := range followCuts {
				prefix := cutAt(rec, share)
				full, _, set, err := StatesRead(context.Background(), BytesSource(prefix), Options{}, q, nil, ReadOptions{Series: &want})
				if err != nil {
					// Too early for a cycle of the model: the follower reads
					// it, and has no state yet.
					require.NoError(t, f.Feed(context.Background(), BytesSource(prefix), nil), "share %.3f", share)
					st, _ := f.State()
					assert.Nil(t, st, "share %.3f: a state before any cycle (%v)", share, err)
					continue
				}
				require.NoError(t, f.Feed(context.Background(), BytesSource(prefix), nil), "share %.3f", share)
				st, got := f.State()
				require.NotNil(t, st, "share %.3f", share)
				assertSameState(t, full, st, "share %.3f: the state at cycle %d", share, full.Cycle)
				assertSameState(t, set, got, "share %.3f: the series", share)
				t.Logf("share %.3f: cycle %d of %d, %d lines read", share, st.Cycle, st.Cycles, f.Lines())
				compared++
			}
		})
	}
	assert.GreaterOrEqual(t, compared, 20, "cuts compared")
}

// A recording that does not begin with the lines a follower read is not
// followed: a line changed, the recording cut shorter, or another model.
func TestFollowerRefusesARecordingThatDidNotGrow(t *testing.T) {
	rec := readGoldenRecording(t, "ols-sweep")
	id := analyzedModels(t, rec)[0]
	q := StateQuery{Namespace: id[0], ModelID: id[1]}
	fed := func() *Follower {
		f := NewFollower(Options{}, q, nil)
		require.NoError(t, f.Feed(context.Background(), BytesSource(cutAt(rec, 0.5)), nil))
		return f
	}
	t.Run("a line changed", func(t *testing.T) {
		changed := bytes.Replace(cutAt(rec, 0.9), []byte(`"Seq":3,`), []byte(`"Seq":3 ,`), 1)
		require.NotEqual(t, cutAt(rec, 0.9), changed)
		assert.ErrorIs(t, fed().Feed(context.Background(), BytesSource(changed), nil), ErrNotExtended)
	})
	t.Run("cut shorter", func(t *testing.T) {
		assert.ErrorIs(t, fed().Feed(context.Background(), BytesSource(cutAt(rec, 0.3)), nil), ErrNotExtended)
	})
	t.Run("spent after a refusal", func(t *testing.T) {
		f := fed()
		require.Error(t, f.Feed(context.Background(), BytesSource(cutAt(rec, 0.3)), nil))
		assert.Error(t, f.Feed(context.Background(), BytesSource(rec), nil), "a follower that failed is not fed again")
	})
}

// withCaveat is rec with its start line naming caveat alone, as a capture
// names what it could not see over its window.
func withCaveat(t *testing.T, rec []byte, caveat string) []byte {
	t.Helper()
	first, rest, ok := bytes.Cut(rec, []byte("\n"))
	require.True(t, ok)
	var line map[string]any
	require.NoError(t, json.Unmarshal(first, &line))
	line["Data"].(map[string]any)["Caveats"] = []string{caveat}
	b, err := json.Marshal(line)
	require.NoError(t, err)
	return slices.Concat(b, []byte("\n"), rest)
}

// A capture names its window in the start line's caveats, so a window that
// grew starts with another line that every analyzer reads the same: the
// follower follows it, and answers what a replay of the grown window does.
func TestFollowerFollowsAStartWhoseCaveatsGrew(t *testing.T) {
	rec := readGoldenRecording(t, "ols-sweep")
	id := analyzedModels(t, rec)[0]
	q := StateQuery{Namespace: id[0], ModelID: id[1]}
	f := NewFollower(Options{}, q, nil)
	require.NoError(t, f.Feed(context.Background(), BytesSource(withCaveat(t, cutAt(rec, 0.5), "at 100 of 100 steps")), nil))
	grown := withCaveat(t, rec, "at 200 of 200 steps")
	require.NoError(t, f.Feed(context.Background(), BytesSource(grown), nil))
	full, err := StateFrom(context.Background(), BytesSource(grown), Options{}, q)
	require.NoError(t, err)
	st, _ := f.State()
	assertSameState(t, full, st)
}
