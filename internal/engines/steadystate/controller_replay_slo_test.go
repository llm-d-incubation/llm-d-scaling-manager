package steadystate

import (
	"context"
	"testing"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils"
)

// crSLORun replays three queued cycles of policy, the variant serving
// decode and the replay given slo, and returns the policy the engine
// resolved for the namespace and whether the saturation analyzer reported
// what a TPOT target made of the variant's packing
// (Engine.reportDecodePacking): it reports a variant only where it read a
// target.
func crSLORun(t *testing.T, policy config.ScalingPolicy, slo *config.SLOPolicy) (config.ScalingPolicy, bool) {
	t.Helper()
	start := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	r, err := NewControllerReplay(ControllerReplayOptions{Interval: clCycle, Start: start, SLO: slo})
	if err != nil {
		t.Fatal(err)
	}
	for c := range 3 {
		in := crQueued(4, 0.5, 0)
		in.Config = &policy
		// Decode: the TPOT bound reads decode variants only.
		in.VariantStates[0].Role, in.VariantMetadata[0].Role = domain.RoleDecode, domain.RoleDecode
		if _, err := r.Step(context.Background(), start.Add(time.Duration(c)*clCycle), in); err != nil {
			t.Fatalf("cycle %d: %v", c, err)
		}
	}
	got, ok := r.e.Config.ScalingPolicyEntry(clNS, config.GlobalDefaultsKey)
	if !ok {
		t.Fatal("the replay resolved no policy for the namespace")
	}
	_, packed := r.e.decodePacking[utils.GetNamespacedKey(clNS, clModel)].published[clVariant]
	return got, packed
}

// A recording whose policy sets no SLO is replayed at the SLO the replay is
// given, as a controller configured with it: the target set and the slo
// analyzer listed, so the saturation analyzer reads the TPOT target. Before,
// the replay ran the recorded policy as it was, and a server's
// --tpot-target moved nothing the controller sized. A policy with an SLO of
// its own is replayed at the SLO given in its place, as a controller whose
// SLO someone changed: the panel's SLO is that change.
func TestControllerReplay_ASourceWithNoSLOIsReplayedAtTheGivenOne(t *testing.T) {
	slo := &config.SLOPolicy{TPOT: &config.SLOObjective{Target: config.SLODuration{Duration: 20 * time.Millisecond}}}

	recorded, packed := crSLORun(t, clPolicy(), nil)
	if !recorded.SLO.Empty() || recorded.SLOAnalyzerListed() || packed {
		t.Fatalf("no SLO given: the policy as recorded, want no SLO, slo unlisted and no packing report; got SLO %+v, listed %v, packing %v",
			recorded.SLO, recorded.SLOAnalyzerListed(), packed)
	}

	given, packed := crSLORun(t, clPolicy(), slo)
	if given.SLO == nil || given.SLO.TPOT == nil || given.SLO.TPOT.Target.Duration != 20*time.Millisecond {
		t.Fatalf("SLO given: the replayed policy's SLO is %+v, want TPOT 20ms", given.SLO)
	}
	if !packed {
		t.Fatal("SLO given: the saturation analyzer reported no TPOT packing for the variant: it read no TPOT target")
	}
	if !given.SLOAnalyzerListed() || !given.SaturationListed() {
		t.Fatalf("SLO given: slo listed %v, saturation listed %v, want both", given.SLOAnalyzerListed(), given.SaturationListed())
	}

	own := clPolicy()
	own.SLO = &config.SLOPolicy{TPOT: &config.SLOObjective{Target: config.SLODuration{Duration: 50 * time.Millisecond}}}
	own.Analyzers = append(own.Analyzers, config.AnalyzerScoreConfig{Name: domain.SLOAnalyzerName})
	moved, _ := crSLORun(t, own, slo)
	if moved.SLO == nil || moved.SLO.TPOT == nil || moved.SLO.TPOT.Target.Duration != 20*time.Millisecond {
		t.Fatalf("a policy with its own SLO: replayed at %+v, want the given TPOT 20ms in place of its 50ms", moved.SLO)
	}
	kept, _ := crSLORun(t, own, nil)
	if kept.SLO == nil || kept.SLO.TPOT == nil || kept.SLO.TPOT.Target.Duration != 50*time.Millisecond {
		t.Fatalf("a policy with its own SLO, none given: replayed at %+v, want its own TPOT 50ms", kept.SLO)
	}
}
