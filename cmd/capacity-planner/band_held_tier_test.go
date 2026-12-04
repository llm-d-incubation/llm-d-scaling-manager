package main

import (
	"slices"
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// heldCycle is a cycle of outputSpreadRun whose decode line the tracker
// holds: fitted at the full tier on cycle 40, held by cycle 50.
const heldCycle = "50"

// Issue llm-d-incubation/llm-d-scaling-manager#565: a line the tracker holds
// is banded at the tier it holds (saturation.SwitchITLBandHeldTier), from
// the readings of the cycle it was last fitted on, so its band is a
// bootstrap's (blocks counted) and holds its figure. The negative control is
// the switch off: the held line has no readings of its own to resample, and
// its band is no bootstrap's (only the class's calibrated width, or none).
// No point figure moves; the band may say the line is near the gate. The
// line is the spread gate's (saturation.SwitchITLLineMeanFillSEGate off):
// with the slope's error gate on, cycle 50's line is not a held one.
func TestBandHeldTierSwitch(t *testing.T) {
	args := slices.Concat([]string{"replicas-to-slo", "--recording", outputSpreadRun, "--cycle", heldCycle,
		"--tpot-percentile", "90", "--assume-tpot-ratio", "1.3", "-o", "json"}, workedShape)
	run := func(on bool) wireOutput {
		testReplaySwitches = map[string]map[string]bool{learnreplay.PackageSaturation: {saturation.SwitchITLBandHeldTier: on,
			saturation.SwitchITLLineMeanFillSEGate: false}}
		defer func() { testReplaySwitches = nil }()
		out, code := runCmd(t, args...)
		if code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		return decodeOutput(t, out)
	}
	off, on := run(false), run(true)
	bandFlags := []string{string(whatif.TierUnstable), string(whatif.LineNearGate)}
	pointFlags := func(fs []string) []string {
		return slices.DeleteFunc(slices.Clone(fs), func(f string) bool { return slices.Contains(bandFlags, f) })
	}
	for name, pick := range map[string]func(wireOutput) *wireAnswer{
		"mean": func(o wireOutput) *wireAnswer { return o.Roles[0].Results.MeanTPOT.Answer },
		"p90":  func(o wireOutput) *wireAnswer { return o.Roles[0].Results.PercentileTPOT.Answer },
	} {
		a, b := pick(off), pick(on)
		if a == nil || b == nil {
			t.Fatalf("%s: no TPOT: off %+v, on %+v", name, a, b)
		}
		if !slices.Contains(a.Flags, string(whatif.HeldLine)) {
			t.Fatalf("%s: premise: cycle %s prices a held line; flags %v", name, heldCycle, a.Flags)
		}
		if a.Value != b.Value || !slices.Equal(pointFlags(a.Flags), pointFlags(b.Flags)) {
			t.Errorf("%s: the switch moved the figure: off %v %v, on %v %v", name, a.Value, a.Flags, b.Value, b.Flags)
		}
		if a.Band != nil && a.Band.Blocks > 0 {
			t.Errorf("%s: off: the held line has a bootstrap band %+v", name, *a.Band)
		}
		if b.Band == nil || b.Band.Blocks < 2 {
			t.Fatalf("%s: on: the held line has no bootstrap band: %+v", name, b.Band)
		}
		if !(b.Band.Lo <= b.Value && b.Value <= b.Band.Hi) || !(b.Band.Lo < b.Band.Hi) {
			t.Errorf("%s: on: band [%g, %g] about %g, want a width that holds its figure", name, b.Band.Lo, b.Band.Hi, b.Value)
		}
	}
}
