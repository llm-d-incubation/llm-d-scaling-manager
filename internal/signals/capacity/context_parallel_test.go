package capacity

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A prefill engine run as TP 1 x DP 4 with prefill and decode context
// parallelism of 8 spans 32 GPUs, as vLLM composes its world size
// (vllm/config/parallel.py: pipeline x tensor x prefill-context parallel,
// times data parallel); decode context parallelism adds no rank. The sizes
// and the DCP backend are read, recorded in MemoryLayout so they are hashed
// and compared, and leave the parse complete. The parent dropped all three
// flags: the engine read 4 GPUs, and a CP change hashed alike.
func TestContextParallel_IsReadIntoTheWorldSizeAndTheIdentity(t *testing.T) {
	const base = "vllm serve m --tensor-parallel-size 1 --data-parallel-size 4 --enable-expert-parallel"
	cp := parseVLLMScript(base + " --prefill-context-parallel-size 8 --decode-context-parallel-size 8 --dcp-comm-backend ag_rs")
	plain := parseVLLMScript(base)

	assert.Equal(t, 8, cp.PrefillContextParallelSize)
	assert.Equal(t, 8, cp.DecodeContextParallelSize)
	assert.Equal(t, "ag_rs", cp.DCPCommBackend)
	assert.Equal(t, 8, cp.WorldSize(), "TP 1 x PCP 8: DCP reuses those ranks")
	assert.Equal(t, 32, cp.GroupGPUs(), "TP 1 x PCP 8 x DP 4")
	assert.Equal(t, 4, plain.GroupGPUs(), "TP 1 x DP 4 with no context parallelism")
	assert.True(t, cp.Complete(), "every flag read: %v", cp.Unresolved)
	assert.Empty(t, cp.SharingUnresolved)
	assert.Empty(t, cp.Ignored, "no flag dropped")
	assert.Contains(t, cp.MemoryLayout, "prefill_context_parallel_size=8")
	assert.Contains(t, cp.MemoryLayout, "decode_context_parallel_size=8")
	assert.Contains(t, cp.MemoryLayout, "dcp_comm_backend=ag_rs")
	assert.True(t, KnownMemoryLayout(cp.MemoryLayout), cp.MemoryLayout)

	assert.NotEqual(t, plain.Fingerprint(), cp.Fingerprint(), "a CP change does not share learned state")
	assert.False(t, cp.IsCapacityCompatible(&plain), "nor capacity")

	t.Run("the short aliases read the same", func(t *testing.T) {
		short := parseVLLMScript(base + " -pcp 8 -dcp 8 --dcp-comm-backend ag_rs")
		assert.Equal(t, cp.Fingerprint(), short.Fingerprint())
		assert.Equal(t, 32, short.GroupGPUs())
	})
	t.Run("a stated 1 hashes as the flag left out", func(t *testing.T) {
		one := parseVLLMScript(base + " --prefill-context-parallel-size 1 --decode-context-parallel-size 1")
		assert.Equal(t, plain.Fingerprint(), one.Fingerprint())
	})
	t.Run("an unreadable value withholds sharing, not the restore", func(t *testing.T) {
		bad := parseVLLMScript(base + " --dcp-comm-backend nccl --prefill-context-parallel-size x")
		assert.True(t, bad.Complete())
		require.Len(t, bad.SharingUnresolved, 2)
		assert.Contains(t, bad.SharingUnresolved, "dcp_comm_backend=nccl")
		assert.Contains(t, bad.SharingUnresolved, "prefill_context_parallel_size=x")
	})
}

// A flag the parser maps to nothing is named in Ignored, not dropped:
// --port sizes nothing, and a capacity flag the parser does not know yet is
// said with the engine. Ignored is not hashed, so it moves no digest.
func TestIgnoredFlags_AreNamedNotDropped(t *testing.T) {
	p := parseVLLMScript("vllm serve m --port 8000 --moe-backend triton --enable-prompt-tokens-details --max-num-seqs 64")
	assert.Equal(t, []string{"enable_prompt_tokens_details", "moe_backend", "port"}, p.Ignored)
	assert.True(t, p.Complete())
	plain := parseVLLMScript("vllm serve m --max-num-seqs 64")
	assert.Equal(t, plain.Fingerprint(), p.Fingerprint())
}
