package slo

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// decodeServedShareMin is the least share of the arrivals the decode rows
// must serve at the cycle for its rate to count as served stably, the
// planner's servedShareMin.
const decodeServedShareMin = 0.98

// decodeServed is the decode rate the fleet serves stably at the cycle, as
// the planner holds a bucket's (whatifapi bucketServedRate): the decode
// line's knee is held to at least it (whatif.Decode.Served), so a rate
// the replicas carry is not priced Saturated and every prefill count
// refused with it. Stably is a mean TPOT target the router's mean TPOT
// meets, the serving rows of the decode variant, together at least
// decodeServedShareMin of the arrivals, and none preempting a sequence (a
// measured zero). A percentile TPOT target is not judged on the mean, so it
// holds none. The zero ServedRate otherwise.
func decodeServed(input domain.AnalyzerInput, cfg *config.SLOPolicy, router *domain.RouterLatency, rows []domain.ReplicaMetrics, replicas int) whatif.ServedRate {
	if cfg == nil || cfg.TPOT == nil || cfg.TPOT.Percentile != 0 || router == nil || !(router.TPOTCountRate > 0) ||
		replicas < 1 || len(rows) == 0 || !(input.ArrivalRate > 0) || !whatif.Finite(input.ArrivalRate) {
		return whatif.ServedRate{}
	}
	target := cfg.TPOT.Target.Seconds()
	mean := router.TPOTSumRate / router.TPOTCountRate
	if !(target > 0) || !whatif.Finite(mean) || !(mean > 0) || mean > target {
		return whatif.ServedRate{}
	}
	served := 0.0
	for _, rm := range rows {
		if !rm.PreemptionRateKnown || rm.PreemptionRate != 0 || !rm.RequestRateKnown || !whatif.Finite(rm.RequestRate) {
			return whatif.ServedRate{}
		}
		served += rm.RequestRate
	}
	if !(served >= decodeServedShareMin*input.ArrivalRate) {
		return whatif.ServedRate{}
	}
	return whatif.ServedRate{Replicas: replicas, Rate: input.ArrivalRate}
}
