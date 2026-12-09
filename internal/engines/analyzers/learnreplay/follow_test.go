package learnreplay

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"slices"
	"testing"
	"time"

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

// foldCuts is a self-check's cuts: half and three quarters of the cycles.
func foldCuts(cycle int) []int {
	return []int{int(math.Round(0.5 * float64(cycle))), int(math.Round(0.75 * float64(cycle)))}
}

// A follower told to read the folds reads, in its first feed, the states a
// replay of that recording reads at them (StatesRead's also), and keeps
// them as later feeds grow the recording: the folds are those of the span
// first fed, not of the recording as it grew.
func TestFollowerReadsTheFoldsOfItsFirstFeed(t *testing.T) {
	compared := 0
	for _, fixture := range []string{"ols-sweep", "pd-restart", "throughput-sweep"} {
		t.Run(fixture, func(t *testing.T) {
			rec := readGoldenRecording(t, fixture)
			id := analyzedModels(t, rec)[0]
			q := StateQuery{Namespace: id[0], ModelID: id[1]}
			first := cutAt(rec, 0.6)
			_, want, _, err := StatesRead(context.Background(), BytesSource(first), Options{}, q, foldCuts, ReadOptions{})
			require.NoError(t, err)
			require.NotEmpty(t, want)
			f := NewFollower(Options{}, q, nil)
			f.Also(foldCuts)
			require.NoError(t, f.Feed(context.Background(), BytesSource(first), nil))
			got := f.Early()
			require.Len(t, got, len(want))
			for c, st := range want {
				assertSameState(t, st, got[c], "%s: the fold at cycle %d", fixture, c)
				compared++
			}
			require.NoError(t, f.Feed(context.Background(), BytesSource(rec), nil))
			assert.Equal(t, got, f.Early(), "a later feed keeps the folds of the first")
		})
	}
	assert.GreaterOrEqual(t, compared, 6, "folds compared")
}

// A set's span is the series of its cycles from an instant on, up to a
// cycle: each series cut at the same cycles.
func TestSeriesSetSpanCutsEverySeriesAlike(t *testing.T) {
	rec := readGoldenRecording(t, "ols-sweep")
	id := analyzedModels(t, rec)[0]
	q := StateQuery{Namespace: id[0], ModelID: id[1]}
	want := SeriesWant{Latency: true, Mixture: true, Decode: true}
	_, _, set, err := StatesRead(context.Background(), BytesSource(rec), Options{}, q, nil, ReadOptions{Series: &want})
	require.NoError(t, err)
	require.NotEmpty(t, set.pairs)
	for v, p := range set.pairs {
		n := len(p.samples)
		require.Greater(t, n, 8)
		from := p.samples[n/4].At
		got := set.Span(from, 3*n/4)
		g := got.pairs[v]
		require.Len(t, g.samples, 3*n/4-n/4)
		assert.Equal(t, p.samples[n/4:3*n/4], g.samples)
		assert.Equal(t, p.latency[n/4:3*n/4], g.latency)
		assert.Equal(t, p.mixture[n/4:3*n/4], g.mixture)
		assert.Len(t, p.samples, n, "the set is not changed")
		assert.Equal(t, p.samples, set.Span(time.Time{}, 0).pairs[v].samples, "no cut is every cycle")
	}
	for d, cycles := range set.decodes {
		n := len(cycles)
		got := set.Span(cycles[n/4].At, 3*n/4)
		assert.Equal(t, cycles[n/4:3*n/4], got.decodes[d])
	}
}
