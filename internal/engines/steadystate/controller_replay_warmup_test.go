package steadystate

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
)

// warmUpOf replays the golden recording name cold, as shipped, and returns
// how many cycles it replayed, the cycles marked warm-up (1-based), the
// first cycle on which an ITL reading was offered, and the first on which
// the ITL line priced every variant reporting one (0 for none).
func warmUpOf(t *testing.T, name string) (cycles int, warm []int, firstOffered, usable int) {
	t.Helper()
	rec := readRecording(t, filepath.Join(fidelityGoldens, name, learnreplay.RecordingName))
	in, err := learnreplay.OpenControllerInputs(learnreplay.BytesSource(rec), learnreplay.StateQuery{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	r, err := NewControllerReplay(ControllerReplayOptions{Interval: in.Start().Saturation.BorrowTickGap / 3})
	if err != nil {
		t.Fatal(err)
	}
	ns, model := in.Model()
	for {
		c, ok, err := in.Next()
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return cycles, warm, firstOffered, usable
		}
		for _, s := range c.Restored {
			r.Restore(s.At, s.State)
		}
		for _, d := range c.Filed {
			r.FileScaleTarget(c.At, d)
		}
		got, err := r.Step(context.Background(), c.At, c.Input)
		if err != nil {
			t.Fatal(err)
		}
		cycles++
		if got.WarmUp {
			warm = append(warm, cycles)
		}
		priced, reported := true, false
		for _, rep := range r.sat.LearnerReports()[ns+"|"+model] {
			if rep.Learner != learn.ITL {
				continue
			}
			reported = true
			priced = priced && rep.PricingKey != ""
			if rep.Writes > 0 && firstOffered == 0 {
				firstOffered = cycles
			}
		}
		if reported && priced && usable == 0 {
			usable = cycles
		}
	}
}

// On ttft-three-pods the fleet idles below the ITL band for its first 54
// cycles: the line has nothing to learn from, and a controller seeded with
// the line decides those cycles the same. The warm-up is the cycles from
// the first reading offered to the one before the line is usable, and
// nothing after: 4 of 203. Before, every cycle until the first reading
// held was one, 54.
func TestControllerReplay_WarmUpEndsWhenTheLineIsUsable(t *testing.T) {
	cycles, warm, first, usable := warmUpOf(t, "ttft-three-pods")
	t.Logf("ttft-three-pods: %d cycles, warm-up %v, first ITL reading offered on cycle %d, line usable from cycle %d",
		cycles, warm, first, usable)
	if first == 0 || usable <= first {
		t.Fatalf("premise: first reading on cycle %d, line usable on cycle %d", first, usable)
	}
	if len(warm) != usable-first {
		t.Fatalf("%d warm-up cycles %v, want the %d from the first reading (cycle %d) to the line (cycle %d)",
			len(warm), warm, usable-first, first, usable)
	}
	for i, c := range warm {
		if c != first+i {
			t.Fatalf("warm-up cycles %v, want %d..%d", warm, first, usable-1)
		}
	}
	if len(warm) != 4 {
		t.Fatalf("%d warm-up cycles, want 4 on this recording", len(warm))
	}
}

// A recording whose line never learns anything (the fleet never offers an
// ITL reading the line admits) is no warm-up at all: the replay has
// nothing to learn that a seeded controller would know.
func TestControllerReplay_NoLineToLearnIsNoWarmUp(t *testing.T) {
	cycles, warm, first, usable := warmUpOf(t, "ttft-saturated")
	t.Logf("ttft-saturated: %d cycles, %d warm-up, first reading offered on cycle %d, line usable from %d",
		cycles, len(warm), first, usable)
	if cycles == 0 || first != 0 {
		t.Fatalf("premise: %d cycles replayed, the first ITL reading offered on cycle %d (want none)", cycles, first)
	}
	if len(warm) != 0 {
		t.Fatalf("%d of %d cycles warm-up with no ITL reading offered", len(warm), cycles)
	}
}
