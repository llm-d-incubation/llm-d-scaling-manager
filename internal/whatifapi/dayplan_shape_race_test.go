package whatifapi

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// A day-plan bucket's model is priced by the sizer on a goroutine a fleet
// (sizer.prefetchColumn), every goroutine on the same copy of the model and
// so the same caches (mainMixture.prices, atTarget). Many fleets priced at
// once read and fill them together: under -race (make test runs this
// package so) an unguarded cache is a data race, and outside it a
// concurrent map write the runtime stops the process on. Each goroutine's
// answer is the one the same fleet gets priced alone.
func TestDayPlan_ABucketModelIsPricedFromManyGoroutinesAtOnce(t *testing.T) {
	const first = 2340
	_, e := shapeEntry(t, func(i int) bool { return i >= first }, 1.5, true)
	q, err := dayQuestionOf(e, DayPlanRequest{InputsID: e.id, ExperimentalModels: true,
		SLO: &SLORequest{TTFT: &Objective{Statistic: "p90", Target: f64(1)}}})
	require.NoError(t, err)
	buckets := bucketize(e.series, q.step)
	cycle := sampleStep(e.series, q.step).Seconds()
	req := make([]float64, len(buckets))
	for i, b := range buckets {
		if len(b.samples) > 0 {
			req[i] = rateOf(b.samples).Mean * cycle * float64(len(b.samples))
		}
	}
	hs, flag := q.modelShapeOf(buckets, req, len(buckets)-6)
	require.Empty(t, flag)
	floor, _, u := e.ttftModel.rq.m.Price(1e-6, hs.mixture.Computed, hs.mixture.Prompt, 0.9)
	require.Nil(t, u)

	type ask struct {
		n FleetCounts
		x float64
	}
	var asks []ask
	for _, x := range []float64{1.2, 1.5, 2, 3} {
		for p := 1; p <= 3; p++ {
			for d := 1; d <= 8; d++ {
				asks = append(asks, ask{n: FleetCounts{Prefill: p, Decode: d}, x: x})
			}
		}
	}
	type answer struct {
		rate    float64
		end, ok bool
		ttft    float64
		ttftOK  bool
	}
	priceOn := func(mm *mainMixture, a ask) answer {
		k := q.k
		k.Prefill, k.Decode = a.n.Prefill, a.n.Decode
		inner, err := e.pricer.Fleet(k)
		if err != nil {
			return answer{}
		}
		f, ok := mm.fleet(inner, k).(*mixtureFleet)
		if !ok {
			return answer{}
		}
		var out answer
		out.rate, out.end, out.ok = f.rateAtTarget(a.x * floor)
		out.ttft, out.ttftOK = f.price(0.5 * f.knee)
		return out
	}

	// Alone: each ask on a fresh bucket model of its own.
	want := make([]answer, len(asks))
	for i, a := range asks {
		want[i] = priceOn(q.models.atBucket(hs).ttft, a)
	}
	// Together: every ask at once, on one bucket model, as the sizer does.
	shared := q.models.atBucket(hs).ttft
	got := make([]answer, len(asks))
	var wg sync.WaitGroup
	for i, a := range asks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i] = priceOn(shared, a)
		}()
	}
	wg.Wait()
	priced := 0
	for i, a := range asks {
		require.Equal(t, want[i], got[i], "ask %+v", a)
		if got[i].ok {
			priced++
		}
	}
	require.Positive(t, priced, "some ask met its target")
	require.Positive(t, shared.prices.len(), "the shared model kept its prices")
}
