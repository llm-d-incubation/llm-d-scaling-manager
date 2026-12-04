package throughput

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The ITL line per token, not per step (issue
// llm-d-incubation/llm-d-scaling-manager#633).
//
// vLLM observes inter_token_latency once per request per engine step. With
// speculative decoding or MTP a step emits 1 + the accepted draft tokens, so
// the mean is the step time, about (1 + alpha) times the time per token that
// a generated-token rate counts. A line fitted on it priced a replica's token
// rate low by that factor, and the GPS check, which compares the line's token
// rate with the engine's generated tokens a second, read every speculating
// replica as a mismatch. The saturation and slo analyzers read their lines
// per token already (saturation's and slo's itl_per_token.go); this analyzer
// now reads its rows the same way, through domain.ReplicaMetrics.ITLPerToken,
// before the line, the pinned fit or the GPS check takes them.
//
// A replica whose flags speculate with no accepted-drafts counter read, or
// one that read more accepted drafts than a step proposes, offers no ITL
// reading: a step time of unknown length is not a time per token. Its row
// still counts toward the shape and the supply.
//
// A bug fix, so there is no switch. This analyzer's line is not in the
// learned-state snapshot: its windows start empty after a restart, so no
// state learned in step time is restored into the per-token line, and there
// is no unit to mark (saturation's markITLPerToken marks the saturation
// analyzer's entries).
//
// A LeaderWorkerSet group whose Pods each run an engine is one row here, the
// collector's merge of its engines (collector.collapseToGroups): its mean
// fill against its mean ITL. The line does not read the engines one by one
// (domain.EngineRows), so the ranks of an expert-parallel group, which step
// together, are not each paired with the group's shared step time.

// perTokenRows is rows with each ITL read per generated token under step,
// how the rows' engine reports its ITL (domain.ReplicaMetrics.ITLPerToken).
// The rows are one variant's. rows itself where none changes, else a copy:
// the input is shared with the rest of the cycle.
func perTokenRows(rows []domain.ReplicaMetrics, step domain.ITLStep) []domain.ReplicaMetrics {
	var out []domain.ReplicaMetrics
	for i, rm := range rows {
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
