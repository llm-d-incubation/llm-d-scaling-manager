package whatif

import (
	"slices"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// every is a symptom set with each symptom read and absent: running under a
// cap of 64, no capacity wait, KV under the threshold, no preemption, no
// transfer standing, the router's gate open.
func every() SaturationSymptoms {
	return SaturationSymptoms{
		Running: 10, RunningKnown: true, StepCap: 64,
		CapacityWaitKnown: true,
		KVFill:            0.5, KVFillKnown: true, KVThreshold: 0.8,
		PreemptionsKnown: true,
		TransferKnown:    true,
		RouterHeldKnown:  true,
	}
}

// Each row of the proposal's table names its resource, and the order is the
// table's: the step cap before the KV, because a capacity wait counts a wait
// for a slot too.
func TestNameSaturation_TheTable(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*SaturationSymptoms)
		want SaturationResource
	}{
		{"nothing", func(*SaturationSymptoms) {}, SaturationCompute},
		{"at the step cap", func(s *SaturationSymptoms) { s.Running = 64 }, SaturationStepCap},
		{"step cap beats KV", func(s *SaturationSymptoms) {
			s.Running, s.CapacityWait, s.KVFill, s.Preempting = 64, true, 0.95, true
		}, SaturationStepCap},
		{"capacity wait at the KV threshold", func(s *SaturationSymptoms) { s.CapacityWait, s.KVFill = true, 0.8 }, SaturationGPUKV},
		{"capacity wait with preemptions", func(s *SaturationSymptoms) { s.CapacityWait, s.Preempting = true, true }, SaturationGPUKV},
		{"capacity wait alone names nothing", func(s *SaturationSymptoms) { s.CapacityWait = true }, SaturationCompute},
		{"preemptions without a capacity wait", func(s *SaturationSymptoms) { s.Preempting = true }, SaturationCompute},
		{"KV full without a capacity wait", func(s *SaturationSymptoms) { s.KVFill = 0.99 }, SaturationCompute},
		{"transfer standing", func(s *SaturationSymptoms) { s.TransferStanding = true }, SaturationKVTransfer},
		{"KV beats transfer", func(s *SaturationSymptoms) { s.TransferStanding, s.CapacityWait, s.Preempting = true, true, true }, SaturationGPUKV},
		{"router held", func(s *SaturationSymptoms) { s.RouterHeld = true }, SaturationFlowControl},
		{"transfer beats router", func(s *SaturationSymptoms) { s.RouterHeld, s.TransferStanding = true, true }, SaturationKVTransfer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := every()
			tc.set(&s)
			got := NameSaturation(s)
			if got.Resource != tc.want {
				t.Errorf("named %q, want %q", got.Resource, tc.want)
			}
			if len(got.NotRead) != 0 {
				t.Errorf("not read %v with every symptom read", got.NotRead)
			}
		})
	}
}

// A symptom not read never names its resource, and is listed: running past a
// cap that is not stated is not the step cap, and a present value behind a
// false presence bit is not read.
func TestNameSaturation_UnreadNamesNothing(t *testing.T) {
	s := every()
	s.Running, s.StepCap = 500, 0
	if got := NameSaturation(s); got.Resource != SaturationCompute || !slices.Equal(got.NotRead, []string{SymptomStepCap}) {
		t.Errorf("no stated cap: %+v, want compute with the step cap not read", got)
	}
	s = every()
	s.CapacityWait, s.CapacityWaitKnown, s.Preempting = true, false, true
	if got := NameSaturation(s); got.Resource != SaturationCompute || !slices.Contains(got.NotRead, SymptomCapacityWait) {
		t.Errorf("capacity wait not read: %+v, want compute", got)
	}
	s = every()
	s.RouterHeld, s.RouterHeldKnown = true, false
	if got := NameSaturation(s); got.Resource != SaturationCompute {
		t.Errorf("router not read: %+v, want compute", got)
	}
	if got := NameSaturation(SaturationSymptoms{}); len(got.NotRead) != 7 || got.Resource != SaturationCompute {
		t.Errorf("nothing read: %+v, want compute with all seven not read", got)
	}
}

// SaturationSymptomsOf reads a row as both callers do: running against the
// stated cap times the ranks, the busiest rank's fill, the router's gate
// closed at a score of 1.
func TestSaturationSymptomsOf(t *testing.T) {
	rm := domain.ReplicaMetrics{
		RunningRequests: 128, RunningRequestsKnown: true,
		CapacityQueueLength: 3, CapacityQueueKnown: true,
		KvCacheUsage: 0.9, KvCacheUsageKnown: true,
		PreemptionRate: 0.2, PreemptionRateKnown: true,
	}
	s := SaturationSymptomsOf(rm, 64, 2, 0.85, []domain.FlowControlPool{{EffectiveSaturation: 0.4, EffectiveSaturationKnown: true}})
	if s.StepCap != 128 || !s.CapacityWait || !s.Preempting || s.KVFill != rm.BusiestRankKvUsage() || s.RouterHeld || !s.RouterHeldKnown {
		t.Errorf("symptoms %+v", s)
	}
	if got := NameSaturation(s).Resource; got != SaturationStepCap {
		t.Errorf("128 running at 2 x 64: %q, want the step cap", got)
	}
	if NameSaturation(SaturationSymptomsOf(rm, 64, 3, 0.85, nil)).Resource != SaturationGPUKV {
		t.Error("128 running under 3 x 64, capacity wait and preempting: want GPU KV")
	}
	held := SaturationSymptomsOf(domain.ReplicaMetrics{}, 0, 1, 0.85,
		[]domain.FlowControlPool{{}, {EffectiveSaturation: 1, EffectiveSaturationKnown: true}})
	if !held.RouterHeld || held.StepCap != 0 {
		t.Errorf("a pool at 1 holds: %+v", held)
	}
}

// An event is a Ready row whose busiest rank's queue reaches the threshold.
func TestSaturationEventOf(t *testing.T) {
	rm := domain.ReplicaMetrics{Ready: true, QueueLength: 5}
	if !SaturationEventOf(rm, 5) || SaturationEventOf(rm, 6) || SaturationEventOf(rm, 0) {
		t.Error("queue 5: an event at threshold 5 only")
	}
	rm.Ready = false
	if SaturationEventOf(rm, 5) {
		t.Error("a row that is not Ready is no event")
	}
}

// Counts is the table's order, resources with no event left out.
func TestSaturationTally_Counts(t *testing.T) {
	got := SaturationTally{SaturationCompute: 2, SaturationGPUKV: 3, SaturationStepCap: 0}.Counts()
	want := []SaturationCount{{SaturationGPUKV, 3}, {SaturationCompute, 2}}
	if !slices.Equal(got, want) {
		t.Errorf("counts %v, want %v", got, want)
	}
	if SaturationTally(nil).Counts() != nil {
		t.Error("no events: want nil")
	}
}
