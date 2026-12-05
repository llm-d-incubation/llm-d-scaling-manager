package whatif

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// Which resource a saturation event names (docs/proposals/shared-knee.md,
// "Which resource a saturation event names"). A saturation event, a queue
// standing at a replica, is one reading of the whole replica; the symptom
// that came with it names the resource. Reported only: no figure reads the
// name yet. The controller logs it beside its k2 reading, and the planner
// counts it over a recording; both read a row through SaturationSymptomsOf
// and name it through NameSaturation, so the two name an event alike.

// SaturationResource is the resource a saturation event names.
type SaturationResource string

// The resources a saturation event can name.
const (
	// SaturationStepCap is the batch and step budget: running at the step's
	// stated cap.
	SaturationStepCap SaturationResource = "batch and step budget"
	// SaturationGPUKV is the KV memory on the GPU: a capacity wait with
	// running under the cap, and the KV at the threshold or preempting.
	SaturationGPUKV SaturationResource = "GPU KV"
	// SaturationKVTransfer is the KV transfer link: loads in flight standing
	// while the bytes a second stop rising.
	SaturationKVTransfer SaturationResource = "KV transfer"
	// SaturationFlowControl is a router-held queue: the existing prefill or
	// decode flow-control onset caps the fleet's rate (RateForTTFT), not an
	// engine resource.
	SaturationFlowControl SaturationResource = "flow-control onset"
	// SaturationCompute is compute and latency: none of the above.
	SaturationCompute SaturationResource = "compute and latency"
)

// SaturationResources is every SaturationResource, in the order
// NameSaturation tries them, the last the one none of the others named.
var SaturationResources = []SaturationResource{
	SaturationStepCap, SaturationGPUKV, SaturationKVTransfer, SaturationFlowControl, SaturationCompute,
}

// SaturationSymptoms is what a replica showed in the window its saturation
// event was read in. Each reading has a presence bit: a symptom not read is
// not one that was absent, and NameSaturation lists it (NotRead).
type SaturationSymptoms struct {
	// Running is the sequences the replica runs, over every engine rank,
	// and StepCap the most a step admits there: the stated batch cap of a
	// rank times the ranks, 0 where none is stated.
	Running      float64
	RunningKnown bool
	StepCap      float64
	// CapacityWait is a request waiting for scheduling capacity (vLLM's
	// waiting reason "capacity": a slot, token budget or KV blocks).
	CapacityWait      bool
	CapacityWaitKnown bool
	// KVFill is the busiest rank's KV fill, and KVThreshold the policy's
	// kvCacheThreshold it is read against.
	KVFill      float64
	KVFillKnown bool
	KVThreshold float64
	// Preempting is preemptions in the window; preemptions are KV only.
	Preempting       bool
	PreemptionsKnown bool
	// TransferStanding is loads in flight standing while the bytes a second
	// stop rising (num_requests_kv_fetch_by_stage{stage="in_progress"}).
	// Neither caller reads that stage yet, so it is never known today.
	TransferStanding bool
	TransferKnown    bool
	// RouterHeld is the router's flow-control gate closed for the model.
	RouterHeld      bool
	RouterHeldKnown bool
}

// The symptoms NameSaturation lists as not read.
const (
	SymptomRunning      = "running"
	SymptomStepCap      = "step cap"
	SymptomCapacityWait = "capacity wait"
	SymptomKVFill       = "kv fill"
	SymptomPreemptions  = "preemptions"
	SymptomKVTransfer   = "kv loads in flight"
	SymptomRouterQueue  = "router queue"
)

// SaturationNamed is the resource an event names, and the symptoms that were
// not read, any of which might have named another.
type SaturationNamed struct {
	Resource SaturationResource
	NotRead  []string
}

// NameSaturation names the resource a saturation event names, in the
// proposal's order: running at the step cap first; then a capacity wait with
// the KV at the threshold or preemptions; then KV loads in flight standing;
// then a router-held queue; else compute and latency. The order matters
// because vLLM's capacity wait counts every wait for scheduling capacity, so
// on its own it does not name the KV: the step cap is checked before it.
func NameSaturation(s SaturationSymptoms) SaturationNamed {
	var out SaturationNamed
	notRead := func(known bool, name string) {
		if !known {
			out.NotRead = append(out.NotRead, name)
		}
	}
	notRead(s.RunningKnown, SymptomRunning)
	notRead(s.StepCap > 0, SymptomStepCap)
	notRead(s.CapacityWaitKnown, SymptomCapacityWait)
	notRead(s.KVFillKnown, SymptomKVFill)
	notRead(s.PreemptionsKnown, SymptomPreemptions)
	notRead(s.TransferKnown, SymptomKVTransfer)
	notRead(s.RouterHeldKnown, SymptomRouterQueue)
	kvFull := s.KVFillKnown && s.KVThreshold > 0 && s.KVFill >= s.KVThreshold
	switch {
	case s.RunningKnown && s.StepCap > 0 && s.Running >= s.StepCap:
		out.Resource = SaturationStepCap
	case s.CapacityWaitKnown && s.CapacityWait && (kvFull || (s.PreemptionsKnown && s.Preempting)):
		out.Resource = SaturationGPUKV
	case s.TransferKnown && s.TransferStanding:
		out.Resource = SaturationKVTransfer
	case s.RouterHeldKnown && s.RouterHeld:
		out.Resource = SaturationFlowControl
	default:
		out.Resource = SaturationCompute
	}
	return out
}

// SaturationSymptomsOf is a row's symptoms as both callers read them: rm's
// running sequences against stepCapPerRank (the stated batch cap of a rank,
// capacity.EngineParams.StatedBatchCap; 0 none) times its ranks, its
// capacity wait, its busiest rank's KV fill against kvThreshold, its
// preemptions, and the router's gate from pools (closed where a pool's
// effective saturation reads 1 or more). The KV loads in flight are not read.
func SaturationSymptomsOf(rm domain.ReplicaMetrics, stepCapPerRank int64, ranks int, kvThreshold float64,
	pools []domain.FlowControlPool) SaturationSymptoms {
	s := SaturationSymptoms{
		Running:           float64(rm.RunningRequests),
		RunningKnown:      rm.RunningRequestsKnown,
		CapacityWait:      rm.CapacityQueueLength > 0,
		CapacityWaitKnown: rm.CapacityQueueKnown,
		KVFill:            rm.BusiestRankKvUsage(),
		KVFillKnown:       rm.KvCacheUsageKnown,
		KVThreshold:       kvThreshold,
		Preempting:        rm.PreemptionRate > 0,
		PreemptionsKnown:  rm.PreemptionRateKnown,
	}
	if stepCapPerRank > 0 {
		s.StepCap = float64(stepCapPerRank) * float64(max(ranks, 1))
	}
	for _, p := range pools {
		if p.EffectiveSaturationKnown {
			s.RouterHeldKnown = true
			s.RouterHeld = s.RouterHeld || p.EffectiveSaturation >= 1
		}
	}
	return s
}

// SaturationEventOf reports whether a row is a saturation event by the queue
// test the controller's k2 reading starts from: a Ready replica whose
// busiest rank holds at least queueThreshold requests waiting. The
// controller names an event only where its k2 chain read one (a P1-obs
// reading, admitted or not); the planner, which replays no admission, reads
// this test.
func SaturationEventOf(rm domain.ReplicaMetrics, queueThreshold float64) bool {
	return rm.Ready && queueThreshold > 0 && float64(rm.BusiestRankQueue()) >= queueThreshold
}

// SaturationCount is how many saturation events named one resource.
type SaturationCount struct {
	Resource SaturationResource
	Events   int
}

// SaturationTally counts saturation events by the resource each named.
type SaturationTally map[SaturationResource]int

// Counts is t in SaturationResources' order, the resources no event named
// left out; nil for no event.
func (t SaturationTally) Counts() []SaturationCount {
	var out []SaturationCount
	for _, r := range SaturationResources {
		if n := t[r]; n > 0 {
			out = append(out, SaturationCount{Resource: r, Events: n})
		}
	}
	return out
}
