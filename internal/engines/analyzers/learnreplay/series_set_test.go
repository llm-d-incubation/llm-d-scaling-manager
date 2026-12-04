package learnreplay

import (
	"cmp"
	"context"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The series a replay collects in its own pass (StatesRead, SeriesSet) are
// the ones each reader's own pass reads, for every pair of variants the set
// holds, on every golden recording and every model in it; the states are
// StatesFrom's, the early ones included. A name seen late is
// TestSeriesSetHoldsThePairsOfTheFirstCycle's.
func TestStatesReadCollectsEveryReadersSeries(t *testing.T) {
	dirs, err := os.ReadDir(goldenDir)
	require.NoError(t, err)
	want := SeriesWant{Latency: true, Mixture: true, Decode: true}
	also := func(cycle int) []int { return []int{cycle / 3, cycle / 2} }
	checked := 0
	for _, d := range dirs {
		path := filepath.Join(goldenDir, d.Name(), RecordingName)
		if _, err := os.Stat(path); err != nil {
			continue
		}
		rec := readGoldenRecording(t, d.Name())
		src := BytesSource(rec)
		for _, id := range analyzedModels(t, rec) {
			t.Run(d.Name()+"/"+id[1], func(t *testing.T) {
				q := StateQuery{Namespace: id[0], ModelID: id[1]}
				stOwn, earlyOwn, errOwn := StatesFrom(context.Background(), src, Options{}, q, also)
				st, early, set, err := StatesRead(context.Background(), src, Options{}, q, also, ReadOptions{Series: &want})
				if errOwn != nil {
					assert.EqualError(t, err, errOwn.Error())
					return
				}
				require.NoError(t, err)
				assert.Equal(t, stOwn, st, "the state")
				assert.Equal(t, earlyOwn, early, "the early states")
				require.NotNil(t, set)
				if set.over {
					_, ok := set.pair(SeriesVariants{})
					assert.False(t, ok, "a set past its bound holds a pair")
					return
				}
				for v := range set.pairs {
					samples, latency, ok, err := set.Series(v)
					require.True(t, ok)
					require.NoError(t, err)
					ownSamples, ownLatency, err := SeriesWithLatencyFrom(src, q, v)
					require.NoError(t, err)
					assert.Equal(t, ownSamples, samples, "%+v: the series", v)
					assert.Equal(t, ownLatency, latency, "%+v: the latency", v)
					mixture, ok, err := set.Mixture(v)
					require.True(t, ok)
					require.NoError(t, err)
					ownMixture, err := MixtureSeriesFrom(src, q, v)
					require.NoError(t, err)
					assert.Equal(t, ownMixture, mixture, "%+v: the rank mixture", v)
					decode, ok, err := set.Decode(v)
					require.True(t, ok)
					require.NoError(t, err)
					ownDecode, err := DecodeSeriesFrom(src, Options{}, q, v)
					require.NoError(t, err)
					assert.Equal(t, ownDecode, decode, "%+v: the decode series", v)
					checked++
				}
				_, ok := set.pair(SeriesVariants{Prefill: "no-such-variant", Decode: "no-such-variant"})
				assert.False(t, ok, "a pair of names the recording never gave")
			})
		}
	}
	t.Logf("%d pairs compared", checked)
	assert.Positive(t, checked, "pairs compared")
}

// analyzeCycle is one saturation Analyze input of a recording, and its event.
type analyzeCycle struct {
	in domain.AnalyzerInput
	ev learnrec.RawEvent
}

// analyzeCycles is every saturation Analyze input of the golden fixture.
func analyzeCycles(t *testing.T, fixture string) []analyzeCycle {
	t.Helper()
	read, err := learnrec.Read(readGoldenRecording(t, fixture))
	require.NoError(t, err)
	var cycles []analyzeCycle
	for _, ev := range read.Events {
		if ev.Kind != saturation.KindAnalyze {
			continue
		}
		var d saturation.AnalyzeEvent
		require.NoError(t, ev.DecodeData(&d))
		in, err := decodeInput(d.Input)
		require.NoError(t, err)
		cycles = append(cycles, analyzeCycle{in, ev})
	}
	require.NotEmpty(t, cycles)
	return cycles
}

// ownSeries is the readers' own series of v over cycles of ns/model.
func ownSeries(cycles []analyzeCycle, ns, model string, v SeriesVariants) *pairSeries {
	p := &pairSeries{}
	fills := whatif.FillTraces{}
	for _, c := range cycles {
		if c.in.Namespace != ns || c.in.ModelID != model {
			continue
		}
		// As seriesScan reads it: the sample and its rows' fill spreads.
		s := sampleOf(c.in, c.ev.Now, v)
		s.DecodeFillSpread = observeFillSpreads(fills, c.in, c.ev.Now, v)
		p.samples = append(p.samples, s)
		p.latency = append(p.latency, latencyOf(c.in, c.ev.Now, v))
		p.mixture = append(p.mixture, mixtureCycleOf(c.in, c.ev.Now, v))
	}
	return p
}

// The set holds the pairs of the names the model's first cycle gives, each
// the readers' own series of the same inputs, and no pair of a name first
// seen later, which a plan then reads in a pass of its own: on a P/D golden
// whose prefill and decode variants are called by other names for the
// first third and half of the recording (no golden has a variant that
// appears late).
func TestSeriesSetHoldsThePairsOfTheFirstCycle(t *testing.T) {
	cycles := analyzeCycles(t, "pd-restart")
	ns, model := cycles[0].in.Namespace, cycles[0].in.ModelID
	renamed := map[string]bool{}
	rename := func(in *domain.AnalyzerInput, role, suffix string) {
		vs := slices.Clone(in.VariantStates)
		names := map[string]bool{}
		for i := range vs {
			if (domain.CanonicalRole(vs[i].Role) == domain.RolePrefill) == (role == domain.RolePrefill) {
				names[vs[i].VariantName] = true
				renamed[role] = true
				vs[i].VariantName += suffix
			}
		}
		rows := slices.Clone(in.ReplicaMetrics)
		for i := range rows {
			if names[rows[i].VariantName] {
				rows[i].VariantName += suffix
			}
		}
		in.VariantStates, in.ReplicaMetrics = vs, rows
	}
	var prefill, decode string
	for i := range cycles {
		if i == len(cycles)-1 {
			for _, vs := range cycles[i].in.VariantStates {
				if domain.CanonicalRole(vs.Role) == domain.RolePrefill {
					prefill = vs.VariantName
				} else {
					decode = vs.VariantName
				}
			}
		}
		if i < len(cycles)/3 {
			rename(&cycles[i].in, domain.RolePrefill, "-before")
		}
		if i < len(cycles)/2 {
			rename(&cycles[i].in, domain.RoleDecode, "-before")
		}
	}
	require.True(t, renamed[domain.RolePrefill] && renamed[domain.RoleDecode], "the golden has a prefill and a decode variant")
	set := newSeriesSet(ns, model, SeriesWant{Latency: true, Mixture: true, Decode: true})
	for _, c := range cycles {
		set.observe(c.in, c.ev.Now)
	}
	require.False(t, set.over)
	for _, v := range []SeriesVariants{{Decode: decode + "-before"}, {Prefill: prefill + "-before", Decode: decode + "-before"}} {
		want := ownSeries(cycles, ns, model, v)
		samples, latency, ok, err := set.Series(v)
		require.True(t, ok, "%+v", v)
		require.NoError(t, err)
		assert.Equal(t, want.samples, samples, "%+v: the series", v)
		assert.Equal(t, want.latency, latency, "%+v: the latency", v)
		mixture, ok, _ := set.Mixture(v)
		require.True(t, ok)
		assert.Equal(t, want.mixture, mixture, "%+v: the rank mixture", v)
		decodes := make([]whatif.DecodeCycle, 0, len(cycles))
		// No scale target is filed in these cycles, so no k is known: the
		// rows read as they are.
		for _, c := range cycles {
			decodes = append(decodes, decodeCycleOf(c.in, c.ev.Now, v, nil))
		}
		got, ok, _ := set.Decode(v)
		require.True(t, ok)
		assert.Equal(t, decodes, got, "%+v: the decode series", v)
	}
	assert.Len(t, set.pairs, 2, "the pairs held: %v", slices.Collect(maps.Keys(set.pairs)))
	for _, v := range []SeriesVariants{{Decode: decode}, {Prefill: prefill, Decode: decode}, {Prefill: prefill, Decode: decode + "-before"}} {
		_, _, ok, _ := set.Series(v)
		assert.False(t, ok, "%+v: a pair of a name first seen late is held", v)
	}
}

// What the set keeps is its pairs' own series, no more, linear in the
// model's cycles: on ols-sweep's Analyze inputs read twenty times over, the
// set holds one pair per name the first cycle gives a side, each of every
// cycle, and allocates within a tenth of what those pairs' own series
// allocate, each reader's pass alone (bytes allocated, which bound what is
// held, and do not move with the collector's timing). Each pair costs what
// one series cost before; a plan of a P/D fleet of one variant a side holds
// two.
func TestSeriesSetHoldsItsPairsSeriesAlone(t *testing.T) {
	once := analyzeCycles(t, "ols-sweep")
	cycles := make([]analyzeCycle, 0, 20*len(once))
	for range 20 {
		cycles = append(cycles, once...)
	}
	ns, model := cycles[0].in.Namespace, cycles[0].in.ModelID
	allocated := func(fn func()) uint64 {
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		fn()
		runtime.ReadMemStats(&b)
		return b.TotalAlloc - a.TotalAlloc
	}
	want := SeriesWant{Latency: true, Mixture: true, Decode: true}
	var set *SeriesSet
	held := allocated(func() {
		set = newSeriesSet(ns, model, want)
		for _, c := range cycles {
			set.observe(c.in, c.ev.Now)
		}
	})
	require.False(t, set.over)
	// The pairs a plan may price: "" or a prefill name, by a decode name,
	// each as the first cycle gives them.
	prefill, decode := []string{""}, []string(nil)
	for _, vs := range cycles[0].in.VariantStates {
		side := &decode
		if domain.CanonicalRole(vs.Role) == domain.RolePrefill {
			side = &prefill
		}
		if !slices.Contains(*side, vs.VariantName) {
			*side = append(*side, vs.VariantName)
		}
	}
	pairs := make([]SeriesVariants, 0, len(prefill)*len(decode))
	for _, p := range prefill {
		for _, d := range decode {
			pairs = append(pairs, SeriesVariants{Prefill: p, Decode: d})
		}
	}
	own := allocated(func() {
		decoded := map[string]bool{}
		for _, v := range pairs {
			p := ownSeries(cycles, ns, model, v)
			runtime.KeepAlive(p)
			if !decoded[v.Decode] {
				decoded[v.Decode] = true
				d := make([]whatif.DecodeCycle, 0, len(cycles))
				for _, c := range cycles {
					d = append(d, decodeCycleOf(c.in, c.ev.Now, v, nil))
				}
				runtime.KeepAlive(d)
			}
		}
	})
	named := len(set.pairs)
	assert.ElementsMatch(t, pairs, slices.Collect(maps.Keys(set.pairs)), "the pairs held")
	for v, p := range set.pairs {
		assert.Len(t, p.samples, len(cycles), "%+v: a cycle not read", v)
	}
	t.Logf("%d pairs over %d cycles: the set allocates %d KiB, %d B a cycle; their own series %d KiB", named, len(cycles),
		held>>10, held/uint64(len(cycles)), own>>10)
	assert.LessOrEqual(t, held, own+own/10, "the set allocates more than its pairs' own series")
}

// analyzedModels is every namespace and model rec's saturation Analyze
// events name, sorted.
func analyzedModels(t *testing.T, rec []byte) [][2]string {
	t.Helper()
	read, err := learnrec.Read(rec)
	require.NoError(t, err)
	var out [][2]string
	for _, ev := range read.Events {
		if ev.Kind != saturation.KindAnalyze {
			continue
		}
		id, err := analyzedModel(ev.Data)
		require.NoError(t, err)
		if k := [2]string{id.Namespace, id.ModelID}; !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	slices.SortFunc(out, func(a, b [2]string) int { return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1])) })
	return out
}

// The analyzers do not write into the input they are given: after the
// replay applied each saturation Analyze, the input it decoded once
// (replayer.analyzedOf), which the state read at the cycle and the series
// read too, is the input decoded afresh, on every golden recording.
func TestReplayLeavesTheInputItDecoded(t *testing.T) {
	dirs, err := os.ReadDir(goldenDir)
	require.NoError(t, err)
	compared := 0
	for _, d := range dirs {
		if _, err := os.Stat(filepath.Join(goldenDir, d.Name(), RecordingName)); err != nil {
			continue
		}
		rec := readGoldenRecording(t, d.Name())
		opts := Options{Mode: Normal, discardRecording: true, sloOptional: true, Switches: withPlannerSwitches(nil)}
		opts.stop = func(r *replayer, ev learnrec.RawEvent) bool {
			if ev.Kind != saturation.KindAnalyze {
				return false
			}
			_, applied, err := r.analyzedOf(ev)
			require.NoError(t, err)
			var fresh saturation.AnalyzeEvent
			require.NoError(t, ev.DecodeData(&fresh))
			in, err := decodeInput(fresh.Input)
			require.NoError(t, err)
			assert.Equal(t, in, applied, "%s seq %d: the replay wrote into its input", d.Name(), ev.Seq)
			compared++
			return false
		}
		_, err := replayFrom(context.Background(), BytesSource(rec), opts)
		require.NoError(t, err, d.Name())
	}
	assert.Positive(t, compared)
}
