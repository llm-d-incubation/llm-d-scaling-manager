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
// replica of the variant. Each replica is priced from the readings of the
// cycles before this one (this one's alone on the window's first cycle), so
// every replica of a variant is priced alike whatever order they are priced
// in: at the lower of the window's median and the median of its last
// K2DerivedFallWindow, each after an outlier guard: readings more than
// k2DerivedOutlierMADs scaled median absolute deviations from the median
// are dropped, and the median of the rest is that figure (robustMedian). A
// reading under every reading of the last K2DerivedFallWindow, and past its
// outlier guard where those spread, is a fall: for one fall window after it
// each replica is priced at most at its own reading (a replica priced
// earlier in the fall's own cycle from the next). So a fall below what the
// variant read is followed at once, a fall into readings it already held a
// cycle after half the fall window, and a rise is smoothed over half the
// whole window.
//
// The lower-of rule is taken after the median, over the variant's readings,
// and not per replica before it. Taken per replica (the lower of its own
// reading and the window's median), the variant's price, the median over its
// replicas, was the window's median while fewer than half its replicas read
// below it and the highest of the low readings once half did. Under
// cache-aware routing about 5 of 11 decode replicas of a production P/D day
// read persistently low, and the price flipped between the two from one
// cycle to the next with one replica crossing over. The window starts
// afresh when the key's engine arguments change (windowArgs) and is swept
// with its key. The figure a borrow, the ITL bound and the capacity store
// see is the windowed one.
//
// Only P3 is windowed. A saturated reading (P1) already enters a rolling
// window (P2), and k1 is not a reading. The cost is lag on the way up: a
// real rise in the fleet's capacity reaches the price after about half the
// window. A fall to a new low costs no lag, which the shipped controller
// needs: with the median alone, a ramp whose k2 fell held the price above
// the reading and lowered decode's scale-up ask, once to nothing for a
// cycle.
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

// SwitchK2DerivedMedianAlone is the replay switch that prices the windowed
// derived k2 (SwitchK2DerivedWindowMedian) at the window's robust median
// alone: not at the lower of it and the median of the last
// K2DerivedFallWindow, and a reading under the fall window's not followed at
// once. A fall is followed as a rise is, once it holds half the window.
//
// The lower-of rule follows every dip in the readings and smooths only the
// way back up, so on a steady load whose readings spread it prices the
// variant at the low edge of the spread, and moves it each time a minute of
// readings dips. On a P/D window at a steady 5-7 req/s, decode's measured ITL
// flat at 30-32 ms a step through the hour, the decode P3 readings of one
// cycle spread from 0.6M to 21M tokens, the computed prompt per request
// (decodeStepBudget) moving from 2,100 to 11,500 tokens; the lower-of price
// moved from 1.85M to 8.3M, and decode's suggestion from 5 to 19 and back,
// 18.9 reversals an hour once a shape hold no longer orders the running
// count (scalingpolicy.HoldPublishedScaleDown). At the median alone the
// suggestion moves from 5 to 15 and reverses 13.2 times an hour; with
// steadystate.SwitchPublishedBand on as well, 7.6.
//
// What it costs is the lag the lower-of rule removed: a real fall in the
// fleet's capacity, a ramp to longer prompts, reaches the price after half
// the window, five minutes, instead of at once; occupancy orders meanwhile,
// at the old price. Off from the constructor until a replay of a ramp says
// what the lag costs.
const SwitchK2DerivedMedianAlone = "k2-derived-median-alone"

// K2DerivedWindow is how far back SwitchK2DerivedWindowMedian reads P3
// readings: the shortest trailing window whose median moved by at most 1%
// from one cycle to the next at the 95th percentile, on the decode k2 of a
// 24-hour P/D day (1 minute 3.1%, 5 minutes 1.6%, 10 minutes 0.9%).
const K2DerivedWindow = 10 * time.Minute

// K2DerivedFallWindow is the trailing span whose median a falling k2 is
// followed by (windowedDerivedK2): the shortest window the K2DerivedWindow
// measurement read (1 minute, 3.1% from one cycle to the next at the 95th
// percentile). Four cycles of every replica at the default 15 s cycle, so
// one replica crossing from one group of readings to the other on one cycle
// does not move it.
const K2DerivedFallWindow = time.Minute

// k2DerivedOutlierMADs is the outlier guard's width, in median absolute
// deviations scaled to a normal's standard deviation (Hampel's rule).
const k2DerivedOutlierMADs = 3

// madToSigma scales a median absolute deviation to a normal's standard
// deviation.
const madToSigma = 1.4826

// k2DerivedReadings is one k2 key's P3 readings within K2DerivedWindow, in
// the order they were taken, and the engine arguments they were taken
// under. fallAt is when a reading last fell under every reading of the fall
// window (windowedDerivedK2).
type k2DerivedReadings struct {
	args   string
	at     []time.Time
	k2     []int64
	fallAt time.Time
}

// windowedDerivedK2 records a P3 reading under historyKey and returns the
// price SwitchK2DerivedWindowMedian sets: the lower of the window's robust
// median and that of its last K2DerivedFallWindow, and of k2 itself within a
// fall window of a fall. With the switch off, or a reading that is not
// positive, it is k2 unchanged and nothing is kept.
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
	// The cycle's own readings are left out while there are older ones: the
	// analyzer's clock is pinned for a cycle, so they are the ones taken at
	// now, and a replica priced early in the cycle would otherwise see fewer
	// of them than one priced late, and the replicas of one variant would
	// be priced apart.
	upTo := len(w.at)
	for upTo > 0 && w.at[upTo-1].Equal(now) {
		upTo--
	}
	if upTo == 0 {
		upTo = len(w.at)
	}
	read := w.k2[:upTo]
	recent := upTo - 1
	for recent > 0 && now.Sub(w.at[recent-1]) <= K2DerivedFallWindow {
		recent--
	}
	last := read[recent:]
	// A fall: a reading under every one of the fall window's and, where
	// they spread, past its outlier guard below. It opens a fall window in
	// which each replica is priced at most at its own reading, so a fall the
	// variant had not read is followed at once. A replica moving into a
	// group of readings the variant already holds opens none.
	if m, limit := hampel(last); upTo < len(w.at) && k2 < slices.Min(last) && (limit <= 0 || float64(k2) < float64(m)-limit) {
		w.fallAt = now
	}
	if a.k2DerivedMedianAlone {
		return robustMedian(read)
	}
	price := min(robustMedian(read), robustMedian(last))
	if !w.fallAt.IsZero() && now.Sub(w.fallAt) <= K2DerivedFallWindow {
		price = min(price, k2)
	}
	return price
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
	m, limit := hampel(values)
	if limit <= 0 {
		return m
	}
	kept := slices.DeleteFunc(slices.Clone(values), func(v int64) bool {
		return math.Abs(float64(v-m)) > limit
	})
	return median(kept)
}

// hampel is the median of values and the outlier guard's half-width around
// it, k2DerivedOutlierMADs scaled median absolute deviations; 0 with no
// spread. values is not empty.
func hampel(values []int64) (int64, float64) {
	m := median(values)
	dev := make([]int64, len(values))
	for i, v := range values {
		dev[i] = absInt64(v - m)
	}
	return m, k2DerivedOutlierMADs * madToSigma * float64(median(dev))
}

func absInt64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}
