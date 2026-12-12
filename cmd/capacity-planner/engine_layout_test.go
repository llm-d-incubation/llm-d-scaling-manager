package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// The Inputs engine block names how the engine's flags lay a replica out:
// speculative decoding with its source, the parallel sizes and the GPUs they
// compose, the KV cache's dtype, the batch cap with its source, and the flags
// read and mapped to nothing. The parent's block had none of them, so an
// engine whose speculative k was mispriced, or whose context parallelism was
// dropped, showed nothing to catch it by.
func TestEngineInfo_NamesTheLayout(t *testing.T) {
	decode := capacity.EngineParams{TensorParallelSize: 1, DataParallelSize: 1, PipelineParallelSize: 1, MaxNumSeqs: 256, KvCacheDtype: "auto"}
	decode.Engine = inferenceengine.EngineVLLM
	decode.SpeculativeConfig = `{"method":"mtp","num_speculative_tokens":3}`
	decode.TensorParallelSize, decode.DataParallelSize = 8, 4
	decode.DecodeContextParallelSize, decode.DCPCommBackend = 8, "ag_rs"
	decode.KvCacheDtype = "fp8"
	decode.MaxNumSeqs, decode.MaxNumSeqsSet = 64, true
	decode.Ignored = []string{"port"}
	info := engineInfo(&learnreplay.VariantState{Variant: "d", Params: &decode})
	require.NotNil(t, info)
	require.NotNil(t, info.Layout, "the engine block names the layout")
	assert.Equal(t, whatifapi.EngineLayout{SpeculativeTokens: 3, SpeculativeSource: engineSetByFlag,
		TensorParallel: 8, DataParallel: 4, PipelineParallel: 1, PrefillContextParallel: 1, DecodeContextParallel: 8,
		DCPCommBackend: "ag_rs", GPUs: 32, KVCacheDtype: "fp8", MaxNumSeqs: 64, MaxNumSeqsSource: engineSetByFlag,
		Ignored: []string{"port"}}, *info.Layout)

	prefill := capacity.EngineParams{Engine: inferenceengine.EngineVLLM, TensorParallelSize: 1, PipelineParallelSize: 1, MaxNumSeqs: 256, KvCacheDtype: "auto"}
	prefill.DataParallelSize, prefill.PrefillContextParallelSize = 4, 8
	l := engineInfo(&learnreplay.VariantState{Variant: "p", Params: &prefill}).Layout
	require.NotNil(t, l)
	assert.Equal(t, 32, l.GPUs, "TP 1 x PCP 8 x DP 4")
	assert.Equal(t, 0, l.SpeculativeTokens)
	assert.Equal(t, "not stated", l.SpeculativeSource)
	assert.Equal(t, engineDefault, l.MaxNumSeqsSource, "max-num-seqs not stated: the default")
}
