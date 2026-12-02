package capacity

import (
	"bufio"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
)

// A model config records the sizes a weights count reads, its dtype and its
// quantization, by their public names: an MLA MoE config, a dense one, and a
// multimodal one whose language model is nested.
func TestModelConfig_RecordsSizesDTypeAndQuantization(t *testing.T) {
	mla := readFixture(t, "mla-moe.json")
	assert.Equal(t, []string{"DeepseekV3ForCausalLM"}, mla.Architectures)
	assert.Equal(t, 7168, mla.HiddenSize)
	assert.Equal(t, 18432, mla.IntermediateSize)
	assert.Equal(t, 129280, mla.VocabSize)
	assert.Equal(t, 2048, mla.MoEIntermediateSize)
	assert.Equal(t, 1, mla.NumSharedExperts)
	assert.Equal(t, 1536, mla.QLoraRank)
	assert.Equal(t, 128, mla.QKNopeHeadDim)
	assert.Equal(t, 128, mla.VHeadDim)
	assert.Equal(t, "bfloat16", mla.DType)
	assert.Empty(t, mla.QuantMethod)

	dense := readFixture(t, "dense-full.json")
	assert.Positive(t, dense.HiddenSize)
	assert.Zero(t, dense.MoEIntermediateSize, "a dense config states no expert size")
	assert.Zero(t, dense.QLoraRank, "a full-attention config states no latent")

	mm := readFixture(t, "multimodal-text-config.json")
	assert.Equal(t, []string{"Gemma3ForConditionalGeneration"}, mm.Architectures, "the architectures are the top level's")
	assert.Equal(t, 3840, mm.HiddenSize, "the language model's hidden size, not the vision tower's 1152")

	quant := ParseModelConfig([]byte(`{"num_hidden_layers": 2, "num_attention_heads": 4, "dtype": "float16",
		"quantization_config": {"quant_method": "awq", "bits": 4}}`), "config.json")
	assert.Equal(t, "float16", quant.DType, "dtype, the newer key, is read as torch_dtype")
	assert.Equal(t, "awq", quant.QuantMethod)
	assert.Equal(t, 4, quant.QuantBits)
}

// A dtype or quantization method a config's author chose that is not one of
// ModelConfigWords is recorded as "other", never as written: a recording holds
// only the code's words there.
func TestModelConfig_UnknownDTypeAndQuantMethodAreOther(t *testing.T) {
	m := ParseModelConfig([]byte(`{"num_hidden_layers": 2, "num_attention_heads": 4, "torch_dtype": "acme_fp5",
		"quantization_config": {"quant_method": "payroll-quant"}}`), "config.json")
	assert.Equal(t, OtherWord, m.DType)
	assert.Equal(t, OtherWord, m.QuantMethod)
	for _, w := range []string{m.DType, m.QuantMethod} {
		assert.Contains(t, ModelConfigWords(), w)
	}
	none := ParseModelConfig([]byte(`{"num_hidden_layers": 2, "num_attention_heads": 4, "torch_dtype": null}`), "config.json")
	assert.Empty(t, none.DType, "a null dtype is none, not other")
}

// A config whose architectures list is empty records no architectures, so the
// recording leaves the field out, as it does every other zero field, rather
// than writing "Architectures":[].
func TestModelConfig_EmptyArchitecturesAreLeftOut(t *testing.T) {
	m := ParseModelConfig([]byte(`{"architectures": [], "num_hidden_layers": 2, "num_attention_heads": 4}`),
		"config.json")
	require.True(t, m.Read(), "precondition: the config is read: %s", m.Error)
	assert.Nil(t, m.Architectures)
	b, err := learnrec.Marshal(EngineParams{ModelConfig: m})
	require.NoError(t, err)
	assert.NotContains(t, string(b), "Architectures")
}

// A config cut short on its way (a label value truncated by a length limit)
// is not JSON: it records the error and no sizes, so nothing is priced from
// half a config.
func TestModelConfig_TruncatedConfigRecordsTheErrorAndNoSizes(t *testing.T) {
	whole := []byte(`{"architectures": ["DeepseekV3ForCausalLM"], "num_hidden_layers": 61,
		"num_attention_heads": 128, "hidden_size": 7168, "vocab_size": 129280, "torch_dtype": "bfloat16"}`)
	require.True(t, ParseModelConfig(whole, ModelConfigFromAnnotation).Read(), "precondition: the whole config is read")
	m := ParseModelConfig(whole[:len(whole)/2], ModelConfigFromAnnotation)
	assert.False(t, m.Read())
	assert.NotEmpty(t, m.Error)
	assert.Zero(t, m.HiddenSize)
	assert.Zero(t, m.VocabSize)
	assert.Nil(t, m.Architectures)
	assert.Empty(t, m.DType)
}

// A multimodal config that states its architectures and its quantization only
// in the nested language model's config is read from there, and the method
// and the bits come from one quantization_config: the first that names a
// method, not bits from one and the method from another.
func TestModelConfig_NestedArchitecturesAndQuantization(t *testing.T) {
	m := ParseModelConfig([]byte(`{"quantization_config": {"bits": 8},
		"text_config": {"architectures": ["AcmeForCausalLM"], "num_hidden_layers": 2, "num_attention_heads": 4,
			"quantization_config": {"quant_method": "awq"}}}`), "config.json")
	require.True(t, m.Read(), "precondition: the config is read: %s", m.Error)
	assert.Equal(t, []string{"AcmeForCausalLM"}, m.Architectures, "the nested config's architectures")
	assert.Equal(t, "awq", m.QuantMethod)
	assert.Zero(t, m.QuantBits, "the config that names the method states no bits; the top's are not paired with it")
}

// EngineParams with a model config, as the commit before the sizes wrote them
// (testdata/engine-params-before-sizes.jsonl, from d1e1e34e), read back and
// are written again byte for byte: the new fields are left out while zero.
// The same configs parsed now carry the sizes, so the check is not empty.
func TestModelConfig_RecordedBeforeTheSizesReadsBackByteForByte(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "engine-params-before-sizes.jsonl"))
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<16), 1<<20)
	n := 0
	for sc.Scan() {
		line := sc.Bytes()
		var p EngineParams
		require.NoError(t, learnrec.Unmarshal(line, &p))
		require.True(t, p.ModelConfig.Read(), "precondition: line %d holds a model config", n)
		again, err := learnrec.Marshal(p)
		require.NoError(t, err)
		assert.Equal(t, string(line), string(again), "line %d is not written again byte for byte", n)
		n++
	}
	require.NoError(t, sc.Err())
	require.Equal(t, 3, n, "the fixture's lines were not all read")

	now, err := learnrec.Marshal(EngineParams{ModelConfig: readFixture(t, "mla-moe.json")})
	require.NoError(t, err)
	assert.Contains(t, string(now), `"HiddenSize":7168`, "a config read now records its sizes")
}
