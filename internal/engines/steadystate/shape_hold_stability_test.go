package steadystate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// shChangeAt is the cycle the output length moves on
// (TestControllerReplay_AShapeHoldDoesNotOrderTheRunningCount), and
// shOutput the length it moves to: half again slOutput, past the shape
// tracker's tolerance.
const (
	shChangeAt = 100
	shOutput   = 1.5 * slOutput
)

// A shape change holds the fleet where it is running; it does not order it
// back there. The steady load of TestControllerReplay_SteadyLoadHoldsItsRecommendation
// runs eleven decode replicas whatever is recommended, and decode's X settles
// under that. At shChangeAt the output length moves by half and stays, which
// declares the fleet's shape changed: the analyzer floors each role's demand
// at the scale-down boundary of its running supply until the new shape is
// measured. That floor is a hold, not load. Judged on it, the sticky
// scale-down read the count it had published as short (0.70 x eleven
// replicas' supply on fewer replicas is over the scale-up threshold) and
// ordered the running count again, so a hold that fires a few times an hour
// put X up to the running count and back on every one; replayed on a
// production P/D window, decode went 5 -> 11 -> 6 and prefill 3 -> 5 -> 3
// four times an hour. Decode's X after the change must stay within one of
// its level before it.
func TestControllerReplay_AShapeHoldDoesNotOrderTheRunningCount(t *testing.T) {
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	r, err := NewControllerReplay(ControllerReplayOptions{Interval: 15 * time.Second, Start: start})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{slPrefill, slDecode} {
		r.FileScaleTarget(start, capacity.FileScaleTargetEvent{Namespace: slNS, ModelID: slModel, Variant: v,
			Accelerator: slAccel, GpuCount: 8, Params: slParams()})
	}
	load := slLoad{arrivals: slArrivals}
	xs := map[string][]int{}
	var trace strings.Builder
	for c := range slCycles {
		in := load.inputAt(c)
		if c >= shChangeAt {
			for i := range in.ReplicaMetrics {
				rm := &in.ReplicaMetrics[i]
				rm.AvgOutputTokens, rm.AvgOutputTokensRecent = shOutput, shOutput
				rm.AvgServiceTime = shOutput * rm.AvgITL
			}
		}
		got, err := r.Step(context.Background(), start.Add(time.Duration(c)*15*time.Second), in)
		if err != nil {
			t.Fatalf("cycle %d: %v", c, err)
		}
		if !got.Decided {
			t.Fatalf("cycle %d: not decided", c)
		}
		fmt.Fprintf(&trace, "%d/%d ", got.Roles[domain.RolePrefill].Suggested, got.Roles[domain.RoleDecode].Suggested)
		for _, role := range []string{domain.RolePrefill, domain.RoleDecode} {
			xs[role] = append(xs[role], got.Roles[role].Suggested)
		}
	}
	t.Logf("prefill/decode X per cycle: %s", trace.String())
	decode := xs[domain.RoleDecode]
	level := decode[shChangeAt-1]
	if level >= slDecodes-1 {
		t.Fatalf("premise: decode settles under its running count before the change (X %d, running %d)", level, slDecodes)
	}
	after := decode[shChangeAt:]
	if hi := slices.Max(after); hi > level+1 {
		t.Errorf("a shape hold ordered decode up from %d to %d (running %d) on a load that did not move: %v",
			level, hi, slDecodes, decode[shChangeAt-1:])
	}
}
