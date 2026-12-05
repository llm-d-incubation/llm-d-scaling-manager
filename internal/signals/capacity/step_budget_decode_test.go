package capacity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A P/D decode pool's steps never count past the budget, full or not, so a
// pool that showed no chunked prompt reads unknown, not does-not-bind (issue
// #533). The same series on an aggregated or prefill pool still reads
// does-not-bind, and a decode pool with chunked prompts still binds.
func TestStepTokens_ADecodePoolWithNoChunkedPromptIsUnknown(t *testing.T) {
	// A speculating decode pool at its budget: k = 3 and 1.84 accepted, so
	// a step that fills 8192 tokens emits about 5816, under the bound of
	// 8192; 1000 iterations, all of them between 4096 and 8192.
	atBudget := stepHistogram(0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1000)
	decode := BindingOptions{Decode: true}
	for _, c := range []struct {
		name   string
		pool   StepTokens
		o      BindingOptions
		class  StepBudgetClass
		reason string
	}{
		{"a speculating decode pool at its budget", fullPool(atBudget, nil), decode, StepBudgetUnknown, StepBudgetDecodeSteps},
		{"a decode-heavy decode pool", fullPool(freeHistogram(), nil), decode, StepBudgetUnknown, StepBudgetDecodeSteps},
		{"a decode pool with prompts read, none chunked", fullPool(freeHistogram(), promptHistogram(500, 300, 200)),
			BindingOptions{Decode: true, Prompts: true}, StepBudgetUnknown, StepBudgetDecodeSteps},
		{"a decode pool that chunked prompts", fullPool(bindsHistogram(), nil), decode, StepBudgetBinds, ""},
		{"the same series on an aggregated pool", fullPool(atBudget, nil), BindingOptions{}, StepBudgetDoesNotBind, ""},
		{"a decode pool too coarse to read", fullPool(bindsHistogram(), nil), BindingOptions{Decode: true}, StepBudgetUnknown,
			StepBudgetTooCoarse},
	} {
		budget := int64(8192)
		if c.reason == StepBudgetTooCoarse {
			budget = 32768
		}
		got := c.pool.BindingWith(budget, c.o)
		assert.Equal(t, c.class, got.Class, c.name)
		assert.Equal(t, c.reason, got.Reason, c.name)
	}
}
