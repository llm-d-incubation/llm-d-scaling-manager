package saturation

import (
	"math"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// SwitchDecodeDemandAtRunning is the replay switch that charges a decode
// replica the sequences it runs, each at its mean context, where that is
// less than the resident KV it is charged as shipped.
//
// The resident charge as shipped is the collector's one-minute peak of the
// replica's busiest engine rank, scaled by its ranks (TokensInUse). On a
// data-parallel decode replica running two sequences a rank, with prompts
// as spread as a production P/D fleet's, the busiest rank holds far more
// than its share: replayed on a recorded hour of one, a replica running 8
// sequences was charged 1.73M tokens, 216k a sequence against a mean prompt
// of 69.8k, and decode was sized at 9 to 15 replicas early in the hour where
// the planner, which sizes the rate a TPOT target holds, asks for 4 or 5.
//
// On, a decode replica that reads its running sequences
// (RunningRequestsKnown) and a mean prompt is charged
// min(shipped, running x (AvgInputTokens + AvgOutputTokens / 2)): the KV
// those sequences hold halfway through their output, the context the derived
// k2 charges a concurrent sequence at (estimateCapacityAtCapSpread, with no
// spread). It never charges more
// than as shipped, so it can only lower decode's need. Its queue's charge,
// k2, the saturation tests and the idle-room guard keep the peak.
//
// Off from the constructor and in the planner (learnreplay.PlannerSwitches)
// until it is scored on the client days: it lowers decode on any fleet whose
// busiest rank holds more than its share, and nothing here prices TPOT where
// the variant has no ITL line.
const SwitchDecodeDemandAtRunning = "decode-demand-at-running"

// decodeRunningDemand is the resident KV SwitchDecodeDemandAtRunning charges
// rm, a decode replica charged as shipped with charged: its running sequences at
// their mean context, held to at most charged. charged stands where the
// running count or the mean prompt was not read.
func decodeRunningDemand(rm domain.ReplicaMetrics, charged int64) int64 {
	if !rm.RunningRequestsKnown || rm.RunningRequests < 0 || !finitePositive(rm.AvgInputTokens) {
		return charged
	}
	out := max(rm.AvgOutputTokens, 0)
	if math.IsInf(out, 0) || math.IsNaN(out) {
		out = 0
	}
	return min(charged, int64(math.Round(float64(rm.RunningRequests)*(rm.AvgInputTokens+out/2))))
}
