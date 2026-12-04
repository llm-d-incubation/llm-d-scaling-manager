package capacity

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The formula's fallback: GQA keys and values, MLA's latent, the KV
// cache's own dtype over the checkpoint's, and NaN where it cannot be read.
func TestModelConfigKVBytesPerToken(t *testing.T) {
	gqa := ModelConfig{Source: ModelConfigFromAnnotation, Attention: AttentionFull, NumLayers: 64,
		NumAttentionHeads: 64, NumKeyValueHeads: 8, HeadDim: 128, DType: "bfloat16"}
	assert.InDelta(t, 64*8*128*2*2.0, gqa.KVBytesPerToken("auto"), 0)
	assert.InDelta(t, 64*8*128*2*1.0, gqa.KVBytesPerToken("fp8_e4m3"), 0, "the KV cache's own dtype")

	mla := ModelConfig{Source: ModelConfigFromAnnotation, Attention: AttentionMLA, NumLayers: 61,
		KVLoraRank: 512, QKRopeHeadDim: 64, DType: "bfloat16"}
	assert.InDelta(t, 61*(512+64)*2.0, mla.KVBytesPerToken(""), 0)

	noDim := gqa
	noDim.HeadDim, noDim.HiddenSize = 0, 8192
	assert.InDelta(t, 64*8*128*2*2.0, noDim.KVBytesPerToken("auto"), 0, "head dim from hidden size over heads")

	hybrid := gqa
	hybrid.Attention = AttentionHybrid
	for name, m := range map[string]ModelConfig{"not read": {}, "hybrid": hybrid,
		"unknown dtype": {Source: ModelConfigFromAnnotation, Attention: AttentionFull, NumLayers: 2, NumKeyValueHeads: 1, HeadDim: 1, DType: OtherWord}} {
		assert.True(t, math.IsNaN(m.KVBytesPerToken("auto")), name)
	}
}
