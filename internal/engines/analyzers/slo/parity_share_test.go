package slo

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/settle"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/settle/settlerow"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils"
)

// parityShareRows is one cycle of prefill variant "pre": four serving pods
// at 3000, 1000 and 1000 computed tokens a second and one with no rate, and
// a pod not Ready at 9000. f_raw is 3000 x 4 / 5000, 2.4.
// learnreplay's TestParity_TheRawShareIsOneRule reads the same rows.
func parityShareRows() []domain.ReplicaMetrics {
	row := func(pod string, rate float64) domain.ReplicaMetrics {
		return domain.ReplicaMetrics{VariantName: "pre", PodName: pod, Ready: true,
			PrefillComputedTokenRate: rate, PrefillComputedTokenRateKnown: true, RequestRate: 1, RequestRateKnown: true}
	}
	unread := row("pre-3", 0)
	unread.PrefillComputedTokenRateKnown = false
	notReady := row("pre-4", 9000)
	notReady.Ready = false
	return []domain.ReplicaMetrics{row("pre-0", 3000), row("pre-1", 1000), row("pre-2", 1000), unread, notReady}
}

// f's raw share is one rule, prefill.RawShareOf, for the analyzer and the
// planner (issue llm-d-incubation/llm-d-scaling-manager#169). The
// analyzer's option is its settle view: a pod it has not settled is not read.
// The window is prefill.ShareWindow, keyed by the analyzer's Ready count.
func TestParity_TheRawShareIsOneRule(t *testing.T) {
	rows := parityShareRows()
	want, ok := prefill.RawShareOf(rows, nil, ttftNow)
	require.True(t, ok)
	assert.InDelta(t, 2.4, want, 1e-12)
	got, gotOK := rawShare(rows, nil, ttftNow)
	require.True(t, gotOK)
	assert.Equal(t, want, got, "the shared reading, byte for byte")

	key := utils.GetNamespacedKey("ns", "m")
	tr := settle.NewTracker()
	tr.Observe(key, settlerow.Of(rows, map[string]string{"pre": domain.RolePrefill}), ttftNow)
	_, ok = rawShare(rows, &prefill.Settle{View: tr, Model: key}, ttftNow)
	assert.False(t, ok, "the analyzer's option: pods that joined at this cycle are not settled, so read no share")

	a := New(nil, nil)
	var w prefill.ShareWindow
	type cycle struct {
		pods  int
		share float64
		ok    bool
	}
	seq := make([]cycle, 0, 5+whatif.TTFTWindowCycles+2)
	seq = append(seq, cycle{2, 1.8, true}, cycle{1, 0, false}, cycle{2, 1.2, true}, cycle{2, 4.0 / 3, true}, cycle{2, 0, false})
	for range whatif.TTFTWindowCycles + 2 {
		seq = append(seq, cycle{2, 1.5, true})
	}
	for i, c := range seq {
		got := a.noteShare("ns|m|pre", c.pods, c.share, c.ok, ttftNow)
		w.Note(c.pods, c.share, c.ok, whatif.TTFTWindowCycles)
		largest, least, full := w.Read(whatif.TTFTWindowCycles)
		assert.Equal(t, shareWindow{largest: largest, least: least, full: full}, got, "cycle %d", i)
	}
	assert.True(t, a.imbalance["ns|m|pre"].Len() == whatif.TTFTWindowCycles, "the window holds the last cycles")
}
