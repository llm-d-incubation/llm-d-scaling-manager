package learnreplay

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// engineGroupBelow is one cycle of two decode replicas, each a
// LeaderWorkerSet group whose four Pods each run an engine below the band:
// every engine of "g-a" runs a sequences at itlA, every engine of "g-b"
// runs b at itlB.
func engineGroupBelow(a, b int, itlA, itlB float64) domain.AnalyzerInput {
	group := func(pod string, n int, itlSec float64) domain.ReplicaMetrics {
		engines := make([]domain.EngineReading, 4)
		for i := range engines {
			name := pod
			if i > 0 {
				name = pod + "-" + string(rune('0'+i))
			}
			engines[i] = domain.EngineReading{PodName: name, EngineRanks: 1, KvUsageMean: 0.05, KvUsageMeanKnown: true,
				AvgITL: itlSec, AvgITLKnown: true, RunningRequests: n, RunningRequestsKnown: true}
		}
		return domain.ReplicaMetrics{PodName: pod, VariantName: "dec", Ready: true, EngineRanks: 4,
			KvUsageMean: 0.05, KvUsageMeanKnown: true, AvgITL: itlSec, AvgITLKnown: true,
			RunningRequests: 4 * n, RunningRequestsKnown: true, GroupEngines: engines}
	}
	return domain.AnalyzerInput{
		Config:         &config.ScalingPolicy{},
		VariantStates:  []domain.VariantReplicaState{{VariantName: "dec", Role: "decode"}},
		ReplicaMetrics: []domain.ReplicaMetrics{group("g-a", a, itlA), group("g-b", b, itlB)},
	}
}

// The floor by count is read at a replica's sequences (whatif.Decode prices
// it at whatif.CappedSequences over the replica's whole KV capacity), so a
// group's engines are kept at their replica's: four engines at 4 sequences
// each are a replica at 16. Kept at the engine's own 4, the floor held
// above 10 sequences a replica, where a fleet of four-engine replicas
// runs, and priced decode at the slowest reading for every decode count.
func TestLineSamples_AGroupsFloorIsKeptAtItsReplicasSequences(t *testing.T) {
	l := noteCycles(lineT0, repeated(30, engineGroupBelow(4, 40, 0.010, 0.020))...)
	least, byCount := l.belowBandLeastSequences("dec")
	assert.InDelta(t, 16, least, 1e-12, "the fewest sequences a replica ran: 4 engines at 4")
	assert.InDelta(t, 160, l.belowBandMostSequences("dec"), 1e-12, "the most: 4 engines at 40")
	assert.InDelta(t, 0.010/144, byCount.A, 1e-12, "the slope through (16, 10 ms) and (160, 20 ms)")
	assert.InDelta(t, 0.010-16*0.010/144, byCount.B, 1e-12)
}
