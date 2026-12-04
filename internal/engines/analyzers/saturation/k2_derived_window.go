package saturation

import (
	"math"
	"slices"
	"time"
)

// SwitchK2DerivedWindowMedian is the replay switch that prices a derived k2
// (P3) at a robust statistic of the readings over the last
// K2DerivedWindow, not at the single cycle's figure.
//
// Off (as shipped), each replica's P3 k2 is estimateCapacityAtCapBudget on
// its own average prompt and output length and their spread, read over a
// few minutes of the pod's own completions. Those are noisy: replayed over a
// 24-hour P/D day, the median decode replica's P3 k2 moved between 4.1M and
// 6.7M tokens from one 15-second cycle to the next while the KV in use held
// at 95-108M, and decode's ask moved with it.
//
// On, every replica's P3 reading is kept, per k2 key, for K2DerivedWindow.
// The key has no pod in it, so the window pools the readings of every
// replica of the variant, and within a cycle a replica priced earlier sees
// fewer of that cycle's readings. Each replica is priced at the lower of its
// own reading and the window's median after an outlier guard: readings more
// than k2DerivedOutlierMADs scaled median absolute deviations from the median
// are dropped, and the median of the rest is that figure (robustMedian). So
// a falling capacity is followed at once, and only a rising one is smoothed:
// the price never stands above the replica's own reading, and a reading
// above the median waits for the median to reach it. The window starts
// afresh when the key's engine arguments change (windowArgs) and is swept
// with its key. The figure a borrow, the ITL bound and the capacity store
// see is the windowed one.
//
// Only P3 is windowed. A saturated reading (P1) already enters a rolling
// window (P2), and k1 is not a reading. The cost is lag on the way up: a
// real rise in the fleet's capacity reaches the price after about half the
// window. A fall costs no lag, which the shipped controller needs: with the
// median alone, a ramp whose k2 fell held the price above the reading and
// lowered decode's scale-up ask, once to nothing for a cycle.
//
// On from the constructor, provisionally: replayed as shipped over five
// production P/D days against its pre-registration, no fold moved the
// wrong way (under the planner, deficit, over by three or more) and
// decode's ask reversed 33% less often. Listed off in the planner's
// switches (learnreplay.PlannerSwitches): with the planner's recipe it
// missed the reversal bar (-21% against 25%), and the planner prices no
// k2. It goes back off if a held-out day shows a fold worse. Those figures
// were read on the median alone; the lower-of rule keeps its damping on the
// way up only, and its reversal figure is not yet measured again.
const SwitchK2DerivedWindowMedian = "k2-derived-window-median"

// K2DerivedWindow is how far back SwitchK2DerivedWindowMedian reads P3
// readings: the shortest trailing window whose median moved by at most 1%
// from one cycle to the next at the 95th percentile, on the decode k2 of a
// 24-hour P/D day (1 minute 3.1%, 5 minutes 1.6%, 10 minutes 0.9%).
const K2DerivedWindow = 10 * time.Minute

// k2DerivedOutlierMADs is the outlier guard's width, in median absolute
// deviations scaled to a normal's standard deviation (Hampel's rule).
const k2DerivedOutlierMADs = 3

// madToSigma scales a median absolute deviation to a normal's standard
// deviation.
const madToSigma = 1.4826

// k2DerivedReadings is one k2 key's P3 readings within K2DerivedWindow, in
// the order they were taken, and the engine arguments they were taken
// under.
type k2DerivedReadings struct {
	args string
	at   []time.Time
	k2   []int64
}

// windowedDerivedK2 records a P3 reading under historyKey and returns the
// price SwitchK2DerivedWindowMedian sets: the lower of k2 and the window's
// robust median. With the switch off, or a reading that is not positive, it
// is k2 unchanged and nothing is kept.
func (a *SaturationAnalyzer) windowedDerivedK2(historyKey, args string, k2 int64) int64 {
	if !a.k2DerivedWindowMedian || k2 <= 0 {
		return k2
	}
	now := a.now()
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.k2DerivedWindow[historyKey]
	if w == nil || w.args != args {
		w = &k2DerivedReadings{args: args}
		a.k2DerivedWindow[historyKey] = w
	}
	keep := 0
	for keep < len(w.at) && now.Sub(w.at[keep]) > K2DerivedWindow {
		keep++
	}
	w.at, w.k2 = append(w.at[keep:], now), append(w.k2[keep:], k2)
	return min(k2, robustMedian(w.k2))
}

// sweepK2DerivedWindowsLocked drops the windows whose last reading is older
// than variantTimeout. Callers hold a.mu.
func (a *SaturationAnalyzer) sweepK2DerivedWindowsLocked(now time.Time, variantTimeout time.Duration) {
	for key, w := range a.k2DerivedWindow {
		if len(w.at) == 0 || now.Sub(w.at[len(w.at)-1]) > variantTimeout {
			delete(a.k2DerivedWindow, key)
		}
	}
}

// robustMedian is the median of values after Hampel's outlier guard: values
// more than k2DerivedOutlierMADs scaled median absolute deviations from the
// median are dropped. With no spread it is the median. 0 for no values.
func robustMedian(values []int64) int64 {
	if len(values) == 0 {
		return 0
	}
	m := median(values)
	dev := make([]int64, len(values))
	for i, v := range values {
		dev[i] = absInt64(v - m)
	}
	limit := k2DerivedOutlierMADs * madToSigma * float64(median(dev))
	if limit <= 0 {
		return m
	}
	kept := slices.DeleteFunc(slices.Clone(values), func(v int64) bool {
		return math.Abs(float64(v-m)) > limit
	})
	return median(kept)
}

func absInt64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}
