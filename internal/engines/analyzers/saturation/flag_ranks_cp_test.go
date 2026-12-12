package saturation

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// A decode pod of TP 1 x DP 4 with prefill context parallelism of 2 runs on
// 8 GPUs, as vLLM composes its world size, and holds 4 data-parallel ranks.
// The parent left context parallelism out of the GPU count, read the 8 GPUs
// as a layout the flags do not describe, and priced the pod as one rank.
func TestFlagRanks_CountsContextParallelGPUs(t *testing.T) {
	p := &capacity.EngineParams{Engine: inferenceengine.EngineVLLM, TensorParallelSize: 1, PipelineParallelSize: 1,
		DataParallelSize: 4, PrefillContextParallelSize: 2}
	assert.Equal(t, int64(4), flagRanks("decode", p, 0, 8), "TP 1 x PCP 2 x DP 4 is 8 GPUs, 4 ranks")
	assert.Equal(t, int64(1), flagRanks("decode", p, 0, 4), "4 GPUs is not the layout the flags describe")
	p.PrefillContextParallelSize = 0
	assert.Equal(t, int64(4), flagRanks("decode", p, 0, 4), "no context parallelism: TP 1 x DP 4")
}
