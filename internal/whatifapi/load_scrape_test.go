package whatifapi

import (
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/assert"
)

// scrapedRates is n one-minute rates of a steady Poisson stream of rate r,
// read every 15 s as Prometheus reads rate(...[1m]) at a 15 s scrape: the
// arrivals over the 45 s the minute's samples span, over 45. The figures
// are written out, not read from the package, so the test holds whatever
// the package's constants say.
func scrapedRates(rng *rand.Rand, n int, r float64) []float64 {
	const step, scrape, span = 15.0, 15.0, 45.0
	end := 60 + float64(n-1)*step
	var at []float64
	for t := rng.ExpFloat64() / r; t < end; t += rng.ExpFloat64() / r {
		at = append(at, t)
	}
	out := make([]float64, n)
	lo := 0
	for i := range out {
		from, to := float64(i)*step+scrape, float64(i)*step+60
		for lo < len(at) && at[lo] < from {
			lo++
		}
		k := 0
		for j := lo; j < len(at) && at[j] < to; j++ {
			k++
		}
		out[i] = float64(k) / span
	}
	return out
}

// A steady stream scraped every 15 s carries r/45 of counting noise in its
// one-minute rates, not r/60. With all of it out, the p95 less its noise of
// an hour of 15 s readings is the stream's mean within 4% at 1 and 4 r/s;
// taking out r/60 left it about 10% over at 1 r/s (#295).
func TestModulationP95EveryAScrapedSteadyStreamIsItsMean(t *testing.T) {
	rng := rand.New(rand.NewPCG(19, 23))
	for _, r := range []float64{1, 4} {
		var excess float64
		const buckets, n = 60, 240
		for range buckets {
			xs := scrapedRates(rng, n, r)
			mean, p95 := meanP95(xs)
			excess += (ModulationP95Every(xs, mean, p95, 15) - mean) / mean / buckets
		}
		t.Logf("r %g: mean excess %.3f", r, excess)
		assert.Less(t, excess, 0.04, "r %g: the p95 less its noise is the mean (mean excess %.3f)", r, excess)
	}
}
