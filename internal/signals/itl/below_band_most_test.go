package itl

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// runningRow is a decode row of variant "dec" on pod running n sequences,
// read off the running-requests gauge (no ITL read).
func runningRow(pod string, n int) domain.ReplicaMetrics {
	return domain.ReplicaMetrics{PodName: pod, VariantName: "dec", Ready: true,
		RunningRequests: n, RunningRequestsKnown: true, AvgInputTokens: 1000, AvgOutputTokens: 200}
}

// MostSequences is the highest of the cycles' means over their rows, not
// the busiest pod: a cycle of 2 and 10 sequences is a mean of 6. It counts
// rows on a ramp and in the band, keeps the most of a cycle long gone, is
// read whole for the cycle just noted, counts a replica of several engines
// in replica units, and leaves out a row that read no sequences.
func TestBelowBandKeeper_MostSequencesIsTheBusiestCyclesMean(t *testing.T) {
	var b BelowBandKeeper
	s := Steadiness{For: time.Minute, MaxKDrift: 0.05}
	t0 := time.Unix(0, 0)
	assert.Zero(t, b.MostSequences("dec"), "nothing read")
	note := func(at time.Time, rows ...domain.ReplicaMetrics) {
		for _, rm := range rows {
			b.NoteEngine(rm, 1, 0.5, domain.ITLStep{}, at, s, 0.15)
		}
	}
	note(t0, runningRow("p0", 2), runningRow("p1", 10))
	assert.InDelta(t, 6, b.MostSequences("dec"), 1e-12, "the cycle just read, whole")
	note(t0.Add(15*time.Second), runningRow("p0", 1), runningRow("p1", 3), runningRow("p2", 0))
	assert.InDelta(t, 6, b.MostSequences("dec"), 1e-12, "a quieter cycle keeps the most; a row of 0 is not counted")
	note(t0.Add(2*time.Hour), runningRow("p0", 7), runningRow("p1", 8))
	assert.InDelta(t, 7.5, b.MostSequences("dec"), 1e-12, "a busier cycle, however late")
	note(t0.Add(3*time.Hour), runningRow("p0", 1))
	assert.InDelta(t, 7.5, b.MostSequences("dec"), 1e-12, "never pruned")

	var g BelowBandKeeper
	g.NoteEngine(runningRow("e0", 3), 4, 0.5, domain.ITLStep{}, t0, s, 0.15)
	g.NoteEngine(runningRow("e1", 5), 4, 0.5, domain.ITLStep{}, t0, s, 0.15)
	assert.InDelta(t, 16, g.MostSequences("dec"), 1e-12, "engines of a four-engine replica, in replica units")
	assert.Zero(t, g.MostSequences("other"))
}
