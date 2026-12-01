package whatif

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A compact cycle (MixtureCycle.Compact) pools to the same step, figure for
// figure, as the cycle it was made from: the histograms are the maps'
// buckets in upper-bound order, sized to them, and the ranks keep their
// readings in a slice of their own length.
func TestMixtureCycle_CompactPoolsTheSameStep(t *testing.T) {
	t0 := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	full, compact := make([]MixtureCycle, 0, 5), make([]MixtureCycle, 0, 5)
	for i := range 5 {
		x := float64(i + 1)
		c := MixtureCycle{At: t0.Add(time.Duration(i) * 15 * time.Second),
			Computed: map[float64]float64{64: 0.1 * x, 512: 0.7 * x, math.Inf(1): x},
			Prompt:   map[float64]float64{128: 0.3 * x, 1024: 0.9 * x, math.Inf(1): x},
			Queue:    map[float64]float64{kvEdgeLo: 0.8 * x, kvEdgeHi: 0.95 * x, math.Inf(1): x}}
		if i%2 == 0 {
			// A bucket some cycles read and others do not.
			c.Computed[2048] = 0.9 * x
		}
		c.Ranks = make([]MixtureRankReading, 0, 8)
		for r := range 3 {
			c.Ranks = append(c.Ranks, MixtureRankReading{Key: string(rune('a' + r)), MixtureRank: MixtureRank{Rate: x / 3,
				PrefillTime: 0.02 * x, QueueTime: 0.01, TTFT: 0.03 * x, Computed: 300 * x, Prompt: 500 * x}})
		}
		full = append(full, c)
		k := c.Compact()
		require.Nil(t, k.Computed)
		require.Nil(t, k.Prompt)
		require.Nil(t, k.Queue)
		assert.Len(t, k.ComputedBuckets, len(c.Computed))
		assert.Equal(t, len(k.Ranks), cap(k.Ranks), "the ranks sized to their length")
		for j := 1; j < len(k.ComputedBuckets); j++ {
			assert.Less(t, k.ComputedBuckets[j-1].UpperBound, k.ComputedBuckets[j].UpperBound)
		}
		compact = append(compact, k)
	}
	assert.Equal(t, MixtureStepOf(full, t0), MixtureStepOf(compact, t0))
	// Negative: a compact cycle whose buckets were not pooled would read no
	// histogram at all.
	assert.NotEmpty(t, MixtureStepOf(compact, t0).Computed)
}
