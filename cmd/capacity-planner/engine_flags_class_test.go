package main

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
)

// With no model config read, the attention class is unknown and neither
// attention flag is raised, whatever the model is called: a model's name is
// not a class (issue #541). Each name below is one a name list once matched.
func TestEngineNotes_NoConfigReadsNoAttentionFromTheName(t *testing.T) {
	for _, model := range []string{"openai/gpt-oss-120b", "google/gemma-3-27b-it", "meta-llama/Llama-4-Scout-17B-16E",
		"Qwen/Qwen3-Next-80B-A3B", "moonshotai/Moonlight-16B-A3B", "moonshotai/Kimi-K2-Instruct", "org/some-mamba-fine-tune"} {
		pv := denseVariant()
		p := *pv.state.Params
		p.ModelPath, pv.model = model, model
		pv.state.Params = &p
		assert.Empty(t, flagsOf(pv), model)
		assert.Equal(t, "unknown", engineInfo(&learnreplay.VariantState{Params: &p}).Attention, model)
	}
}

// The MoEDataParallel note reads the MoE class the busiest-rank line reads
// (issue #542): a MoE model whose ranks step in lockstep under DP > 1, with
// or without expert parallelism. A dense config with the flag set steps its
// ranks on their own and gets none; with no config the flag still says MoE,
// as before; SGLang is not the class the line reads.
func TestEngineNotes_MoEDataParallelFollowsTheMoEClass(t *testing.T) {
	moe, dense := fixtureConfig(t, "moe-full.json"), fixtureConfig(t, "dense-full.json")
	for _, c := range []struct {
		name   string
		change func(*pricedVariant)
		detail string
	}{
		{"a MoE config, tensor parallel, DP 8", func(pv *pricedVariant) {
			pv.state.Params.ModelConfig, pv.state.Params.DataParallelSize = moe, 8
		}, "DP 8, moe-tensor-parallel: ranks step with the busiest, fill is the mean"},
		{"a MoE config, expert parallel, DP 8", func(pv *pricedVariant) {
			pv.state.Params.ModelConfig, pv.state.Params.DataParallelSize = moe, 8
			pv.state.Params.ExpertParallel = true
		}, "DP 8, moe-expert-parallel: ranks step with the busiest, fill is the mean"},
		{"a dense config with the expert-parallel flag", func(pv *pricedVariant) {
			pv.state.Params.ModelConfig, pv.state.Params.DataParallelSize = dense, 8
			pv.state.Params.ExpertParallel = true
		}, ""},
		{"no config, the expert-parallel flag", func(pv *pricedVariant) {
			pv.state.Params.ExpertParallel, pv.state.Params.DataParallelSize = true, 8
		}, "DP 8, moe-expert-parallel: ranks step with the busiest, fill is the mean"},
		{"no config, no flag", func(pv *pricedVariant) { pv.state.Params.DataParallelSize = 8 }, ""},
		{"a MoE config, one rank", func(pv *pricedVariant) { pv.state.Params.ModelConfig = moe }, ""},
		{"SGLang, the expert-parallel flag", func(pv *pricedVariant) {
			pv.state.Params.ExpertParallel, pv.state.Params.DataParallelSize = true, 8
			pv.state.Params.Engine = inferenceengine.EngineSGLang
		}, ""},
	} {
		pv := denseVariant()
		p := *pv.state.Params
		pv.state.Params = &p
		c.change(&pv)
		pv.notes = pv.engineNotes()
		if c.detail == "" {
			assert.NotContains(t, flagsOf(pv), moeDataParallel, c.name)
			continue
		}
		if assert.Contains(t, flagsOf(pv), moeDataParallel, c.name) {
			assert.Equal(t, c.detail, pv.engineNoteText(moeDataParallel), c.name)
		}
	}
}
