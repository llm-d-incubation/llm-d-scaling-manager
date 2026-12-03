package slo

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// perTokenRows is rows with variant's ITL read per generated token
// (domain.ReplicaMetrics.ITLPerToken) under params, the engine flags the
// variant runs; other variants' rows as they are. rows itself where none
// changes, else a copy: the input is shared with the rest of the cycle.
//
// vLLM observes inter_token_latency once per engine step, and a step that
// speculates emits 1 + the accepted draft tokens: the ITL is the step time.
// The TPOT this analyzer prices against a target, and the router measures,
// is per token, as the saturation analyzer's line and the planner's are
// (saturation.SwitchITLPerToken). Read per step, the line priced every TPOT
// on a speculating fleet high by that factor (2.83 tokens a step, 1.83
// of them accepted drafts, on a client day's fleets: a 33 ms intercept
// against a 13 ms router TPOT), its published
// predictions with it, and the online learner's batch line and engine mean
// alike. A replica whose flags speculate with no counter read, or a counter
// over what a step accepts, offers no reading.
func perTokenRows(rows []domain.ReplicaMetrics, variant string, params *capacity.EngineParams) []domain.ReplicaMetrics {
	step := params.ITLStep()
	var out []domain.ReplicaMetrics
	for i, rm := range rows {
		if rm.VariantName != variant {
			continue
		}
		read, _ := rm.ITLPerToken(step)
		if read.AvgITL == rm.AvgITL && read.AvgITLKnown == rm.AvgITLKnown {
			continue
		}
		if out == nil {
			out = make([]domain.ReplicaMetrics, len(rows))
			copy(out, rows)
		}
		out[i] = read
	}
	if out == nil {
		return rows
	}
	return out
}
