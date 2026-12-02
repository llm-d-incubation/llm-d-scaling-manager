package learnreplay

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// A model config's architectures name the model's family, which the export
// renames everywhere else: they are redacted. Its sizes, dtype and
// quantization method are kept, and the export replays byte for byte.
func TestExport_RedactsTheArchitecturesKeepsTheSizes(t *testing.T) {
	m := capacity.ParseModelConfig([]byte(`{"architectures": ["AcmePayrollForCausalLM"], "num_hidden_layers": 61,
		"num_attention_heads": 128, "hidden_size": 7168, "kv_lora_rank": 512, "torch_dtype": "bfloat16",
		"quantization_config": {"quant_method": "fp8"}}`), capacity.ModelConfigFromAnnotation)
	require.True(t, m.Read())
	raw := modelConfigRecording(t, m)
	require.Contains(t, string(raw), "AcmePayrollForCausalLM", "precondition: the recording holds the architecture")

	out, _, err := Export(raw, ExportOptions{Key: []byte("k")})
	require.NoError(t, err)
	assert.NotContains(t, string(out), "Acme")
	assert.NotContains(t, string(out), "Payroll")
	assert.Contains(t, string(out), `"Architectures":["redacted"]`)
	assert.Contains(t, string(out), `"HiddenSize":7168`)
	assert.Contains(t, string(out), `"DType":"bfloat16"`)
	assert.Contains(t, string(out), `"QuantMethod":"fp8"`)

	r, err := Replay(context.Background(), out, Options{Mode: Fidelity})
	require.NoError(t, err)
	assert.Empty(t, r.Failed())
	assert.Empty(t, r.Mismatches)
	assert.Equal(t, string(out), string(r.Recording), "the export replays byte for byte")
}
