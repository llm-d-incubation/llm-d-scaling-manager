package whatifsource

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/annotations"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource/promtest"
)

// mlaConfig is a model config as a scaling-manager.llmd.ai/model-config
// annotation carries it.
const mlaConfig = `{"architectures": ["DeepseekV3ForCausalLM"], "num_hidden_layers": 61, "num_attention_heads": 128,
"hidden_size": 7168, "kv_lora_rank": 512, "qk_rope_head_dim": 64, "n_routed_experts": 256, "num_experts_per_tok": 8,
"torch_dtype": "bfloat16"}`

// ksmFleetWithConfig is one decode Pod of m-dec on node n1, whose labels name
// its GPU and the GPU's memory, and whose Deployment's annotation, where
// config is not empty, carries the model config.
func ksmFleetWithConfig(t *testing.T, config string) *promtest.Server {
	t.Helper()
	srv := promtest.New()
	created := t0.Add(-10 * time.Minute)
	p := ksmPod{name: "m-dec-7c9d-x1", deployment: "m-dec", hash: "7c9d", node: "n1", role: "decode", ready: true,
		created: created, started: created, readySince: created.Add(time.Minute), gpus: 2}
	addKSMPod(srv, p)
	baseFleet(t, srv, p.name)
	srv.Add(KSMQueries(testNS).NodeLabels, promtest.Const(map[string]string{"node": "n1",
		"label_nvidia_com_gpu_product": "NVIDIA-H200", "label_nvidia_com_gpu_memory": "143771"}, 1))
	addKSMDeployment(srv, "m-dec", func(time.Time) float64 { return 1 })
	if config != "" {
		srv.Add(KSMQueries(testNS).DeploymentAnnotations, promtest.Const(map[string]string{"namespace": testNS,
			"deployment": "m-dec", ksmAnnotationName(annotations.ModelConfig): config}, 1))
	}
	return srv
}

// A capture with kube-state-metrics records the model config the Deployment's
// annotation carries, read as the controller reads it, and its GPU's memory
// from the node's label. Without the annotation it records no config, as
// before. A node without the memory label is TestCapture_GPUMemoryIsTheMostCommonPerVariant's.
func TestCapture_RecordsTheAnnotatedModelConfigAndTheGPUMemory(t *testing.T) {
	srv := ksmFleetWithConfig(t, mlaConfig)
	defer srv.Close()
	opts := Options{Prometheus: apiFor(t, srv), Namespace: testNS, From: t0, To: t0, Step: 15 * time.Second,
		KubeStateMetrics: true}
	d, sum := capture(t, opts)
	require.Len(t, d.window.Variants, 1)
	v := d.window.Variants[0]
	assert.Equal(t, "NVIDIA-H200", v.Accelerator)
	assert.Equal(t, 143771, v.AcceleratorMiB)
	m := v.Params.ModelConfig
	require.True(t, m.Read(), "the annotation's config is read: %s", m.Error)
	assert.Equal(t, capacity.ModelConfigFromAnnotation, m.Source)
	assert.Equal(t, capacity.AttentionMLA, m.Attention)
	assert.Equal(t, 256, m.NumExperts)
	assert.Equal(t, 7168, m.HiddenSize)
	assert.Equal(t, "bfloat16", m.DType)
	assert.Equal(t, []string{"DeepseekV3ForCausalLM"}, m.Architectures)
	require.Len(t, sum.Variants, 1)
	assert.Equal(t, 143771, sum.Variants[0].AcceleratorMiB)

	bare := ksmFleetWithConfig(t, "")
	defer bare.Close()
	opts.Prometheus = apiFor(t, bare)
	d, _ = capture(t, opts)
	require.Len(t, d.window.Variants, 1)
	assert.Equal(t, capacity.ModelConfig{}, d.window.Variants[0].Params.ModelConfig, "no annotation, no config")
}

// --model-config wins over the annotation: the caller named the file.
func TestCapture_ModelConfigFlagWinsOverTheAnnotation(t *testing.T) {
	srv := ksmFleetWithConfig(t, mlaConfig)
	defer srv.Close()
	flag := capacity.ParseModelConfig([]byte(`{"num_hidden_layers": 64, "num_attention_heads": 64,
		"num_key_value_heads": 8, "hidden_size": 5120}`), "config.json")
	require.True(t, flag.Read())
	opts := Options{Prometheus: apiFor(t, srv), Namespace: testNS, From: t0, To: t0, Step: 15 * time.Second,
		KubeStateMetrics: true, ModelConfig: flag}
	d, _ := capture(t, opts)
	require.Len(t, d.window.Variants, 1)
	m := d.window.Variants[0].Params.ModelConfig
	assert.Equal(t, "config.json", m.Source)
	assert.Equal(t, capacity.AttentionFull, m.Attention)
	assert.Equal(t, 5120, m.HiddenSize)
}

// An annotation cut short on its way (a label value truncated by a length
// limit) records the annotation's error and no classes or sizes, and leaves
// the rest of the variant as it is; --model-config given beside it still wins.
func TestCapture_TruncatedAnnotationRecordsTheErrorAndNothingElse(t *testing.T) {
	srv := ksmFleetWithConfig(t, mlaConfig[:len(mlaConfig)/2])
	defer srv.Close()
	opts := Options{Prometheus: apiFor(t, srv), Namespace: testNS, From: t0, To: t0, Step: 15 * time.Second,
		KubeStateMetrics: true}
	d, _ := capture(t, opts)
	require.Len(t, d.window.Variants, 1)
	v := d.window.Variants[0]
	m := v.Params.ModelConfig
	assert.Equal(t, capacity.ModelConfigFromAnnotation, m.Source, "the annotation was found")
	assert.False(t, m.Read())
	assert.NotEmpty(t, m.Error)
	assert.Equal(t, capacity.MoEUnknown, v.Params.MoEClass(), "no class from half a config")
	assert.Empty(t, m.Attention)
	assert.Zero(t, m.HiddenSize)
	assert.Nil(t, m.Architectures)
	assert.Equal(t, "NVIDIA-H200", v.Accelerator, "the rest of the variant is unaffected")
	assert.Equal(t, 143771, v.AcceleratorMiB)
	assert.Equal(t, 2, v.GpuCount)

	flag := capacity.ParseModelConfig([]byte(`{"num_hidden_layers": 64, "num_attention_heads": 64}`), "config.json")
	require.True(t, flag.Read())
	opts.ModelConfig = flag
	d, _ = capture(t, opts)
	require.Len(t, d.window.Variants, 1)
	assert.Equal(t, "config.json", d.window.Variants[0].Params.ModelConfig.Source, "the flag wins")
	assert.True(t, d.window.Variants[0].Params.ModelConfig.Read())
}

// A variant whose Pods sit on nodes with different GPU memory records the
// value most of its Pods' nodes state, and a node whose label is not a number
// is not counted.
func TestCapture_GPUMemoryIsTheMostCommonPerVariant(t *testing.T) {
	srv := promtest.New()
	defer srv.Close()
	created := t0.Add(-10 * time.Minute)
	memory := map[string]string{"n1": "143771", "n2": "143771", "n3": "81559", "n4": "n/a"}
	pods := make([]string, 0, 4)
	for i, node := range []string{"n1", "n2", "n3", "n4"} {
		p := ksmPod{name: fmt.Sprintf("m-dec-7c9d-x%d", i), deployment: "m-dec", hash: "7c9d", node: node,
			role: "decode", ready: true, created: created, started: created, readySince: created.Add(time.Minute),
			gpus: 1}
		addKSMPod(srv, p)
		pods = append(pods, p.name)
		srv.Add(KSMQueries(testNS).NodeLabels, promtest.Const(map[string]string{"node": node,
			"label_nvidia_com_gpu_product": "NVIDIA-H200", "label_nvidia_com_gpu_memory": memory[node]}, 1))
	}
	for _, p := range pods {
		baseFleet(t, srv, p)
	}
	addKSMDeployment(srv, "m-dec", func(time.Time) float64 { return 4 })
	opts := Options{Prometheus: apiFor(t, srv), Namespace: testNS, From: t0, To: t0, Step: 15 * time.Second,
		KubeStateMetrics: true}
	d, _ := capture(t, opts)
	require.Len(t, d.window.Variants, 1)
	assert.Equal(t, 143771, d.window.Variants[0].AcceleratorMiB, "two of the three numeric nodes")
}
