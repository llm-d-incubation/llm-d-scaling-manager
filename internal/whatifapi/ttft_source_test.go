package whatifapi

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// TestTTFTSourceLines pins what a source says of its measured TTFT: nothing
// from one router or a coordinator's own TTFT, an assumed line per other
// source with its share of the readings, and a bucket flag per reading.
func TestTTFTSourceLines(t *testing.T) {
	read := func(source string) LatencySample {
		return LatencySample{Router: &domain.RouterLatency{TTFTSource: source,
			TTFTBuckets: []domain.LatencyBucket{{UpperBound: math.Inf(1), Rate: 1}}}}
	}
	assert.Empty(t, ttftSourceLines([]LatencySample{read(""), read(""), {}}), "one router: as before")
	assert.Empty(t, ttftSourceLines([]LatencySample{read(domain.TTFTSourceCoordinator)}), "the coordinator's own: exact")

	lines := ttftSourceLines([]LatencySample{read(domain.TTFTSourceCombinedPhases), read(""),
		read(domain.TTFTSourceCombinedPhases), read(domain.TTFTSourceDecodePhase)})
	assert.Equal(t, []string{
		"measured TTFT combined from the coordinator's prefill and decode phases, taken as independent (2 of 4 readings)",
		"measured TTFT the decode phase alone behind a coordinator: reads low by the prefill phase (1 of 4 readings)",
	}, lines)
	assert.Equal(t, lines, withTTFTSourceLines(withTTFTSourceLines(nil, []LatencySample{read(domain.TTFTSourceCombinedPhases),
		read(""), read(domain.TTFTSourceCombinedPhases), read(domain.TTFTSourceDecodePhase)}), []LatencySample{
		read(domain.TTFTSourceCombinedPhases), read(""), read(domain.TTFTSourceCombinedPhases), read(domain.TTFTSourceDecodePhase)}),
		"each line once")

	assert.Equal(t, FlagTTFTCombinedFromPhases, ttftSourceFlag(read(domain.TTFTSourceCombinedPhases)))
	assert.Equal(t, FlagTTFTDecodePhaseOnly, ttftSourceFlag(read(domain.TTFTSourceDecodePhase)))
	assert.Empty(t, ttftSourceFlag(read("")))
	assert.Empty(t, ttftSourceFlag(read(domain.TTFTSourceCoordinator)))
	assert.Empty(t, ttftSourceFlag(LatencySample{}))
}
