package capacity

import (
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
)

// A KV flag sizes one engine: vLLM applies --num-gpu-blocks-override to every
// engine core (the API server's num_gpu_blocks is their sum), and SGLang
// applies --max-total-tokens to every data-parallel worker's pool. The
// record's KV total is a replica's, as the collector measures it, so the
// store files the flag times the ranks one pod runs. Filed as one engine's,
// a data-parallel pod was priced at one rank.
func TestFileScaleTarget_AKVFlagIsFiledForEveryRankOfThePod(t *testing.T) {
	for _, tc := range []struct {
		name       string
		params     EngineParams
		wantTokens int64
		wantBlocks int64
	}{
		{name: "vLLM, one rank",
			params:     EngineParams{Engine: inferenceengine.EngineVLLM, NumGpuBlocksOverride: 1000, BlockSize: 16},
			wantTokens: 16_000, wantBlocks: 1000},
		{name: "vLLM, four data-parallel ranks",
			params: EngineParams{Engine: inferenceengine.EngineVLLM, NumGpuBlocksOverride: 1000, BlockSize: 16,
				DataParallelSize: 4},
			wantTokens: 64_000, wantBlocks: 4000},
		{name: "vLLM, four ranks of which the pod runs two",
			params: EngineParams{Engine: inferenceengine.EngineVLLM, NumGpuBlocksOverride: 1000, BlockSize: 16,
				DataParallelSize: 4, DataParallelSizeLocal: 2},
			wantTokens: 32_000, wantBlocks: 2000},
		{name: "SGLang, one rank",
			params:     EngineParams{Engine: inferenceengine.EngineSGLang, TotalKvTokensOverride: 100_000},
			wantTokens: 100_000},
		{name: "SGLang, two data-parallel ranks",
			params:     EngineParams{Engine: inferenceengine.EngineSGLang, TotalKvTokensOverride: 100_000, DataParallelSize: 2},
			wantTokens: 200_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewStore()
			s.FileScaleTarget("ns", "m", "v", "H100", 8, tc.params, false, time.Now())
			rec := s.Get("ns", "m", "v")
			if rec == nil {
				t.Fatal("no record filed")
			}
			if rec.TotalKvCapacityTokens != tc.wantTokens {
				t.Errorf("TotalKvCapacityTokens = %d, want %d", rec.TotalKvCapacityTokens, tc.wantTokens)
			}
			if rec.NumGpuBlocks != tc.wantBlocks {
				t.Errorf("NumGpuBlocks = %d, want %d", rec.NumGpuBlocks, tc.wantBlocks)
			}
		})
	}
}
