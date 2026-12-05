package whatif

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

// vLLM's scheduler takes 1 + k tokens of the step budget per running
// request: the batch a rank runs is the smaller of its cap and budget / (1+k).
func TestStepBudgetCap(t *testing.T) {
	for _, c := range []struct {
		name            string
		perRank, budget int64
		k               int
		want            int64
	}{
		{"wide EP, MTP k=3", 256, 256, 3, 64},
		{"wide EP, k=1", 256, 256, 1, 128},
		{"wide EP, no spec", 256, 256, 0, 256},
		{"dense, the cap binds", 256, 8192, 3, 256},
		{"budget unknown", 256, 0, 3, 256},
		{"no cap stays no cap", 0, 256, 3, 0},
		{"negative k is none", 256, 128, -2, 128},
		{"the last request is cut, not skipped", 256, 250, 3, 63},
		{"k=2 at 256", 256, 256, 2, 86},
	} {
		assert.Equal(t, c.want, StepBudgetCap(c.perRank, c.budget, c.k), c.name)
	}
}

// The corrected cap reads the lab's three budgeted arms within 2% of their
// plateaus, where ceil(B / (1 + k)) read 17% to 50% high; the zero mix is
// StepBudgetCap; a cap under the budget's batch is kept.
func TestStepBudgetCapMix(t *testing.T) {
	for _, c := range []struct {
		name          string
		budget        int64
		k             int
		mix           StepBudgetMix
		plateau, want float64
	}{
		{"eagle k3", 512, 3, StepBudgetMix{ComputedPrompt: 128, OutputTokens: 384, Accepted: 1.2}, 109.5, 109},
		{"eagle k1", 320, 1, StepBudgetMix{ComputedPrompt: 128, OutputTokens: 384, Accepted: 0.59}, 128, 127},
		{"draft model k3", 512, 3, StepBudgetMix{DraftSlots: 1, ComputedPrompt: 128, OutputTokens: 384, Accepted: 2.2}, 85, 85},
	} {
		got := StepBudgetCapMix(1024, c.budget, c.k, c.mix)
		if float64(got) != c.want || math.Abs(float64(got)-c.plateau)/c.plateau > 0.02 {
			t.Errorf("%s: %d, want %g (plateau %g)", c.name, got, c.want, c.plateau)
		}
		if old := StepBudgetCap(1024, c.budget, c.k); !(float64(old) > 1.15*c.plateau) {
			t.Errorf("%s: the old cap %d is not the over-read the lab measured", c.name, old)
		}
	}
	for _, k := range []int{0, 1, 3, 7} {
		for _, b := range []int64{0, 256, 320, 512, 8192} {
			if a, b2 := StepBudgetCapMix(256, b, k, StepBudgetMix{}), StepBudgetCap(256, b, k); a != b2 {
				t.Errorf("zero mix, k %d budget %d: %d, StepBudgetCap %d", k, b, a, b2)
			}
		}
	}
	if got := StepBudgetCapMix(64, 8192, 3, StepBudgetMix{ComputedPrompt: 128, OutputTokens: 384}); got != 64 {
		t.Errorf("a cap under the budget's batch: %d, want 64", got)
	}
}
