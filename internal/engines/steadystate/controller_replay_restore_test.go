package steadystate

import (
	"context"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
)

// A seed is restored at the time the controller restored it, wherever the
// replay's clock starts. The capacity planner's server builds its replay
// with no Start, so the clock read the zero time until the first cycle, and
// the analyzer dropped every figure of a seed restored before it as learned
// in the future: on start-seed-restart-2 the replayed controller ran cold,
// with no ITL line to price its queue's drain by, and asked 1890 replicas
// where the seeded analyzer asks 19.
func TestControllerReplay_ASeedIsRestoredAtItsOwnTime(t *testing.T) {
	learned := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	key := clNS + "|" + clModel + "|" + clVariant + "|NVIDIA-H100-80GB-HBM3|1"
	seed := saturation.LearnedState{ITLLines: map[string]saturation.LineSnapshot{
		key: {A: 0.02, B: clB, FromVariant: key, LearnedAt: learned},
	}}
	for _, start := range []time.Time{{}, learned.Add(-time.Hour)} {
		r, err := NewControllerReplay(ControllerReplayOptions{Interval: clCycle, Start: start})
		if err != nil {
			t.Fatal(err)
		}
		rep := r.Restore(learned.Add(time.Second), seed)
		if rep.ITLLines != 1 || rep.Unusable != 0 {
			t.Fatalf("start %s: restored %d ITL lines, %d unusable; want the seed's one line installed",
				start.Format(time.RFC3339), rep.ITLLines, rep.Unusable)
		}
		if _, err := r.Step(context.Background(), learned.Add(clCycle), crQueued(4, 0.5, 0)); err != nil {
			t.Fatal(err)
		}
		if _, kept := r.sat.ExportLearnedState().ITLLines[key]; !kept {
			t.Fatalf("start %s: the restored line is gone after the first cycle", start.Format(time.RFC3339))
		}
	}
}
