package main

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A decode variant whose KV cache, on one engine rank, cannot hold one
// request at its max_model_len is refused, KVBelowContext, naming both
// figures (issue #634): vLLM does not start such an engine. The fixture is
// residenceState's decode variant, one rank, at the same 131,072-token
// window: at a 0.9 memory fraction its 1.16M tokens are priced; at 0.05 the
// same engine holds 64,444 tokens and is refused; at 0.2, 257,778 tokens,
// under two full contexts, it is priced and flagged KVFewFullContexts. The
// model's config reads full attention: only a config read says a request
// holds its whole context. The literal names keep the test compiling on the
// commit before the check.
func TestKVContext_ASmallerMemoryFractionUnderTheSameWindowIsRefused(t *testing.T) {
	const window = 131072
	full := 1.16e6
	hybridConfig := fixtureConfig(t, "hybrid-linear.json")
	fullConfig := fixtureConfig(t, "dense-full.json")
	priced := func(fraction float64, hybrid bool) pricedVariant {
		st := residenceState(false, false, 0)
		vs := &st.Variants[0]
		vs.CapacityTokens = full * fraction / 0.9
		vs.MaxModelLen = window
		vs.Params = &capacity.EngineParams{Engine: inferenceengine.EngineVLLM, MaxModelLen: window, ModelPath: "Qwen/Qwen3-32B",
			ModelConfig: fullConfig}
		if hybrid {
			// The attention kind is read from the model config alone, never
			// from the model's name.
			vs.Params.ModelConfig = hybridConfig
		}
		f := answerFlags{set: map[string]bool{}}
		pvs, err := f.decodeVariants(st)
		require.NoError(t, err)
		require.Len(t, pvs, 1)
		return pvs[0]
	}
	knee := func(pv pricedVariant) whatif.Result { return whatif.KneeRate(pv.decode) }

	_, ok := knee(priced(0.9, false)).(whatif.Answer)
	require.True(t, ok, "premise: the engine at 0.9 is priced")
	require.False(t, slices.Contains(priced(0.9, false).flags, whatif.Flag("KVFewFullContexts")))

	u, ok := knee(priced(0.05, false)).(whatif.Unanswerable)
	require.True(t, ok, "a rank of 64,444 tokens under a 131,072-token window was priced")
	require.Equal(t, whatif.Reason("KVBelowContext"), u.Reason)
	require.Contains(t, u.Detail, "64444 tokens an engine rank")
	require.Contains(t, u.Detail, "max_model_len 131072")

	few := priced(0.2, false)
	_, ok = knee(few).(whatif.Answer)
	require.True(t, ok, "a rank holding 1.97 full contexts is refused")
	require.True(t, slices.Contains(few.flags, whatif.Flag("KVFewFullContexts")), "flags %v", few.flags)

	// A hybrid-attention model, by its config, is not judged on its context:
	// vLLM sizes its check by each layer group's own need.
	_, ok = knee(priced(0.05, true)).(whatif.Answer)
	require.True(t, ok, "a hybrid model was judged on its context")

	// No window stated: nothing to judge.
	st := residenceState(false, false, 0)
	st.Variants[0].CapacityTokens = 64444
	st.Variants[0].Params = &capacity.EngineParams{Engine: inferenceengine.EngineVLLM, ModelPath: "Qwen/Qwen3-32B",
		ModelConfig: fullConfig}
	pvs, err := (&answerFlags{set: map[string]bool{}}).decodeVariants(st)
	require.NoError(t, err)
	_, ok = knee(pvs[0]).(whatif.Answer)
	require.True(t, ok, "a variant with no max_model_len was refused")
}

// A hybrid model known by its name, served with no model config read: its
// rank may hold less KV than its context legitimately, and the attention
// kind is read from the config alone, so nothing judges it. Its decode is
// priced, and its engine row says the attention is unknown. Before the
// check was keyed on a config read, the same engine was refused
// KVBelowContext.
func TestKVContext_AHybridModelWithNoConfigIsPriced(t *testing.T) {
	const window = 262144
	st := residenceState(false, false, 0)
	vs := &st.Variants[0]
	vs.CapacityTokens = 64444
	vs.MaxModelLen = window
	vs.Params = &capacity.EngineParams{Engine: inferenceengine.EngineVLLM, MaxModelLen: window,
		ModelPath: "Qwen/Qwen3-Next-80B-A3B-Instruct"}
	require.False(t, vs.Params.ModelConfig.Read(), "premise: no model config")
	require.True(t, whatif.ContextFitOf(vs.CapacityTokens, max(vs.Ranks, 1), window).Refused(),
		"premise: the rank holds less than one request at the window")
	pvs, err := (&answerFlags{set: map[string]bool{}}).decodeVariants(st)
	require.NoError(t, err)
	require.Len(t, pvs, 1)
	_, ok := whatif.KneeRate(pvs[0].decode).(whatif.Answer)
	require.True(t, ok, "a hybrid model with no config read was refused on its context: %v", whatif.KneeRate(pvs[0].decode))
	require.False(t, pvs[0].contextFit().Known(), "no config read: the fit is unknown")
}
