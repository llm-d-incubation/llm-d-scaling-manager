package saturation

import (
	"strings"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// capacityBound is the k1/k2 minimum as it was written before
// whatif.LeastOf: k1, replaced by k2 only where k2 is under it, so k1 names a
// tie. Every source gives the same figure and bound: the source is reported,
// never compared.
func TestCapacityBound_IsTheMinimumItReplaced(t *testing.T) {
	sources := []capacity.K2Source{capacity.K2SrcObserved, capacity.K2SrcHistorical, capacity.K2SrcDerived,
		capacity.K2SrcFallback, capacity.K2SrcBorrowed, capacity.K2SrcUnadmitted, capacity.K2SrcPrior, 0}
	for _, src := range sources {
		for _, tc := range []struct{ k1, k2 int64 }{{1000, 999}, {1000, 1000}, {1000, 1001}, {0, 0}, {0, 5}, {7, 0}, {1 << 40, 1<<40 - 1}} {
			want, wantBy := tc.k1, boundK1Memory
			if tc.k2 < tc.k1 {
				want, wantBy = tc.k2, boundK2Compute
			}
			got, by := capacityBound(tc.k1, tc.k2, src)
			if got != want || by != wantBy {
				t.Errorf("%s k1 %d k2 %d: %d by %s, want %d by %s", src, tc.k1, tc.k2, got, by, want, wantBy)
			}
		}
	}
}

// k2's source in the shared minimum's terms: a sibling's or an old engine's
// reading is a lower bound, so a k2 priced from one is "at least".
func TestCapacityLimits_SourceOfK2(t *testing.T) {
	for src, want := range map[capacity.K2Source]whatif.LimitSource{
		capacity.K2SrcObserved: whatif.LimitMeasured, capacity.K2SrcHistorical: whatif.LimitMeasured,
		capacity.K2SrcUnadmitted: whatif.LimitMeasured, capacity.K2SrcDerived: whatif.LimitDerived,
		capacity.K2SrcFallback: whatif.LimitStated, capacity.K2SrcBorrowed: whatif.LimitLowerBound,
		capacity.K2SrcPrior: whatif.LimitLowerBound,
	} {
		m := capacityLimits(1000, 400, src)
		if m.By != boundK2Compute || m.Source != want || m.AtLeast != (want == whatif.LimitLowerBound) {
			t.Errorf("%s: %+v, want k2 from %s", src, m, want)
		}
		if m.RunnerUp == nil || m.RunnerUp.By != boundK1Memory {
			t.Errorf("%s: runner-up %+v, want k1", src, m.RunnerUp)
		}
	}
}

// A replica names a resource only where it read a saturation event this
// cycle, and the summary entry carries it last.
func TestSaturationNamed_OnlyOnAnEvent(t *testing.T) {
	rm := domain.ReplicaMetrics{RunningRequests: 64, RunningRequestsKnown: true}
	params := &capacity.EngineParams{DeclaredBatchCap: 64}
	if got := saturationNamed(capacity.ReplicaCapacity{K2Priority: capacity.K2SrcDerived}, rm, params, 1, 0.8, nil); got != "" {
		t.Errorf("no event: named %q", got)
	}
	for _, rc := range []capacity.ReplicaCapacity{
		{K2Priority: capacity.K2SrcObserved}, {K2Priority: capacity.K2SrcUnadmitted},
		{K2Priority: capacity.K2SrcHistorical, K2NotRecorded: "P1-obs-unconfirmed"},
	} {
		if got := saturationNamed(rc, rm, params, 1, 0.8, nil); got != whatif.SaturationStepCap {
			t.Errorf("%+v at the stated cap: named %q, want the step cap", rc, got)
		}
	}
	entry := replicaSummary(capacity.ReplicaCapacity{PodName: "p", EffectiveCapacity: 10, MemoryBoundCapacity: 10,
		ComputeBoundCapacity: 20, K2Priority: capacity.K2SrcObserved, SaturationNamed: string(whatif.SaturationGPUKV)}, "")
	if entry != "p=10/k1/P1-obs/sat:GPU KV" {
		t.Errorf("summary entry %q", entry)
	}
	if e := replicaSummary(capacity.ReplicaCapacity{PodName: "p", EffectiveCapacity: 10, MemoryBoundCapacity: 10,
		ComputeBoundCapacity: 10}, ""); strings.Contains(e, "sat:") || !strings.Contains(e, "/k1/") {
		t.Errorf("a tie names k1 and no event names nothing: %q", e)
	}
}
