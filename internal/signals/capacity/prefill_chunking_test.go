package capacity

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils/scaletarget"
)

func parseVLLMScript(script string) EngineParams {
	deploy := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Name: "vllm", Command: []string{"/bin/bash", "-c"}, Args: []string{script}}},
	}}}}
	return ParseVLLMArgs(scaletarget.NewDeploymentAccessor(deploy))
}

func TestPrefillChunkingFromEngineArgs(t *testing.T) {
	cases := []struct {
		name    string
		script  string
		want    PrefillChunking
		partial int64
	}{
		{
			name:    "cap below the budget: LPS over ceil(B/L) slots",
			script:  "vllm serve m --max-num-batched-tokens 8192 --long-prefill-token-threshold 2048 --max-num-seqs 64 --max-num-partial-prefills 4 --tensor-parallel-size 2 --data-parallel-size 4",
			want:    PrefillChunking{Budget: 8192, Cap: 2048, Seqs: 64, Slots: 4, TensorParallel: 2, DataParallel: 4, Regime: PrefillLPS},
			partial: 4,
		},
		{
			name:   "slots bounded by max_num_seqs",
			script: "vllm serve m --max-num-batched-tokens 65536 --long-prefill-token-threshold 1024 --max-num-seqs 16",
			want:   PrefillChunking{Budget: 65536, Cap: 1024, Seqs: 16, Slots: 16, TensorParallel: 1, DataParallel: 1, Regime: PrefillLPS},
		},
		{
			name:   "one sequence a step: capped FCFS",
			script: "vllm serve m --max-num-batched-tokens 4096 --long-prefill-token-threshold 1024 --max-num-seqs 1",
			want:   PrefillChunking{Budget: 4096, Cap: 1024, Seqs: 1, Slots: 1, TensorParallel: 1, DataParallel: 1, Regime: PrefillCappedFCFS},
		},
		{
			name:   "cap just under the budget: two slots",
			script: "vllm serve m --max-num-batched-tokens 4096 --long-prefill-token-threshold 4000 --max-num-seqs 256",
			want:   PrefillChunking{Budget: 4096, Cap: 4000, Seqs: 256, Slots: 2, TensorParallel: 1, DataParallel: 1, Regime: PrefillLPS},
		},
		{
			name:   "no cap: token FCFS",
			script: "vllm serve m --max-num-batched-tokens 16384 --max-num-seqs 128",
			want:   PrefillChunking{Budget: 16384, Seqs: 128, TensorParallel: 1, DataParallel: 1, Regime: PrefillTokenFCFS},
		},
		{
			name:   "cap at or above the budget is no cap",
			script: "vllm serve m --max-num-batched-tokens 8192 --long-prefill-token-threshold 8192 --max-num-seqs 128",
			want:   PrefillChunking{Budget: 8192, Cap: 8192, Seqs: 128, TensorParallel: 1, DataParallel: 1, Regime: PrefillTokenFCFS},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := parseVLLMScript(c.script)
			if got := p.PrefillChunking(); got != c.want {
				t.Errorf("PrefillChunking %+v, want %+v", got, c.want)
			}
			if p.MaxNumPartialPrefills != c.partial {
				t.Errorf("MaxNumPartialPrefills %d, want %d", p.MaxNumPartialPrefills, c.partial)
			}
		})
	}
}

func TestPrefillChunkingUnreadableCapIsNoCap(t *testing.T) {
	p := parseVLLMScript("vllm serve m --max-num-batched-tokens 8192 --long-prefill-token-threshold lots --max-num-seqs 64")
	if p.LongPrefillTokenThreshold != 0 {
		t.Errorf("an unreadable cap read %d, want 0", p.LongPrefillTokenThreshold)
	}
	if got := p.PrefillChunking().Regime; got != PrefillTokenFCFS {
		t.Errorf("regime %s, want %s", got, PrefillTokenFCFS)
	}
}
