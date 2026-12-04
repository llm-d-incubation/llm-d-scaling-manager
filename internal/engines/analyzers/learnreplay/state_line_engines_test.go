package learnreplay

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// groupInput is one cycle of one LeaderWorkerSet group whose two Pods each
// run an engine: one at fill 0.35, one at 0.65. The merged row is their mean,
// 0.5, as the collector writes it.
func groupInput() domain.AnalyzerInput {
	engine := func(pod string, k float64) domain.EngineReading {
		return domain.EngineReading{PodName: pod, KvUsageMean: k, KvUsageMeanKnown: true,
			GenerationTokenRate: 100, GenerationTokenRateKnown: true}
	}
	return domain.AnalyzerInput{Config: &config.ScalingPolicy{}, ReplicaMetrics: []domain.ReplicaMetrics{{
		PodName: "g-0", VariantName: "v", Ready: true, KvUsageMean: 0.5, KvUsageMeanKnown: true,
		GenerationTokenRate: 200, GenerationTokenRateKnown: true, AvgInputTokens: 1000, AvgOutputTokens: 100,
		GroupEngines: []domain.EngineReading{engine("g-0", 0.35), engine("g-0-1", 0.65)},
	}}}
}

// The planner's line state reads an LWS group's engines one by one, as the
// analyzer's ITL tracker and band floor read them (domain.EngineRows): two
// rows a cycle at the engines' own fills, and the highest fill is the busier
// engine's. Read off the merged row it was one row at the mean, 0.5.
func TestLineSamples_AGroupIsReadEngineByEngine(t *testing.T) {
	l := noteCycles(lineT0, repeated(9, groupInput())...)
	rows := l.rows("v")
	require.Len(t, rows, 18, "two engines, nine cycles")
	fills := map[float64]int{}
	for _, r := range rows {
		fills[r.K]++
	}
	assert.Equal(t, map[float64]int{0.35: 9, 0.65: 9}, fills)
	assert.Equal(t, 0.65, l.maxFill["v"])
	assert.Len(t, l.fit["v"], 2, "the off-ramp row of each engine")
}
