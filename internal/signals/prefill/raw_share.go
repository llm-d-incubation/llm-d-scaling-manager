package prefill

import (
	"math"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// f's raw share, read one way for its two readers: the slo analyzer's TTFT
// (rawShare, noteShare) and the planner's replay (learnreplay's ttftSamples),
// issue llm-d-incubation/llm-d-scaling-manager#169. Each cycle reads one
// share, the busiest prefill pod's computed-token rate over the mean pod's,
// and a window keeps the last cycles' shares at one pod count.
//
// What differs between the two readers is kept outside the rule, as the
// caller's option: which rows a cycle reads (the analyzer reads the serving
// rows its settle view has settled, the planner every serving row, since a
// recording carries no settle view) and which count keys the window (the
// analyzer's Ready pods, the planner's serving ones).

// RawShare is one cycle's raw share of one prefill variant as it is read:
// the pods counted, and of those the ones that reported a rate, their summed
// rate and the busiest one's.
type RawShare struct {
	Pods, Rated  int
	Sum, Busiest float64
}

// Add counts rm as one of the cycle's pods and, where it reported a
// computed-token rate that is finite and positive, adds that rate, and says
// whether it did. A pod with no rate counts as one that computed nothing,
// which reads the share high, the side f may err on.
func (s *RawShare) Add(rm domain.ReplicaMetrics) bool {
	s.Pods++
	r := rm.PrefillComputedTokenRate
	if !rm.PrefillComputedTokenRateKnown || math.IsNaN(r) || math.IsInf(r, 0) || !(r > 0) {
		return false
	}
	s.Rated++
	s.Sum += r
	s.Busiest = max(s.Busiest, r)
	return true
}

// Share is f_raw: the busiest pod's rate times the pods over their sum. False
// with fewer than two pods, or no rate on any.
func (s RawShare) Share() (float64, bool) {
	if s.Pods < 2 || !(s.Sum > 0) {
		return 0, false
	}
	return s.Busiest * float64(s.Pods) / s.Sum, true
}

// RawShareOf is the cycle's raw share over the rows that are serving
// (Serving) and that view has settled at now. A nil view settles every row:
// the planner's reading.
func RawShareOf(rows []domain.ReplicaMetrics, view *Settle, now time.Time) (float64, bool) {
	var s RawShare
	for _, rm := range rows {
		if Serving(rm) && view.Settled(rm, now) {
			s.Add(rm)
		}
	}
	return s.Share()
}

// ShareWindow is a prefill variant's raw shares over the last cycles at its
// current pod count. A new count restarts it; a cycle that read no share
// leaves it as it is, so an idle tail forgets nothing.
type ShareWindow struct {
	pods   int
	shares []float64
}

// Note folds in a cycle's share at pods, keeping the last n. An n below 1
// keeps one, the latest; Read must be passed the same n.
func (w *ShareWindow) Note(pods int, share float64, ok bool, n int) {
	if w.pods != pods {
		w.pods, w.shares = pods, nil
	}
	if !ok {
		return
	}
	n = max(n, 1)
	w.shares = append(w.shares, share)
	if len(w.shares) > n {
		w.shares = w.shares[len(w.shares)-n:]
	}
}

// Pods is the pod count the window is at.
func (w *ShareWindow) Pods() int { return w.pods }

// Len is how many shares the window holds.
func (w *ShareWindow) Len() int { return len(w.shares) }

// Read is the window's largest and least share, 0 with none, and whether it
// holds n.
func (w *ShareWindow) Read(n int) (largest, least float64, full bool) {
	for i, s := range w.shares {
		largest = max(largest, s)
		if i == 0 || s < least {
			least = s
		}
	}
	return largest, least, len(w.shares) == n
}
