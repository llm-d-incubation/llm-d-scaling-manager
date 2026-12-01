package whatif

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// codecCycle is a cycle holding every field the codec keeps.
func codecCycle(at time.Time) FitCycle {
	inf := math.Inf(1)
	return FitCycle{At: at, Rate: 3.3, RateKnown: true, EngineRate: 3.3, Latency: true,
		Router: &domain.RouterLatency{WindowSeconds: 300, TTFTBuckets: []domain.LatencyBucket{{UpperBound: 0.1, Rate: 1}, {UpperBound: 0.5, Rate: 3.3}, {UpperBound: inf, Rate: 3.3}},
			TTFTSumRate: 0.5, TTFTCountRate: 3.3, TPOTBuckets: []domain.LatencyBucket{{UpperBound: 0.02, Rate: 1}, {UpperBound: 0.05, Rate: 3.3}, {UpperBound: inf, Rate: 3.3}},
			TPOTSumRate: 0.1, TPOTCountRate: 3.3, FlowControlWaitBuckets: []domain.LatencyBucket{{UpperBound: 1, Rate: 1}}},
		Mixture: MixtureCycle{At: at, Ranks: []MixtureRankReading{{Key: "p-0", MixtureRank: MixtureRank{Rate: 1.1, PrefillTime: 0.02,
			QueueTime: -1, TTFT: 0.03, Computed: 900, Prompt: 1500, Frontend: 0.001, Render: 0.002, RenderRate: 0.5}}},
			Computed: map[float64]float64{512: 1, inf: 3.3}, Prompt: map[float64]float64{1024: 2, inf: 3.3},
			Queue: map[float64]float64{0.1: 3, inf: 3.3}, PrefillTTFTHist: map[float64]float64{0.1: 1, inf: 2},
			RouterProcessingHist: map[float64]float64{0.01: 3, inf: 3.3}, RouterProcessingMean: 0.004, PrefillTTFT: 0.03,
			DecodeTTFT: 0.01, RouterRenderMean: 0.002, EvenWithinRows: 1, Aggregated: true},
		Decode: DecodeCycle{At: at, Output: map[float64]float64{256: 2, inf: 3.1}, Groups: []DecodeGroup{{Rate: 1.5, TokenTime: 0.03,
			Accepted: 1.2, AcceptedKnown: true}, {Rate: 1.6, TokenTime: 0.031}}, MeanRunning: 12, MostRunning: 15, RanksReported: 2,
			EngineTPOT: []domain.LatencyBucket{{UpperBound: 0.05, Rate: 3}}}}
}

// A cycle and a step read back as kept: each reading whole, each time
// to the nanosecond in UTC, nil and empty apart; and once kept, they read
// back unchanged. Evidence cut short, or not of this format, does not read.
func TestFitWindowEvidence_ReadsBackAsKept(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 1, 7, time.UTC)
	cycles := make([]FitCycle, 0, 25)
	for i := range 25 {
		cycles = append(cycles, KeptFitCycle(codecCycle(t0.Add(time.Duration(i)*15*time.Second))))
	}
	c := cycles[0]
	assert.Equal(t, 3.3, c.Rate, "a reading is kept whole")
	assert.Nil(t, c.Router.FlowControlWaitBuckets, "what the fits do not read is not kept")
	assert.Equal(t, t0, c.At)
	assert.Nil(t, c.Mixture.DecodeTTFTHist, "nil stays nil")
	assert.Equal(t, -1.0, c.Mixture.Ranks[0].QueueTime)
	assert.True(t, reflect.DeepEqual(c, KeptFitCycle(c)), "a kept cycle keeps")

	steps := FitStepsOf(cycles, 5*time.Minute)
	require.Len(t, steps, 2)
	for i := range steps {
		steps[i] = KeptFitStep(steps[i])
		assert.True(t, reflect.DeepEqual(steps[i], KeptFitStep(steps[i])), "a kept step keeps")
	}
	assert.Equal(t, MixtureStepFitted, steps[0].MixtureSkip)
	assert.True(t, steps[0].Mixture.Aggregated, "the step's pods are aggregated, as its cycles'")
	assert.True(t, steps[0].Mixture.ArrivalKnown, "the step's arrival rate is kept")
	assert.True(t, steps[0].TPOTOK)

	ev, err := EncodeFitWindow(steps, cycles[20:])
	require.NoError(t, err)
	gotSteps, gotCycles, err := DecodeFitWindow(ev)
	require.NoError(t, err)
	assert.True(t, reflect.DeepEqual(steps, gotSteps))
	assert.True(t, reflect.DeepEqual(cycles[20:], gotCycles))

	raw := encodeFitWindow(steps, cycles)
	for _, cut := range []int{len(fitWindowMagic), len(raw) / 2, len(raw) - 1} {
		_, _, err := decodeFitWindow(raw[:cut])
		assert.Error(t, err, "cut at %d of %d", cut, len(raw))
	}
	_, _, err = decodeFitWindow(append([]byte("v2w0"), raw[4:]...))
	assert.Error(t, err)
	_, _, err = DecodeFitWindow("not evidence")
	assert.Error(t, err)
}

// A compact cycle, as the slo analyzer's window keeps it (its histograms as
// buckets, MixtureCycle.Compact, and its request-processing histogram as
// the router's buckets alone), reads back as kept, and is cut into the
// steps of the cycle it was compacted from.
func TestFitWindowEvidence_KeepsACompactCycle(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 1, 7, time.UTC)
	full, compact := make([]FitCycle, 0, 25), make([]FitCycle, 0, 25)
	for i := range 25 {
		c := KeptFitCycle(codecCycle(t0.Add(time.Duration(i) * 15 * time.Second)))
		full = append(full, c)
		router := *c.Router
		router.ProcessingBuckets = []domain.LatencyBucket{{UpperBound: 0.01, Rate: 3}, {UpperBound: math.Inf(1), Rate: 3.3}}
		k := c
		k.Router = &router
		k.Mixture.RouterProcessingHist = nil
		k.Mixture = k.Mixture.Compact()
		compact = append(compact, k)
	}
	c := compact[0]
	require.Nil(t, c.Mixture.Computed)
	require.NotNil(t, c.Mixture.ComputedBuckets)
	assert.True(t, reflect.DeepEqual(c, KeptFitCycle(c)), "a compact cycle keeps its buckets")

	fs, cs := FitStepsOf(full, 5*time.Minute), FitStepsOf(compact, 5*time.Minute)
	require.Len(t, cs, len(fs))
	for i := range fs {
		assert.Equal(t, fs[i].Computed, cs[i].Computed, "step %d", i)
		assert.Equal(t, fs[i].Prompt, cs[i].Prompt, "step %d", i)
		assert.Equal(t, fs[i].Mixture, cs[i].Mixture, "step %d", i)
	}
}
