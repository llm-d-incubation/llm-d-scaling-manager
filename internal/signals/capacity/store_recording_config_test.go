package capacity

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	lwsv1 "sigs.k8s.io/lws/api/leaderworkerset/v1"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils/scaletarget"
)

// ttftEngineFlags is a P/D prefill engine's launch flags with every setting a
// TTFT model reads, one of them through the container's env as llm-d's
// Deployments pass them.
var ttftEngineFlags = []string{"vllm", "serve", "acme/m",
	"--max-num-batched-tokens", "16384", "--max-num-seqs", "$(MAX_SEQS)",
	"--tensor-parallel-size", "2", "--pipeline-parallel-size", "2", "--data-parallel-size", "4",
	"--enable-expert-parallel", "--kv-cache-dtype", "fp8",
	"--kv-transfer-config", `{"kv_connector":"NixlConnector","kv_role":"kv_both"}`,
}

func ttftPodSpec(env ...corev1.EnvVar) corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
		Name: "vllm", Image: "vllm/vllm-openai:v0.34.0", Command: ttftEngineFlags, Env: env}}}}
}

// recordedParams files target as the engine does every cycle, with a
// recorder on, and returns the parameters the recording's FileScaleTarget
// event holds, read back from its bytes.
func recordedParams(t *testing.T, target scaletarget.ScaleTargetAccessor) EngineParams {
	t.Helper()
	var buf bytes.Buffer
	rec := learnrec.New(&buf, 0)
	s := NewStore().WithRecorder(rec)
	s.LoadFromScaleTarget("ns", "acme/m", "m-prefill", "H100", 8, target, time.Unix(0, 0))
	require.NoError(t, rec.Close())
	read, err := learnrec.Read(buf.Bytes())
	require.NoError(t, err)
	require.Len(t, read.Events, 1)
	require.Equal(t, KindFileScaleTarget, read.Events[0].Kind)
	var ev FileScaleTargetEvent
	require.NoError(t, read.Events[0].DecodeData(&ev))
	assert.Equal(t, "H100", ev.Accelerator, "the GPU type")
	assert.Equal(t, 8, ev.GpuCount, "the GPU count")
	return ev.Params
}

// A controller's recording carries the engine configuration a TTFT model
// needs, parsed from the scale target's pod template: from a Deployment and
// from a LeaderWorkerSet's leader alike.
func TestRecording_CarriesTheEngineConfigFromThePodSpec(t *testing.T) {
	env := corev1.EnvVar{Name: "MAX_SEQS", Value: "96"}
	deploy := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "m-prefill", Namespace: "ns"},
		Spec: appsv1.DeploymentSpec{Template: ttftPodSpec(env)}}
	tmpl := ttftPodSpec(env)
	lws := &lwsv1.LeaderWorkerSet{ObjectMeta: metav1.ObjectMeta{Name: "m-prefill", Namespace: "ns"},
		Spec: lwsv1.LeaderWorkerSetSpec{LeaderWorkerTemplate: lwsv1.LeaderWorkerTemplate{
			LeaderTemplate: &tmpl, WorkerTemplate: ttftPodSpec(env)}}}
	for name, target := range map[string]scaletarget.ScaleTargetAccessor{
		"Deployment":      scaletarget.NewDeploymentAccessor(deploy),
		"LeaderWorkerSet": scaletarget.NewLWSAccessor(lws),
	} {
		t.Run(name, func(t *testing.T) {
			p := recordedParams(t, target)
			require.True(t, p.Complete(), "unresolved: %v", p.Unresolved)
			assert.Equal(t, inferenceengine.EngineVLLM, p.Engine)
			assert.Equal(t, int64(16384), p.MaxNumBatchedTokens)
			assert.Equal(t, int64(96), p.MaxNumSeqs, "read through the env reference")
			assert.True(t, p.MaxNumSeqsSet)
			assert.True(t, p.ChunkedPrefillEnabled, "a V1 engine always chunks (ParseEngineArgs)")
			assert.Equal(t, 2, p.TensorParallelSize)
			assert.Equal(t, 2, p.PipelineParallelSize)
			assert.Equal(t, 4, p.DataParallelSize)
			assert.True(t, p.ExpertParallel)
			assert.Equal(t, "fp8", p.KvCacheDtype)
			assert.Equal(t, "NixlConnector", p.KVConnector)
			assert.True(t, p.VLLMVersion.Known(), "the release, from the image tag")
		})
	}
}

// The recording carries chunked prefill as parsed, not as a constant: the
// same spec on a V0 engine, whose flags do not enable it, records it off.
func TestRecording_CarriesChunkedPrefillOffOnV0(t *testing.T) {
	deploy := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "m-prefill", Namespace: "ns"},
		Spec: appsv1.DeploymentSpec{Template: ttftPodSpec(corev1.EnvVar{Name: "MAX_SEQS", Value: "96"},
			corev1.EnvVar{Name: "VLLM_USE_V1", Value: "0"})}}
	p := recordedParams(t, scaletarget.NewDeploymentAccessor(deploy))
	assert.False(t, p.IsV1Engine)
	assert.False(t, p.ChunkedPrefillEnabled, "a V0 engine without --enable-chunked-prefill")
	assert.Equal(t, int64(96), p.MaxNumSeqs, "the rest of the spec still read")
}

// The negative control: the same spec without the env the flag refers to is
// recorded with the batch cap marked unresolved, not as a measurement.
func TestRecording_MarksAFlagItCouldNotRead(t *testing.T) {
	deploy := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "m-prefill", Namespace: "ns"},
		Spec: appsv1.DeploymentSpec{Template: ttftPodSpec()}}
	p := recordedParams(t, scaletarget.NewDeploymentAccessor(deploy))
	assert.False(t, p.Complete())
	assert.False(t, p.MaxNumSeqsSet)
	assert.NotEmpty(t, p.Unresolved)
}
