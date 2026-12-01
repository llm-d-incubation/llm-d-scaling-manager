package learnreplay

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The planner's f raw share is the slo analyzer's rule, prefill.RawShare,
// over every serving row: a recording carries no settle view, so the
// analyzer's option, a pod not yet settled, is not taken
// (issue llm-d-incubation/llm-d-scaling-manager#169). The rows are slo's
// parityShareRows: four serving pods at 3000, 1000, 1000 and no rate, and
// one not Ready, f_raw 2.4. The window is prefill.ShareWindow, keyed by the
// serving count.
func TestParity_TheRawShareIsOneRule(t *testing.T) {
	row := func(pod string, rate float64) domain.ReplicaMetrics {
		return domain.ReplicaMetrics{VariantName: "pre", PodName: pod, Ready: true,
			PrefillComputedTokenRate: rate, PrefillComputedTokenRateKnown: true, RequestRate: 1, RequestRateKnown: true}
	}
	unread := row("pre-3", 0)
	unread.PrefillComputedTokenRateKnown = false
	notReady := row("pre-4", 9000)
	notReady.Ready = false
	rows := []domain.ReplicaMetrics{row("pre-0", 3000), row("pre-1", 1000), row("pre-2", 1000), unread, notReady}

	want, ok := prefill.RawShareOf(rows, nil, time.Time{})
	require.True(t, ok)
	assert.InDelta(t, 2.4, want, 1e-12)
	s := newTTFTSamples(false)
	s.note(pdInput(rows...), 1, time.Time{})
	largest, least, _ := s.shares["pre"].read()
	assert.Equal(t, want, largest, "the shared reading, byte for byte")
	assert.Equal(t, want, least)
	assert.Equal(t, 4, s.shares["pre"].Pods(), "the window is keyed by the serving pods")

	// Cycle by cycle, the window is prefill.ShareWindow fed the shared
	// reading: two pods, one (a restart), an idle cycle, then past full.
	two := func(busy, other float64) []domain.ReplicaMetrics {
		return []domain.ReplicaMetrics{row("pre-0", busy), row("pre-1", other)}
	}
	seq := make([][]domain.ReplicaMetrics, 0, 5+whatif.TTFTWindowCycles+2)
	seq = append(seq, two(900, 100), []domain.ReplicaMetrics{row("pre-0", 500)}, two(300, 200), two(400, 200), two(0, 0))
	for range whatif.TTFTWindowCycles + 2 {
		seq = append(seq, two(300, 100))
	}
	s = newTTFTSamples(false)
	var w prefill.ShareWindow
	for i, cyc := range seq {
		s.note(pdInput(cyc...), i+1, time.Time{})
		share, ok := prefill.RawShareOf(cyc, nil, time.Time{})
		w.Note(len(cyc), share, ok, whatif.TTFTWindowCycles)
		wl, wle, wf := w.Read(whatif.TTFTWindowCycles)
		gl, gle, gf := s.shares["pre"].read()
		assert.Equal(t, []any{wl, wle, wf}, []any{gl, gle, gf}, "cycle %d", i+1)
	}
}
