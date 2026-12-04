package whatifapi

import (
	"fmt"
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The measured TTFT's source behind a coordinator (domain.RouterLatency
// TTFTSource): a day plan's bucket says it with a flag, and the inputs and a
// backtest with an assumed line. A source read from one router says
// nothing, as before.
const (
	// FlagTTFTCombinedFromPhases is a bucket whose measured TTFT was
	// combined from a coordinator's prefill and decode phases, the two taken
	// as independent (domain.TTFTSourceCombinedPhases).
	FlagTTFTCombinedFromPhases = "TTFTCombinedFromPhases"
	// FlagTTFTDecodePhaseOnly is a bucket whose measured TTFT is the decode
	// phase's alone behind a coordinator: it reads low by the prefill phase
	// (domain.TTFTSourceDecodePhase).
	FlagTTFTDecodePhaseOnly = "TTFTDecodePhaseOnly"
)

// ttftSourceFlag is the flag a measured TTFT from l carries, "" for none.
func ttftSourceFlag(l LatencySample) string {
	if l.Router == nil {
		return ""
	}
	switch l.Router.TTFTSource {
	case domain.TTFTSourceCombinedPhases:
		return FlagTTFTCombinedFromPhases
	case domain.TTFTSourceDecodePhase:
		return FlagTTFTDecodePhaseOnly
	}
	return ""
}

// ttftSourceLines is the assumed lines latency's TTFT sources call for: one
// per source other than a router's own, with how many of the readings it
// held, in the order first read. None for a source read from one router.
func ttftSourceLines(latency []LatencySample) []string {
	counts := map[string]int{}
	var order []string
	total := 0
	for _, l := range latency {
		if l.Router == nil || len(l.Router.TTFTBuckets) == 0 {
			continue
		}
		total++
		s := l.Router.TTFTSource
		if s == "" || s == domain.TTFTSourceCoordinator {
			continue
		}
		if counts[s] == 0 {
			order = append(order, s)
		}
		counts[s]++
	}
	out := make([]string, 0, len(order))
	for _, s := range order {
		out = append(out, fmt.Sprintf("measured TTFT %s (%d of %d readings)", domain.TTFTSourceWords(s), counts[s], total))
	}
	return out
}

// withTTFTSourceLines is assumed with latency's TTFT source lines added,
// each once.
func withTTFTSourceLines(assumed []string, latency []LatencySample) []string {
	for _, line := range ttftSourceLines(latency) {
		if !slices.Contains(assumed, line) {
			assumed = append(assumed, line)
		}
	}
	return assumed
}
