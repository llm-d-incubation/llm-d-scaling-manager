package whatif

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// poissonRates is n one-minute rates of a Poisson stream at lam requests a
// second, read every step seconds over a counter scraped every scrape
// seconds, as Prometheus' rate(...[1m]) reads them: the counter's slope
// between the first and the last sample inside the window. lamAt, when
// set, is the rate at each second in place of lam.
func poissonRates(rng *rand.Rand, lam float64, lamAt func(sec int) float64, n, step, scrape int) []float64 {
	span := (n-1)*step + 60 + scrape
	counter := make([]float64, span+1)
	for s := 1; s <= span; s++ {
		l := lam
		if lamAt != nil {
			l = lamAt(s)
		}
		counter[s] = counter[s-1] + float64(poisson(rng, l))
	}
	out := make([]float64, n)
	for i := range n {
		t := 60 + scrape + i*step
		last := t / scrape * scrape
		first := ((t-60)/scrape + 1) * scrape
		out[i] = (counter[last] - counter[first]) / float64(last-first)
	}
	return out
}

// poisson is a Poisson draw of mean m (Knuth's, for the small means here).
func poisson(rng *rand.Rand, m float64) int {
	l, k, p := math.Exp(-m), 0, 1.0
	for {
		p *= rng.Float64()
		if p <= l {
			return k
		}
		k++
	}
}

// A steady Poisson stream's one-minute rates read an I60 of about 1 and are
// priced on fewer than 2% of windows, at every reading count the null
// bands by: the negative control of the measured Ca^2 (#295). A stream
// that moves between two levels inside the window reads its modulation,
// sigma_mod^2 / rbar, within its counting noise.
func TestArrivalModulation_SteadyPoissonPricesNothing(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for _, n := range []int{10, 20, 40} {
		for _, lam := range []float64{0.5, 4} {
			priced, sum := 0, 0.0
			const windows = 600
			for range windows {
				m, ok := ArrivalModulationOf(poissonRates(rng, lam, nil, n, 15, 10), 15)
				require.True(t, ok)
				sum += m.Index
				if m.Priced() {
					priced++
				}
			}
			assert.InDelta(t, 1.2, sum/windows, 0.15, "n %d, %g r/s: the mean I60 (10 s scrapes read ~1.2: the rate spans 50 s)", n, lam)
			assert.Less(t, float64(priced)/windows, 0.02, "n %d, %g r/s", n, lam)
		}
	}

	// 2 and 6 r/s, a minute and a half each: variance 4 about a mean of 4.
	m, ok := ArrivalModulationOf(poissonRates(rng, 0, func(s int) float64 {
		if (s/90)%2 == 0 {
			return 2
		}
		return 6
	}, 40, 15, 10), 15)
	require.True(t, ok)
	assert.True(t, m.Priced(), "%+v", m)
	// The one-minute window turns the square wave into a trapezoid: 30 s
	// at each level and 60 s ramps, variance (30*4 + 60*4/3)/90 = 2.22.
	assert.InDelta(t, 2.22/4, m.PerSecond, 0.25, "sigma_mod^2/rbar per second")
}

// A window reads no modulation with too few readings, a rate that is no
// figure, or no traffic; a window of one rate reads an index of 0 and none.
func TestArrivalModulation_ReadsOnlyAWindowItCan(t *testing.T) {
	flat := make([]float64, 20)
	for i := range flat {
		flat[i] = 3
	}
	m, ok := ArrivalModulationOf(flat, 15)
	require.True(t, ok)
	assert.Zero(t, m.Index)
	assert.False(t, m.Priced())
	_, ok = ArrivalModulationOf(flat[:MinArrivalReadings-1], 15)
	assert.False(t, ok)
	_, ok = ArrivalModulationOf(make([]float64, 20), 15)
	assert.False(t, ok, "no traffic")
	bad := append([]float64{math.NaN()}, flat[1:]...)
	_, ok = ArrivalModulationOf(bad, 15)
	assert.False(t, ok)
	_, ok = ArrivalModulationOf(flat, 0)
	assert.False(t, ok)
	assert.True(t, math.IsInf(ArrivalNullIndex(MinArrivalReadings-1), 1))
	assert.Greater(t, ArrivalNullIndex(10), ArrivalNullIndex(20))
	assert.Greater(t, ArrivalNullIndex(20), ArrivalNullIndex(40))
}

// The counting share is the planner's one-minute one (whatifapi's
// CountingShare reads it at 60 s): 1 for readings a window apart, and
// about 0.86 for 20 readings 15 s apart.
func TestCountingShareOver(t *testing.T) {
	assert.Equal(t, 1.0, CountingShareOver(20, 60, 60))
	assert.InDelta(t, 0.86, CountingShareOver(20, 15, 60), 0.01)
	assert.Equal(t, 1.0, CountingShareOver(1, 15, 60))
	assert.Equal(t, 1.0, CountingShareOver(20, 15, 0))
}

func scrapesOf(t0 time.Time, run ...int) []FillScrape {
	out := make([]FillScrape, len(run))
	for i, r := range run {
		out[i] = FillScrape{At: t0.Add(time.Duration(i) * 15 * time.Second), Fill: 0.01 * float64(r), Running: r}
	}
	return out
}

// The spread is the running count's variance over its mean, each sequence
// holding one fill: 10, 20, 10, 20 reads 25/15. Scrapes that span more than
// a minute, read too low a fill, or are not four, read none.
func TestFillSpreadIndex(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	d, ok := FillSpreadIndex(scrapesOf(t0, 10, 20, 10, 20))
	require.True(t, ok)
	assert.InDelta(t, 25.0/15, d, 1e-12)
	d, ok = FillSpreadIndex(scrapesOf(t0, 10, 10, 10, 10))
	require.True(t, ok)
	assert.InDelta(t, 0, d, 1e-12)
	_, ok = FillSpreadIndex(scrapesOf(t0, 10, 20, 10))
	assert.False(t, ok)
	_, ok = FillSpreadIndex(scrapesOf(t0, 1, 2, 1, 2))
	assert.False(t, ok, "a mean fill under MinSpreadFill")
	wide := scrapesOf(t0, 10, 20, 10, 20)
	wide[3].At = t0.Add(61 * time.Second)
	_, ok = FillSpreadIndex(wide)
	assert.False(t, ok)

	f := FillTraces{}
	key := [2]string{"d", "p"}
	var got []float64
	for i, r := range []int{10, 20, 10, 20, 10} {
		if d, ok := f.Observe(key, FillScrape{At: t0.Add(time.Duration(i) * 15 * time.Second), Fill: 0.01 * float64(r), Running: r}); ok {
			got = append(got, d)
		}
	}
	assert.Len(t, got, 2, "a spread from the fourth scrape on")
	f.ForgetBefore(t0.Add(2 * time.Minute))
	assert.Empty(t, f)

	_, ok = FillScrapeOf(domain.ReplicaMetrics{KvUsageInstant: 0.1, KvUsageInstantKnown: true}, t0)
	assert.False(t, ok, "no running count read")
	s, ok := FillScrapeOf(domain.ReplicaMetrics{KvUsageInstant: 0.1, KvUsageInstantKnown: true, RunningRequests: 3, RunningRequestsKnown: true}, t0)
	require.True(t, ok)
	assert.Equal(t, FillScrape{At: t0, Fill: 0.1, Running: 3}, s)
}

// Poisson arrivals into a decode with a residence well under the scrape
// spacing hold a Poisson count at each scrape, independent: the step's
// median spread over 20 rows clears SpreadNullIndex on fewer than 2% of
// steps (the negative control of the spike term, #521, at a loop gain of 0;
// the design simulation holds it at gains to 0.95).
func TestFillSpread_SteadyPoissonPricesNothing(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	t0 := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	for _, nbar := range []float64{5, 30} {
		over := 0
		const steps = 400
		for range steps {
			f := FillTraces{}
			var rows []float64
			for i := range 23 {
				r := poisson(rng, nbar)
				fill := 0.2 * float64(r) / nbar
				if d, ok := f.Observe([2]string{"d", "p"}, FillScrape{At: t0.Add(time.Duration(i) * 15 * time.Second), Fill: fill, Running: r}); ok {
					rows = append(rows, d)
				}
			}
			med, n := SpreadOf(rows)
			require.Equal(t, 20, n)
			if med >= SpreadNullIndex {
				over++
			}
		}
		assert.Less(t, float64(over)/steps, 0.02, "nbar %g", nbar)
	}
}

// arrivalsDecode is burstDecode at Poisson, one replica.
func arrivalsDecode() Decode {
	d := burstDecode(0)
	d.Replicas = 1
	return d
}

// PricedArrivals resolves a reading at its rate on the decode with no
// burst: the modulation into Ca^2 = 1 + R sigma_mod^2/rbar at the residence
// that rate holds, and the spread, times (1 - g), into the spike's
// sequences. With both switches off, or a reading under its nulls, the
// decode is the same to the last bit; at a rate past the knee neither part
// is priced.
func TestPricedArrivals(t *testing.T) {
	d := arrivalsDecode()
	rate := 0.5 * d.kneeRate()
	k0 := FillAtRate(d, rate).(Answer).Value
	res := d.residence(d.itlAt(k0))
	g := d.gainAt(rate)
	require.Greater(t, g, 0.0)
	require.Less(t, g, 1.0)

	mod := ArrivalModulation{PerSecond: 0.5, Index: 10, Readings: 20}
	r := ArrivalReading{Rate: rate, Modulation: mod, Spread: 3 / (1 - g), SpreadRows: 20}

	same, p := d.PricedArrivals(r, false, false)
	assert.Equal(t, d, same)
	assert.Zero(t, p)

	m, p := d.PricedArrivals(r, true, false)
	assert.InDelta(t, 1+0.5*res, p.CV2, 1e-12)
	assert.Equal(t, p.CV2, m.ArrivalCV2)
	assert.Zero(t, m.BurstSequences)
	assert.InDelta(t, res, p.Residence, 1e-12)

	s, p := d.PricedArrivals(r, false, true)
	assert.Zero(t, s.ArrivalCV2)
	assert.InDelta(t, 3, p.Spread, 1e-9)
	assert.InDelta(t, 3*4.0/3-1, p.Sequences, 1e-9)
	assert.Equal(t, p.Sequences, s.BurstSequences)
	assert.InDelta(t, 3*s.KVPerRequest/s.CapacityTokens, s.burstFill(), 1e-12)

	both, _ := d.PricedArrivals(r, true, true)
	assert.Greater(t, both.burstFill(), s.burstFill())
	mean := func(d Decode) float64 { return SLOAtReplicas(d, ReplicasQuery{Rate: rate}).MeanTPOT.(Answer).Value }
	assert.Greater(t, mean(both), mean(d))

	// Under the nulls: nothing.
	quiet := r
	quiet.Modulation.Index = 1
	quiet.Spread = 1 / (1 - g)
	q, p := d.PricedArrivals(quiet, true, true)
	assert.Equal(t, d, q)
	assert.Zero(t, p.CV2)
	assert.Zero(t, p.Sequences)
	few := r
	few.SpreadRows = MinSpreadRows - 1
	_, p = d.PricedArrivals(few, false, true)
	assert.Zero(t, p.Sequences)

	// Past the knee: nothing.
	past := r
	past.Rate = 1.1 * d.kneeRate()
	q, p = d.PricedArrivals(past, true, true)
	assert.Equal(t, d, q)
	assert.Zero(t, p)
}

// A spike's sequences are a replica's own: the burst's fill adds them to
// Ca^2's share as they are, and with none the fill is Ca^2's to the last
// bit, as before.
func TestBurstFill_AddsTheSpikesSequences(t *testing.T) {
	d := burstDecode(4)
	before := d.burstFill()
	assert.Equal(t, (4.0-1)/float64(d.Replicas)*d.KVPerRequest/d.CapacityTokens, before)
	d.BurstSequences = 2
	assert.InDelta(t, before+2*d.KVPerRequest/d.CapacityTokens, d.burstFill(), 1e-15)
	p := burstDecode(0)
	p.BurstSequences = 2
	assert.InDelta(t, 2*p.KVPerRequest/p.CapacityTokens, p.burstFill(), 1e-15)
}

// A window keeps Span of cycles and reads their rate, modulation and
// spread; a cycle whose rate was not read leaves the modulation unread.
func TestArrivalWindow(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	w := ArrivalWindow{Span: ArrivalWindowSpan}
	var kept float64
	for i := range 40 {
		rate := 2.0
		if i%8 < 4 {
			rate = 6
		}
		if i >= 20 {
			kept += rate / 20
		}
		w.Note(t0.Add(time.Duration(i)*15*time.Second), rate, true, []float64{2})
	}
	r := w.Reading()
	assert.Equal(t, 20, r.Modulation.Readings, "five minutes of 15 s cycles")
	assert.Equal(t, 20, r.SpreadRows)
	assert.Equal(t, 2.0, r.Spread)
	assert.InDelta(t, kept, r.Rate, 1e-12)
	assert.True(t, r.Modulation.Priced())
	w.Note(t0.Add(40*15*time.Second), 2, false, nil)
	assert.Zero(t, w.Reading().Modulation.Readings, "a rate not the router's in the window")
}
