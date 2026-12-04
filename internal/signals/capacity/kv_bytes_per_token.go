package capacity

import (
	"math"
	"strings"
)

// KVBytesPerToken is the bytes one token's KV takes, by the model
// configuration's formula: layers x KV heads x head dimension x 2 (keys and
// values) x the KV element's bytes, or, for multi-head latent attention,
// layers x (kv_lora_rank + qk_rope_head_dim) x the element's bytes. The
// element is kvCacheDtype's (the engine's --kv-cache-dtype), or the
// checkpoint's dtype where that is "auto" or empty.
//
// It is the KV transfer row's fallback only (whatif.KVBytesPerToken): it
// misses a sparse-attention indexer cache, fp8 scales and draft-model
// layers, which the engine's own figure includes. NaN where the config was
// not read, where it is a hybrid model (layers with no KV a token, which
// the config's counts do not split), or where a size or the element's bytes
// is not known.
func (m ModelConfig) KVBytesPerToken(kvCacheDtype string) float64 {
	if !m.Read() || m.NumLayers <= 0 || m.Attention == AttentionHybrid {
		return math.NaN()
	}
	elem := kvElementBytes(kvCacheDtype, m.DType)
	if !(elem > 0) {
		return math.NaN()
	}
	if m.Attention == AttentionMLA {
		if m.KVLoraRank <= 0 {
			return math.NaN()
		}
		return float64(m.NumLayers) * float64(m.KVLoraRank+max(m.QKRopeHeadDim, 0)) * elem
	}
	heads := m.NumKeyValueHeads
	if heads <= 0 {
		heads = m.NumAttentionHeads
	}
	dim := m.HeadDim
	if dim <= 0 && m.HiddenSize > 0 && m.NumAttentionHeads > 0 {
		dim = m.HiddenSize / m.NumAttentionHeads
	}
	if heads <= 0 || dim <= 0 {
		return math.NaN()
	}
	return float64(m.NumLayers) * float64(heads) * float64(dim) * 2 * elem
}

// kvElementBytes is the bytes of one KV element: kvCacheDtype's, or the
// checkpoint dtype's where kvCacheDtype is "auto" or empty; NaN where
// neither names a known width.
func kvElementBytes(kvCacheDtype, checkpoint string) float64 {
	d := strings.ToLower(kvCacheDtype)
	if d == "" || d == "auto" {
		d = strings.ToLower(checkpoint)
	}
	switch {
	case strings.HasPrefix(d, "fp8"), strings.HasPrefix(d, "float8"), d == "int8":
		return 1
	case d == "bfloat16", d == "float16", d == "half", d == "bf16", d == "fp16":
		return 2
	case d == "float32", d == "float", d == "fp32":
		return 4
	}
	return math.NaN()
}
