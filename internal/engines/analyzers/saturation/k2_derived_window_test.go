package saturation

import (
	"slices"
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
	store *capacity.Store
	clock time.Time
	cfg   *config.ScalingPolicy
}

func newWindowRig(t *testing.T, on bool) *windowRig {
	t.Helper()
	return newWindowRigOn(t, on, budgetParams())
}

// newWindowRigOn is newWindowRig with the pod's engine arguments params.
func newWindowRigOn(t *testing.T, on bool, params *capacity.EngineParams) *windowRig {
	t.Helper()
	store := capacity.NewStore()
	store.Update("test-ns", "test-model", decodeVariant, capacity.Record{EngineParams: params}, time.Now())
	r := &windowRig{a: NewSaturationAnalyzer(store), store: store, clock: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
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
// (the negative control), its derived k2 swings with it; on, each cycle is
// the lower of the window's median and the fall window's, or its own reading
// when that is under every reading of the fall window, and swings less.
func TestK2DerivedWindowMedian_ASwingingReadingIsPricedAtTheLowerMedian(t *testing.T) {
	prompts := []float64{80_000, 60_000, 100_000, 70_000, 90_000, 60_000, 100_000, 80_000, 75_000, 95_000, 65_000, 85_000}
	off, on := newWindowRig(t, false), newWindowRig(t, true)
	offK2, onK2 := make([]int64, 0, len(prompts)), make([]int64, 0, len(prompts))
	for _, p := range prompts {
		offK2 = append(offK2, off.price(t, p).ComputeBoundCapacity)
		onK2 = append(onK2, on.price(t, p).ComputeBoundCapacity)
	}
	lo, hi := minMax(offK2[4:])
	assert.Greater(t, float64(hi)/float64(lo), 1.3, "off: the k2 swings with the reading")
	recent := int(K2DerivedFallWindow / (15 * time.Second)) // the cycles before within the fall window
	fall := -recent - 1                                     // the cycle of the last fall
	for i := range onK2 {
		read := offK2[:max(i, 1)] // the cycles before this one; the first alone on the first
		last := read[max(0, len(read)-recent):]
		if m, limit := hampel(last); i > 0 && offK2[i] < slices.Min(last) && (limit <= 0 || float64(offK2[i]) < float64(m)-limit) {
			fall = i
		}
		want := min(robustMedian(read), robustMedian(last))
		if i-fall <= recent {
			want = min(want, offK2[i])
		}
		assert.Equal(t, want, onK2[i], "cycle %d: the lower of the two medians, and of the reading after a fall", i)
	}
	onLo, onHi := minMax(onK2[4:])
	assert.Less(t, float64(onHi)/float64(onLo), float64(hi)/float64(lo), "on swings less than off: %v against %v", onK2, offK2)
	assert.Empty(t, off.a.k2DerivedWindow, "off: nothing kept")
}

// A step down in capacity: the prompt shrinks at t0, so the derived k2 (the
// tokens the batch cap's slots hold) falls by at least 20%. On, the price
// follows on the cycle of the fall, a reading under every one the fall
// window holds, and is not held at the whole window's median.
func TestK2DerivedWindowMedian_AFallingK2IsFollowedAtOnce(t *testing.T) {
	const before, after = 78_000, 60_000
	off, on := newWindowRig(t, false), newWindowRig(t, true)
	for range 40 { // the whole window at the higher capacity
		off.price(t, before)
		on.price(t, before)
	}
	high := off.price(t, before).ComputeBoundCapacity
	on.price(t, before)
	low := off.price(t, after).ComputeBoundCapacity
	require.LessOrEqual(t, float64(low), 0.8*float64(high), "premise: k2 falls by at least 20 percent (%d -> %d)", high, low)
	lag := 0
	for on.price(t, after).ComputeBoundCapacity > low {
		lag++
		require.Less(t, lag, 40, "the price never followed the fall")
	}
	assert.Zero(t, lag, "on: the price follows the fall on its cycle")
	for range 5 {
		assert.Equal(t, low, on.price(t, after).ComputeBoundCapacity, "on: and stays with it")
	}
}

// A step up in capacity is smoothed: the price waits for the window's median,
// which reaches the new reading once it holds about half the window.
func TestK2DerivedWindowMedian_ARisingK2WaitsForTheMedian(t *testing.T) {
	const before, after = 60_000, 78_000
	off, on := newWindowRig(t, false), newWindowRig(t, true)
	for range 40 {
		off.price(t, before)
		on.price(t, before)
	}
	low := off.price(t, before).ComputeBoundCapacity
	on.price(t, before)
	high := off.price(t, after).ComputeBoundCapacity
	require.GreaterOrEqual(t, float64(high), 1.2*float64(low), "premise: k2 rises by at least 20 percent (%d -> %d)", low, high)
	cycle := 15 * time.Second
	half := int(K2DerivedWindow / 2 / cycle)
	lag := 0
	for on.price(t, after).ComputeBoundCapacity < high {
		lag++
		require.Less(t, lag, 2*half, "the price never reached the new reading")
	}
	assert.GreaterOrEqual(t, lag, half-1, "a rise is smoothed for about half the window")
	assert.LessOrEqual(t, lag, half+1, "and no longer")
}

// The window starts afresh when the pod's engine arguments change: a reading
// under the new arguments is not held to the median of the old ones.
func TestK2DerivedWindowMedian_TheWindowResetsWhenTheArgumentsChange(t *testing.T) {
	r := newWindowRig(t, true)
	for range 20 { // low capacity under the old arguments
		r.price(t, 100_000)
	}
	changed := budgetParams()
	changed.MaxNumBatchedTokens, changed.EffectiveMaxBatchedTokens = 512, 512
	require.NotEqual(t, windowArgs(budgetParams()), windowArgs(changed), "premise: the arguments differ")
	r.store.Update("test-ns", "test-model", decodeVariant, capacity.Record{EngineParams: changed}, time.Now())

	fresh := newWindowRigOn(t, false, changed).price(t, 60_000).ComputeBoundCapacity
	stale := newWindowRig(t, false).price(t, 100_000).ComputeBoundCapacity
	require.Greater(t, fresh, stale, "premise: the new reading is above the old window's median")
	assert.Equal(t, fresh, r.price(t, 60_000).ComputeBoundCapacity, "the first reading under the new arguments prices alone")
	for _, w := range r.a.k2DerivedWindow {
		assert.Len(t, w.k2, 1, "the old arguments' readings are gone")
		assert.Equal(t, windowArgs(changed), w.args)
	}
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

// newMedianAloneRig is newWindowRig with the window on and
// SwitchK2DerivedMedianAlone set to alone.
func newMedianAloneRig(t *testing.T, alone bool) *windowRig {
	t.Helper()
	r := newWindowRig(t, true)
	require.NoError(t, r.a.SetSwitchesForReplay(map[string]bool{SwitchK2DerivedMedianAlone: alone}))
	return r
}

// Off from the constructor, and a name the replay accepts.
func TestK2DerivedMedianAlone_OffFromTheConstructor(t *testing.T) {
	assert.False(t, NewSaturationAnalyzer(capacity.NewStore()).k2DerivedMedianAlone)
	assert.Contains(t, ReplaySwitchNames(), SwitchK2DerivedMedianAlone)
}

// The swinging reading of the window's own test: with the median alone,
// every cycle is the window's robust median of the cycles before it, a dip
// of the last minute not followed, and the price moves less than with the
// lower-of rule (the negative control, the switch off).
func TestK2DerivedMedianAlone_ASwingingReadingIsPricedAtTheWindowsMedian(t *testing.T) {
	prompts := []float64{80_000, 60_000, 100_000, 70_000, 90_000, 60_000, 100_000, 80_000, 75_000, 95_000, 65_000, 85_000}
	raw, lowerOf, alone := newWindowRig(t, false), newMedianAloneRig(t, false), newMedianAloneRig(t, true)
	rawK2, lowK2, aloneK2 := make([]int64, 0, len(prompts)), make([]int64, 0, len(prompts)), make([]int64, 0, len(prompts))
	for _, p := range prompts {
		rawK2 = append(rawK2, raw.price(t, p).ComputeBoundCapacity)
		lowK2 = append(lowK2, lowerOf.price(t, p).ComputeBoundCapacity)
		aloneK2 = append(aloneK2, alone.price(t, p).ComputeBoundCapacity)
	}
	for i := range aloneK2 {
		assert.Equal(t, robustMedian(rawK2[:max(i, 1)]), aloneK2[i], "cycle %d: the window's median of the cycles before", i)
	}
	lo, hi := minMax(lowK2[4:])
	aLo, aHi := minMax(aloneK2[4:])
	assert.Less(t, float64(aHi)/float64(aLo), float64(hi)/float64(lo), "alone swings less than the lower-of rule: %v against %v", aloneK2, lowK2)
	assert.GreaterOrEqual(t, slices.Min(aloneK2[4:]), slices.Min(lowK2[4:]), "and never prices under it at its low edge")
}

// A falling k2 is followed as a rising one is: once the new reading holds
// half the window, not on the cycle it falls (the lower-of rule's, the
// negative control).
func TestK2DerivedMedianAlone_AFallingK2WaitsForTheMedian(t *testing.T) {
	const before, after = 78_000, 60_000
	off, lowerOf, alone := newWindowRig(t, false), newMedianAloneRig(t, false), newMedianAloneRig(t, true)
	for range 40 {
		off.price(t, before)
		lowerOf.price(t, before)
		alone.price(t, before)
	}
	off.price(t, before)
	lowerOf.price(t, before)
	alone.price(t, before)
	low := off.price(t, after).ComputeBoundCapacity
	assert.Equal(t, low, lowerOf.price(t, after).ComputeBoundCapacity, "the lower-of rule follows the fall at once")
	half := int(K2DerivedWindow / 2 / (15 * time.Second))
	lag := 0
	for alone.price(t, after).ComputeBoundCapacity > low {
		lag++
		require.Less(t, lag, 2*half, "the price never reached the new reading")
	}
	assert.GreaterOrEqual(t, lag, half-1, "a fall is smoothed for about half the window")
	assert.LessOrEqual(t, lag, half+1, "and no longer")
}
