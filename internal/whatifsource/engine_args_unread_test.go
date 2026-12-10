package whatifsource

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource/promtest"
)

// A vLLM variant captured with no engine arguments reads every engine field
// from vLLM's defaults (tensor parallel 1, memory 0.92, block 16, step
// budget 8192, no connector), none of them read: each is listed unresolved,
// so the configuration is not complete, and the window says so. A batch cap
// given by --batch-cap is stated, and arguments given are read as before.
// The negative control is the capture as it was: the defaults filled every
// field, nothing was unresolved, and the configuration read as complete.
func TestCapture_NoEngineArgsReadsUnresolved(t *testing.T) {
	srv := promtest.New()
	defer srv.Close()
	baseFleet(t, srv, testPod)
	opts := roleOfOpts(t, srv, "decode=app=m-dec")
	opts.BatchCap = 48
	d, _ := capture(t, opts)
	require.Len(t, d.window.Variants, 1)
	v := d.window.Variants[0]
	assert.False(t, v.Params.Complete(), "defaults read as a complete configuration: %v", v.Params.Unresolved)
	for _, k := range []string{"block_size", "gpu_memory_utilization", "kv_transfer_config", "max_num_batched_tokens", "tensor_parallel_size"} {
		assert.Contains(t, v.Params.Unresolved, k)
	}
	assert.NotContains(t, v.Params.Unresolved, "max_num_seqs", "--batch-cap states the batch cap")
	assert.Contains(t, d.window.Flags, fmt.Sprintf(FlagEngineArgsUnread, "m-dec", domain.RoleDecode))

	srv2 := promtest.New()
	defer srv2.Close()
	baseFleet(t, srv2, testPod)
	opts = roleOfOpts(t, srv2, "decode=app=m-dec")
	opts.EngineArgs = []string{"--max-model-len=8192"}
	d, _ = capture(t, opts)
	require.Len(t, d.window.Variants, 1)
	assert.True(t, d.window.Variants[0].Params.Complete(), "arguments given: %v", d.window.Variants[0].Params.Unresolved)
	for _, f := range d.window.Flags {
		assert.NotContains(t, f, "no engine arguments given")
	}
}
