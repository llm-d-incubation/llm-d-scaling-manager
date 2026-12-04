package whatifapi

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// PricesDecodeArrivals is the stub's ArrivalPricer: what its flags say.
func (r *stubResolver) PricesDecodeArrivals() (modulation, spike bool) {
	return r.arrivalModulation, r.arrivalSpike
}

// A backtest step states its own arrivals to the fleets it prices
// (Knobs.DecodeArrivals) only where the pricer prices them (ArrivalPricer)
// and no Ca^2 is stated, and only the parts that can price: a rate that
// moves between 1 and 6 r/s every minute reads a modulation far over the
// null, a steady one none, and a step whose arrivals price nothing shares
// its fleets as before. The step reports the reading where the pricer
// prices either part.
func TestBacktestStep_ReadsItsOwnArrivals(t *testing.T) {
	var mu sync.Mutex
	var knobs []Knobs
	run := func(t *testing.T, modulation, spike bool, moving bool, req BacktestRequest) *BacktestResponse {
		t.Helper()
		r := &stubResolver{arrivalModulation: modulation, arrivalSpike: spike}
		r.onFleet = func(k Knobs) { mu.Lock(); knobs = append(knobs, k); mu.Unlock() }
		fitS, fitL := btEarlier(btSeries(240, 0, 1))
		fit := btEntry(t, r, "fit", fitS, fitL, btConfig("H100"))
		s, l := btSeries(240, 0, 1)
		for i := range s {
			s[i].Rate = 3
			if moving {
				s[i].Rate = 1
				if (i/4)%2 == 1 {
					s[i].Rate = 6
				}
			}
			s[i].DecodeFillSpread = []float64{2, 2}
		}
		knobs = nil
		return btRun(t, fit, btEntry(t, r, "test", s, l, btConfig("H100")), req)
	}
	priced := func() int {
		n := 0
		for _, k := range knobs {
			if k.DecodeArrivals != nil {
				n++
			}
		}
		return n
	}

	out := run(t, false, false, true, BacktestRequest{})
	require.NotEmpty(t, knobs)
	assert.Zero(t, priced(), "neither part priced: no step states its arrivals")
	for _, s := range out.Steps {
		assert.Nil(t, s.DecodeArrivals)
	}

	out = run(t, true, false, true, BacktestRequest{})
	require.Positive(t, priced(), "the moving rate's modulation is stated")
	for _, k := range knobs {
		if a := k.DecodeArrivals; a != nil {
			assert.True(t, a.Modulation.Priced())
			assert.Zero(t, a.SpreadRows, "the spike is not priced: its part is left out")
		}
	}
	reported := 0
	for _, s := range out.Steps {
		if s.DecodeArrivals != nil && s.DecodeArrivals.Index != nil {
			reported++
			assert.Greater(t, *s.DecodeArrivals.Index, whatif.ArrivalNullIndex(20))
		}
	}
	assert.Positive(t, reported)

	run(t, true, false, false, BacktestRequest{})
	assert.Zero(t, priced(), "a steady rate reads no modulation: nothing stated")

	// The spreads, 2 a row and 40 rows a step, clear the null at no loop
	// gain: the spike's part is stated with the spike switch.
	run(t, false, true, false, BacktestRequest{})
	require.Positive(t, priced())
	for _, k := range knobs {
		if a := k.DecodeArrivals; a != nil {
			assert.Equal(t, 2.0, a.Spread)
			assert.Zero(t, a.Modulation.Readings)
		}
	}

	run(t, true, true, true, BacktestRequest{ArrivalCV2: ptr(2.0)})
	assert.Zero(t, priced(), "a stated Ca^2 is every step's")
}
