package itl

import (
	"math"
	"time"
)

// The window's defaults, as Tracker builds it.
const (
	// DefaultWindowMaxSize is the maximum number of (k, ITL) observations
	// retained in a window bounded by readings (NewWindow). When the window
	// is full, the oldest observation is evicted on each new Add call. A
	// Tracker's windows are bounded by cycles instead (DefaultWindowCycles).
	DefaultWindowMaxSize = 20

	// DefaultWindowCycles is how many cycles a Tracker key's window spans:
	// the readings of its latest DefaultWindowCycles cycles, a cycle being
	// one Observe, the readings that share its timestamp.
	//
	// The window is a time series. Its full fit needs a spread in k that a
	// balanced fleet has only ACROSS cycles -- two load levels its replicas
	// each settled at (DefaultSteadyFor) -- and the what-if bootstrap
	// resamples it by cycle. Bounded at DefaultWindowMaxSize readings
	// instead, it held 20 / N cycles of an N-replica fleet, and one cycle of
	// any fleet offering 20 rows or more: a decode fleet of 44 engine rows
	// a cycle never reached a full fit, a data-parallel pod's ranks, at one
	// fill in one cycle, read the slope flat and the intercept high, and the
	// bootstrap had one block to draw from
	// (llm-d-incubation/llm-d-scaling-manager#617). Twenty cycles is what a
	// one-replica fleet always got.
	DefaultWindowCycles = 20

	// DefaultReadingsPerCycle is the most readings one cycle adds to a
	// Tracker key's window. A cycle offering more is thinned to this many,
	// spread across its replicas (thinCycle), so a large fleet's window
	// still spans DefaultWindowCycles in bounded memory: at most
	// DefaultWindowCycles * DefaultReadingsPerCycle readings a key. A fleet
	// of up to this many rows a cycle keeps every row.
	DefaultReadingsPerCycle = 20

	// DefaultObservationMaxAge is the maximum age of an observation in the
	// window. Observations older than this are dropped by Prune, which the
	// owner calls once per cycle before asking Ready -- nothing in Add,
	// Ready or Observations prunes -- so that stale data from a previous
	// load pattern does not contaminate the current fit.
	DefaultObservationMaxAge = 30 * time.Minute

	// DefaultMinSamples is the minimum number of valid observations required
	// before the window is considered Ready for OLS fitting.
	DefaultMinSamples = 10

	// DefaultMinKSpread is the minimum required spread (max_k - min_k) across
	// observations in the window before the window is considered Ready.
	// A spread of at least 0.30 ensures the linear fit spans a meaningful
	// portion of the KV utilization range and is not extrapolating from a
	// single operating point.
	DefaultMinKSpread = 0.30

	// DefaultMinObservableK is the lower bound on KV utilization for accepted
	// observations. Below this threshold the ITL signal is noisy (few
	// concurrent requests, high variance) and unreliable for fitting.
	DefaultMinObservableK = 0.15

	// DefaultMaxObservableK is the upper bound on KV utilization for accepted
	// observations: a replica at 0.80 counts as saturated, and the linear ITL
	// model holds below that and not above it.
	//
	// Measured on the shape-swap benchmark (run P, 869 intervals over 9 decode
	// replicas), fitting ITL(k) = A·k + B over k in [0.15, hi]:
	//
	//	hi     n    A (ms)   B (ms)   mean resid   p95
	//	0.85   96     40.8    -1.91        11.8%   40.1%
	//	0.80   94     37.2    -0.48         8.3%   25.2%
	//	0.75   88     34.4    +0.61         6.4%   16.3%
	//
	// B is the hardware floor at zero contention and cannot be negative; the
	// fit drives it there only because the top of the range is not linear.
	// Per k-decile the median ITL rises ~3 ms per 0.1 up to 0.8 and then
	// breaks away -- 24.6 ms at 0.75, 30.5 at 0.85, 45.0 at 0.95 -- and
	// preemption tracks it: of 7,537 preemptions in that run, 93% happened at
	// k >= 0.7 and 60% at k >= 0.9. Those points describe an engine thrashing,
	// not a replica's sustainable rate, and including them steepens A and
	// pushes B below zero, which makes every mu derived from the line wrong.
	//
	// One reading above it is taken: a replica at its sequence cap with no
	// preemption, which is not thrashing (Tracker, atSequenceCap; issue ev-shindin/llm-scaling-manager#287).
	//
	// This is the window's ceiling only. DefaultKSat (0.85) stays the point a
	// fit is EVALUATED at, mirroring DefaultScaleUpThreshold in the saturation
	// config; evaluating 0.05 above the fitted range costs ~2% against the
	// measured median at that band.
	DefaultMaxObservableK = 0.80
)

// Observation is a single (k, ITL_obs) data point collected from one replica
// during one reconcile cycle. Used to calibrate the linear ITL model: ITL(k) = A·k + B.
type Observation struct {
	// K is the KV cache utilization fraction (0.0–1.0) observed on the replica.
	K float64
	// ITLSec is the observed average inter-token latency in seconds/token.
	ITLSec float64
	// Timestamp is when this observation was collected.
	Timestamp time.Time
	// settling marks a reading taken while its replica was inside its settle
	// (replicaTrace.settling): a known transient, which the pinned fit leaves
	// out.
	settling bool
	// pod is the replica the reading came from, for the learner-write line's
	// pods (Reading.FitPods). Nothing fits from it.
	pod string
	// tokens is the tokens a second the replica generated over the
	// reading's window (domain.ReplicaMetrics.GenerationTokenRate): the
	// reading's weight in the full fit (Fit) under Admission.RowWeighted,
	// as its ITL is a mean over that many tokens. 0 where unknown, and
	// always 0 without that admission.
	tokens float64
}

// Window is a rolling window of (k, ITL_obs) pairs for one variant.
// It accumulates observations from all replicas of the variant across reconcile
// cycles to calibrate the linear ITL model: ITL(k) = A·k + B.
//
// Nothing clears the window when the workload shape changes: it is pruned by
// age (Prune) and bounded in size -- in readings (NewWindow), or in cycles
// with a cap on readings (NewCycleWindow) -- so a new shape replaces the old
// within that bound or DefaultObservationMaxAge.
// Observations outside the valid k range [minK, maxK] are dropped, and Add
// reports each drop.
//
// Not safe for concurrent use: the owner serialises access.
type Window struct {
	observations []Observation
	maxSize      int
	// cycles is how many cycles the window spans (NewCycleWindow), 0 for a
	// window bounded by readings alone.
	cycles     int
	maxAge     time.Duration
	minSamples int
	minKSpread float64
	minK       float64
	maxK       float64
}

// NewWindow creates a window with the given configuration.
func NewWindow(maxSize int, maxAge time.Duration, minSamples int, minKSpread, minK, maxK float64) *Window {
	return &Window{
		observations: make([]Observation, 0, maxSize),
		maxSize:      maxSize,
		maxAge:       maxAge,
		minSamples:   minSamples,
		minKSpread:   minKSpread,
		minK:         minK,
		maxK:         maxK,
	}
}

// NewCycleWindow creates a window spanning the readings of its latest cycles
// cycles, a cycle being the readings that share a timestamp, at most
// perCycle of them each: maxSize is cycles * perCycle, the memory bound. The
// owner adds no more than perCycle readings a cycle (Tracker.Observe thins a
// cycle to DefaultReadingsPerCycle); a window that is offered more evicts
// its oldest readings as a window bounded by readings does.
func NewCycleWindow(cycles, perCycle int, maxAge time.Duration, minSamples int, minKSpread, minK, maxK float64) *Window {
	w := NewWindow(cycles*perCycle, maxAge, minSamples, minKSpread, minK, maxK)
	w.cycles = cycles
	return w
}

// Add appends a (k, itl) observation if k is a non-NaN value in [minK, maxK]
// and itl > 0. When the window is at capacity, the oldest observation is
// evicted first. Returns true if the observation was dropped (NaN/out-of-range
// k or invalid itl) so the caller can log with a reconcile-scoped logger.
func (w *Window) Add(k, itl float64, ts time.Time) bool {
	return w.add(Observation{K: k, ITLSec: itl, Timestamp: ts})
}

// add is Add for an observation whose settling mark is already set.
func (w *Window) add(o Observation) bool {
	if !w.accepts(o) {
		return true // dropped: NaN or out of range k, or an invalid ITL
	}
	w.openCycle(o.Timestamp)
	if len(w.observations) >= w.maxSize {
		w.observations = w.observations[1:]
	}
	w.observations = append(w.observations, o)
	return false
}

// accepts reports whether add keeps o: a non-NaN k in [minK, maxK] and a
// positive, non-NaN ITL.
func (w *Window) accepts(o Observation) bool {
	return !math.IsNaN(o.K) && o.K >= w.minK && o.K <= w.maxK && o.ITLSec > 0 && !math.IsNaN(o.ITLSec)
}

// openCycle makes room for a reading taken at ts in a window bounded by
// cycles: when ts is newer than the newest reading it opens a cycle, and
// only the latest cycles-1 cycles before it are kept. A reading no newer
// than the newest joins that reading's cycle.
func (w *Window) openCycle(ts time.Time) {
	obs := w.observations
	if w.cycles <= 0 || len(obs) == 0 || !ts.After(obs[len(obs)-1].Timestamp) {
		return
	}
	keep, seen, start := w.cycles-1, 0, len(obs)
	for start > 0 {
		if start == len(obs) || obs[start-1].Timestamp.Before(obs[start].Timestamp) {
			if seen == keep {
				break
			}
			seen++
		}
		start--
	}
	w.observations = obs[start:]
}

// Prune removes observations older than maxAge relative to now.
func (w *Window) Prune(now time.Time) {
	cutoff := now.Add(-w.maxAge)
	i := 0
	for i < len(w.observations) && w.observations[i].Timestamp.Before(cutoff) {
		i++
	}
	w.observations = w.observations[i:]
}

// KSpread returns max_k − min_k over the current observations.
// Returns 0 when the window is empty.
func (w *Window) KSpread() float64 {
	return kSpread(w.observations)
}

// kSpread is max_k − min_k over obs, 0 when there are none.
func kSpread(obs []Observation) float64 {
	if len(obs) == 0 {
		return 0
	}
	minK, maxK := obs[0].K, obs[0].K
	for _, o := range obs[1:] {
		if o.K < minK {
			minK = o.K
		}
		if o.K > maxK {
			maxK = o.K
		}
	}
	return maxK - minK
}

// Ready returns true when the window contains at least minSamples observations
// AND the k-spread is at least minKSpread. Both conditions must hold before the
// window is suitable for OLS fitting.
func (w *Window) Ready() bool {
	return ready(w.observations, w.minSamples, w.minKSpread)
}

// ready is Window.Ready over obs: at least minSamples of them, spread at
// least minKSpread in k.
func ready(obs []Observation, minSamples int, minKSpread float64) bool {
	return len(obs) >= minSamples && kSpread(obs) >= minKSpread
}

// Observations returns a copy of the current window contents.
// The caller may mutate the returned slice without affecting the window.
func (w *Window) Observations() []Observation {
	out := make([]Observation, len(w.observations))
	copy(out, w.observations)
	return out
}

// Len returns the number of observations currently in the window.
func (w *Window) Len() int {
	return len(w.observations)
}

// Clear discards all observations. Called when the workload shape changes.
func (w *Window) Clear() {
	w.observations = w.observations[:0]
}
