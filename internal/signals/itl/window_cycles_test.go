package itl

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// largeFleet is pods replicas of variant "v", every one at fill k on line.
func largeFleet(pods int, k float64, line Model, start time.Time) []domain.ReplicaMetrics {
	out := make([]domain.ReplicaMetrics, 0, pods)
	for i := range pods {
		out = append(out, domain.ReplicaMetrics{PodName: fmt.Sprintf("decode-%02d", i), VariantName: "v", Ready: true,
			ReadySince: start.Add(-time.Hour), KvCacheUsage: k, KvUsageInstant: k, AvgITL: line.ITLAt(k)})
	}
	return out
}

// Issue llm-d-incubation/llm-d-scaling-manager#617: a fleet of 44 engine rows
// a cycle steps from one load level to another, each level held long enough
// to be steady. The two levels give the spread a full fit needs, so the key
// learns its own B. Bounded at 20 readings, the window held 20 rows of the
// latest cycle, all at one fill: it never had the spread, and B stayed the
// default on every cycle. A one-replica fleet stepping the same way is the
// control: its 20 readings always were 20 cycles.
func TestTracker_ALargeFleetsWindowSpansCycles(t *testing.T) {
	truth := Model{A: 0.05, B: 0.009}
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, pods := range []int{1, 44} {
		t.Run(fmt.Sprintf("%d pods", pods), func(t *testing.T) {
			tr := NewTracker()
			now := start
			var r Reading
			ols := 0
			for c := range 30 {
				k := 0.30
				if c >= 12 {
					k = 0.65
				}
				r = tr.Observe("k", "v", largeFleet(pods, k, truth, start), Admission{}, now)
				if r.Tier == TierOLS {
					ols++
				}
				now = now.Add(15 * time.Second)
			}
			if ols == 0 {
				t.Fatalf("no full fit in 30 cycles across two steady levels: last %q, held %d, steady %d, spread %.2f",
					r.Tier, r.Held, r.SteadyHeld, r.SteadySpread)
			}
			b, ok := tr.Baseline("k")
			if !ok || math.Abs(b-truth.B) > 1e-9 {
				t.Errorf("learned B %v (stored %v), want %v", b, ok, truth.B)
			}
			// The window is a time series: the bootstrap resamples it by
			// cycle (internal/signals/whatif), so it needs more than one.
			cycles := map[time.Time]bool{}
			for _, o := range tr.Readings("k").All {
				cycles[o.Timestamp] = true
			}
			if len(cycles) < 20 {
				t.Errorf("the window spans %d cycles, want 20", len(cycles))
			}
		})
	}
}
