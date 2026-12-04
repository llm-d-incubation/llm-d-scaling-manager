package saturation

import (
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// windowRig is one analyzer pricing the budget decode pod on a clock it
// steps, with SwitchK2DerivedWindowMedian on or off.
type windowRig struct {
	a     *SaturationAnalyzer
	clock time.Time
	cfg   *config.ScalingPolicy
}

func newWindowRig(t *testing.T, on bool) *windowRig {
	t.Helper()
	store := capacity.NewStore()
	store.Update("test-ns", "test-model", decodeVariant, capacity.Record{EngineParams: budgetParams()}, time.Now())
	r := &windowRig{a: NewSaturationAnalyzer(store), clock: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		cfg: &config.ScalingPolicy{KvCacheThreshold: 0.8, ScaleUpThreshold: 0.85, QueueLengthThreshold: 5}}
	r.a.now = func() time.Time { return r.clock }
	require.NoError(t, r.a.SetSwitchesForReplay(map[string]bool{SwitchK2DerivedWindowMedian: on}))
	return r
}

// price prices the budget pod at prompt in, a cycle (15 s) after the last.
func (r *windowRig) price(t *testing.T, in float64) *capacity.ReplicaCapacity {
	t.Helper()
	rm := budgetRow()
	rm.AvgInputTokens = in
	rc := r.a.computeReplicaCapacity(rm, r.cfg, tuningOf(r.cfg), "test-model", "test-ns", 32, domain.RoleDecode, "H100",
		outputKeys{k2: budgetOut, mu: budgetOut}, budgetOut, budgetIn, 0, whatif.DerivedMu{}, servedRates{}, false, false,
		replicaRouting{}, false, itlBatchBound{}, plannerFillPrice{}, logr.Discard())
	require.NotNil(t, rc)
	require.Equal(t, capacity.K2SrcDerived, rc.K2Priority, "premise: the derived k2 prices the pod")
	r.clock = r.clock.Add(15 * time.Second)
	return rc
}

// A pod's prompt reading swings 60k <-> 100k from one cycle to the next. Off
// (the negative control), its derived k2 swings with it; on, it is the
// window's median, and moves by less than a percent of it.
func TestK2DerivedWindowMedian_ASwingingReadingIsPricedAtTheWindowsMedian(t *testing.T) {
	prompts := []float64{80_000, 60_000, 100_000, 70_000, 90_000, 60_000, 100_000, 80_000, 75_000, 95_000, 65_000, 85_000}
	off, on := newWindowRig(t, false), newWindowRig(t, true)
	offK2, onK2 := make([]int64, 0, len(prompts)), make([]int64, 0, len(prompts))
	for _, p := range prompts {
		offK2 = append(offK2, off.price(t, p).ComputeBoundCapacity)
		onK2 = append(onK2, on.price(t, p).ComputeBoundCapacity)
	}
	lo, hi := minMax(offK2[4:])
	assert.Greater(t, float64(hi)/float64(lo), 1.3, "off: the k2 swings with the reading")
	lo, hi = minMax(onK2[4:])
	assert.Less(t, float64(hi)/float64(lo), 1.1, "on: the window's median holds: %v", onK2)
	assert.Equal(t, onK2[len(onK2)-1], median(offK2), "on: the median of every reading in the window")
	assert.Empty(t, off.a.k2DerivedWindow, "off: nothing kept")
}

// The window is K2DerivedWindow long: a shape that has held for longer than
// it prices alone, and readings past it are gone.
func TestK2DerivedWindowMedian_AReadingPastTheWindowIsDropped(t *testing.T) {
	r := newWindowRig(t, true)
	old := r.price(t, 60_000).ComputeBoundCapacity
	for r.clock.Sub(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) <= K2DerivedWindow {
		r.price(t, 100_000)
	}
	now := r.price(t, 100_000).ComputeBoundCapacity
	fresh := newWindowRig(t, false).price(t, 100_000).ComputeBoundCapacity
	assert.Equal(t, fresh, now, "the 60k reading has left the window")
	assert.NotEqual(t, old, now)
	for _, w := range r.a.k2DerivedWindow {
		assert.LessOrEqual(t, r.clock.Sub(w.at[0]), K2DerivedWindow+15*time.Second)
	}
}

// The outlier guard: readings further than three scaled MADs from the
// median are dropped before the median is taken.
func TestRobustMedian(t *testing.T) {
	assert.Equal(t, int64(0), robustMedian(nil))
	assert.Equal(t, int64(5), robustMedian([]int64{5, 5, 5, 5}), "no spread: the median")
	assert.Equal(t, int64(101), robustMedian([]int64{100, 101, 102, 99, 103, 10_000, 1}), "the two outliers are dropped")
	assert.Equal(t, median([]int64{100, 101, 102, 99, 103}), robustMedian([]int64{100, 101, 102, 99, 103}))
}

// A window is swept with its key once no reading has reached it for the
// variant timeout.
func TestK2DerivedWindowMedian_SweptWithTheVariant(t *testing.T) {
	r := newWindowRig(t, true)
	r.price(t, 80_000)
	require.Len(t, r.a.k2DerivedWindow, 1)
	r.clock = r.clock.Add(r.a.horizons.VariantTimeout + time.Minute)
	r.a.evictStaleHistory()
	assert.Empty(t, r.a.k2DerivedWindow)
}

func minMax(v []int64) (lo, hi int64) {
	lo, hi = v[0], v[0]
	for _, x := range v {
		lo, hi = min(lo, x), max(hi, x)
	}
	return lo, hi
}
