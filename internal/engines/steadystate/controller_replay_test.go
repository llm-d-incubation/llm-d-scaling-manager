package steadystate

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
)

// crQueued is a crafted cycle of the closed-loop harness's variant: n Ready
// replicas at fill k, each with queue requests waiting.
func crQueued(n int, k float64, queue int) domain.AnalyzerInput {
	since := time.Date(2026, 11, 2, 8, 0, 0, 0, time.UTC)
	rows := make([]domain.ReplicaMetrics, n)
	for i := range rows {
		rows[i] = clRow(fmt.Sprintf("%s-%03d", clVariant, i), k, clB*(1+k), queue, 2, since)
	}
	policy := clPolicy()
	return domain.AnalyzerInput{ModelID: clModel, Namespace: clNS, ReplicaMetrics: rows, Config: &policy,
		VariantStates: []domain.VariantReplicaState{{VariantName: clVariant, Role: domain.RoleBoth, CurrentReplicas: n,
			DesiredReplicas: n, GPUsPerReplica: 1, AcceleratorName: "NVIDIA-H100-80GB-HBM3"}},
		VariantMetadata: []domain.VariantMetadata{{VariantName: clVariant, Role: domain.RoleBoth, Cost: 1, ModelID: clModel,
			Namespace: clNS, AcceleratorName: "NVIDIA-H100-80GB-HBM3", GPUsPerReplica: 1}}}
}

// crRun replays cycles of in on a controller as shipped, its config first
// changed by set where given, and returns each cycle, with its decode X/Y
// as a trace.
func crRun(t *testing.T, set func(*config.Config), cycles int, in func(c int) domain.AnalyzerInput) (string, []ControllerReplayCycle) {
	t.Helper()
	start := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	r, err := NewControllerReplay(ControllerReplayOptions{Interval: clCycle, Start: start})
	if err != nil {
		t.Fatal(err)
	}
	if set != nil {
		set(r.e.Config)
	}
	out := make([]ControllerReplayCycle, 0, cycles)
	var trace strings.Builder
	for c := range cycles {
		got, err := r.Step(context.Background(), start.Add(time.Duration(c)*clCycle), in(c))
		if err != nil {
			t.Fatalf("cycle %d: %v", c, err)
		}
		out = append(out, got)
		d := got.Roles[domain.RoleDecode]
		fmt.Fprintf(&trace, "%d/%d ", d.Suggested, d.Provided)
	}
	return trace.String(), out
}

// The driver decides: a queued fleet past its threshold is ordered up, and
// both X and Y are read on every decided cycle.
func TestControllerReplay_AQueuedFleetIsOrderedUp(t *testing.T) {
	trace, cycles := crRun(t, nil, 30, func(int) domain.AnalyzerInput { return crQueued(4, 0.79, 20) })
	t.Logf("X/Y: %s", trace)
	last := cycles[len(cycles)-1]
	if !last.Decided {
		t.Fatal("the last cycle was not decided")
	}
	if d := last.Roles[domain.RoleDecode]; d.Provided <= 4 || d.Suggested < d.Provided {
		t.Fatalf("a fleet queued past its threshold: X %d, Y %d, want Y above the 4 running and X at least Y", d.Suggested, d.Provided)
	}
}

// crDescent is 8 running replicas descending: three cycles at fill 0.25,
// which order 4, then two at 0.30, which order 5 from a cold start.
func crDescent(c int) domain.AnalyzerInput {
	if c < 3 {
		return crQueued(8, 0.25, 0)
	}
	return crQueued(8, 0.30, 0)
}

// The sticky scale-down hold runs, and a constructor default flipped changes
// what the driver orders: with the hold on (LLMSM_STICKY_SCALE_DOWN, on as
// shipped) the descent's 4 is held through the 0.30 cycles; off, they order
// 5, as a cold start at 0.30 does.
func TestControllerReplay_AFlippedDefaultChangesXAndY(t *testing.T) {
	shipped, _ := crRun(t, nil, 5, crDescent)
	cold, _ := crRun(t, nil, 1, func(int) domain.AnalyzerInput { return crQueued(8, 0.30, 0) })
	flipped, _ := crRun(t, func(c *config.Config) { config.SetStickyScaleDownForTest(c, false) }, 5, crDescent)
	t.Logf("shipped:  %s", shipped)
	t.Logf("hold off: %s", flipped)
	t.Logf("cold at 0.30: %s", cold)
	if want := "4/4 4/4 4/4 4/4 4/4 "; shipped != want {
		t.Fatalf("shipped %q, want the descent held at 4: %q", shipped, want)
	}
	if want := "4/4 4/4 4/4 5/5 5/5 "; flipped != want {
		t.Fatalf("hold off %q, want %q", flipped, want)
	}
	again, _ := crRun(t, nil, 5, crDescent)
	if again != shipped {
		t.Fatalf("two replays of the same cycles differ:\n%s\n%s", shipped, again)
	}
}

// noITL is a crafted cycle whose rows read no ITL: the line learns nothing.
func noITL(int) domain.AnalyzerInput {
	in := crQueued(4, 0.5, 0)
	for i := range in.ReplicaMetrics {
		in.ReplicaMetrics[i].AvgITL, in.ReplicaMetrics[i].AvgITLKnown = 0, false
	}
	return in
}

// itlPriced says the replay's ITL line prices every variant of the
// harness's model that reports one, and whether any reports one.
func itlPriced(r *ControllerReplay) (priced, reported bool) {
	priced = true
	for _, rep := range r.sat.LearnerReports()[clNS+"|"+clModel] {
		if rep.Learner == learn.ITL {
			reported = true
			priced = priced && rep.PricingKey != ""
		}
	}
	return priced, reported
}

// A replay with no seed marks a cycle a warm-up while it learns the ITL
// line: readings offered, no line yet. It stops on the cycle the line
// prices the variant, for good. A fleet that offers no ITL reading has
// nothing to learn and is no warm-up; one restored before its first cycle
// marks none.
func TestControllerReplay_WarmUpWithoutASeedOnly(t *testing.T) {
	_, idle := crRun(t, nil, 3, noITL)
	for c, got := range idle {
		if got.WarmUp {
			t.Fatalf("cycle %d: an unseeded replay with no ITL reading to learn from is marked warm-up", c)
		}
	}
	start := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	cold, err := NewControllerReplay(ControllerReplayOptions{Interval: clCycle, Start: start})
	if err != nil {
		t.Fatal(err)
	}
	usable := -1
	for c := range 40 {
		got, err := cold.Step(context.Background(), start.Add(time.Duration(c)*clCycle), crQueued(4, 0.5, 0))
		if err != nil {
			t.Fatal(err)
		}
		priced, reported := itlPriced(cold)
		if !reported {
			t.Fatalf("premise: cycle %d has no ITL report", c)
		}
		if priced && usable < 0 {
			usable = c
		}
		if want := usable < 0; got.WarmUp != want {
			t.Fatalf("cycle %d: warm-up %v, want %v (the line is usable from cycle %d, -1 not yet)", c, got.WarmUp, want, usable)
		}
	}
	if usable <= 0 {
		t.Fatalf("premise: the line is usable from cycle %d of 40; the test needs some warm-up cycles and an end", usable)
	}
	t.Logf("warm-up on cycles 0..%d, the line usable from cycle %d", usable-1, usable)
	r, err := NewControllerReplay(ControllerReplayOptions{Interval: clCycle, Start: time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	r.Restore(start, saturation.LearnedState{})
	got, err := r.Step(context.Background(), time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC), noITL(0))
	if err != nil {
		t.Fatal(err)
	}
	if got.WarmUp {
		t.Fatal("a seeded replay marked its first cycle warm-up")
	}
}

// An unknown package or switch is refused, not ignored.
func TestControllerReplay_RefusesAnUnknownSwitch(t *testing.T) {
	for _, sw := range []map[string]map[string]bool{
		{"nosuch": {"x": true}},
		{ReplayPackageSaturation: {"no-such-switch": true}},
	} {
		if _, err := NewControllerReplay(ControllerReplayOptions{Switches: sw}); err == nil {
			t.Errorf("%v: no error", sw)
		}
	}
}

// The planner's recipe sets on the replayed controller: every package it
// names is one the driver knows, under the same name.
func TestControllerReplay_TakesThePlannersRecipe(t *testing.T) {
	for _, p := range []string{learnreplay.PackageSaturation, learnreplay.PackageSLO, learnreplay.PackageCapacity, learnreplay.PackageSettle} {
		switch p {
		case ReplayPackageSaturation, ReplayPackageSLO, ReplayPackageCapacity, ReplayPackageSettle:
		default:
			t.Errorf("learnreplay package %q has no controller replay package", p)
		}
	}
	if _, err := NewControllerReplay(ControllerReplayOptions{Switches: learnreplay.PlannerSwitches()}); err != nil {
		t.Fatal(err)
	}
}

// withState is in with set applied to its variant state.
func withState(in domain.AnalyzerInput, set func(*domain.VariantReplicaState)) domain.AnalyzerInput {
	for i := range in.VariantStates {
		set(&in.VariantStates[i])
	}
	return in
}

// The replay floors and caps a variant at its recorded minReplicas and
// maxReplicas, as the controller's optimizer does. A descent whose ask is 4
// (crDescent's first cycles) replays at 6/6 under a floor of 6. A queued
// fleet of 4 whose ask is 8 replays at 8/5 under a ceiling of 5: X before
// the ceiling, Y after it.
func TestControllerReplay_TheRecordedBoundsHoldXAndY(t *testing.T) {
	six, five := 6, 5
	queued := func(int) domain.AnalyzerInput { return crQueued(4, 0.79, 20) }
	free, _ := crRun(t, nil, 2, crDescent)
	floored, _ := crRun(t, nil, 2, func(c int) domain.AnalyzerInput {
		return withState(crDescent(c), func(s *domain.VariantReplicaState) { s.MinReplicas = &six })
	})
	up, _ := crRun(t, nil, 2, queued)
	capped, _ := crRun(t, nil, 2, func(c int) domain.AnalyzerInput {
		return withState(queued(c), func(s *domain.VariantReplicaState) { s.MaxReplicas = &five })
	})
	t.Logf("descent %s, floor 6 %s; queued %s, ceiling 5 %s", free, floored, up, capped)
	if want := "4/4 4/4 "; free != want {
		t.Fatalf("premise: the descent unbounded %q, want %q", free, want)
	}
	if want := "6/6 6/6 "; floored != want {
		t.Fatalf("floor 6: %q, want %q", floored, want)
	}
	if want := "8/8 8/8 "; up != want {
		t.Fatalf("premise: the queued fleet unbounded %q, want %q", up, want)
	}
	if want := "8/5 8/5 "; capped != want {
		t.Fatalf("ceiling 5: %q, want %q", capped, want)
	}
}

// A model the recorded controller held passive (Y published in mode
// passive) gets no sticky scale-down hold, as in the controller: the descent
// orders 5 at 0.30 where an active model's 4 is held. A mode of active
// keeps the hold.
func TestControllerReplay_APassiveModelGetsNoStickyHold(t *testing.T) {
	mode := func(m string) func(int) domain.AnalyzerInput {
		return func(c int) domain.AnalyzerInput {
			return withState(crDescent(c), func(s *domain.VariantReplicaState) {
				s.Controller = &domain.ControllerReading{Mode: m}
			})
		}
	}
	active, _ := crRun(t, nil, 5, mode(constants.ReplicasModeActive))
	passive, _ := crRun(t, nil, 5, mode(constants.ReplicasModePassive))
	t.Logf("active %s; passive %s", active, passive)
	if want := "4/4 4/4 4/4 4/4 4/4 "; active != want {
		t.Fatalf("active %q, want the descent held at 4: %q", active, want)
	}
	if want := "4/4 4/4 4/4 5/5 5/5 "; passive != want {
		t.Fatalf("passive %q, want no hold: %q", passive, want)
	}
}
