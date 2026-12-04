package learnreplay

import (
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A held line is banded from the fit carried for its variant only when it is
// that line, and only with saturation.SwitchITLBandHeldTier on: a line at any
// other tier has readings of its own, and a held line that is not the line
// carried (another A, or another B) would be banded about a line it is not.
// The negative control is the switch off: nothing is carried.
func TestHeldBandFor_CarriesOnlyTheHeldLine(t *testing.T) {
	line := itl.Model{A: 0.04, B: 0.009}
	carried := map[string]HeldBand{"decode": {Tier: whatif.TierOLS, Line: line, Baseline: line.B,
		Readings: itl.KeyReadings{All: []itl.Observation{{K: 0.3, ITLSec: line.ITLAt(0.3)}}}}}
	for _, c := range []struct {
		name string
		v    VariantState
		on   bool
		want bool
	}{
		{"held, the same line", VariantState{Variant: "decode", Tier: whatif.TierHeld, Line: line}, true, true},
		{"negative control: the switch off", VariantState{Variant: "decode", Tier: whatif.TierHeld, Line: line}, false, false},
		{"held, another A", VariantState{Variant: "decode", Tier: whatif.TierHeld, Line: itl.Model{A: 0.05, B: line.B}}, true, false},
		{"held, another B", VariantState{Variant: "decode", Tier: whatif.TierHeld, Line: itl.Model{A: line.A, B: 0.006}}, true, false},
		{"not held", VariantState{Variant: "decode", Tier: whatif.TierPinnedB, Line: line}, true, false},
		{"another variant", VariantState{Variant: "other", Tier: whatif.TierHeld, Line: line}, true, false},
	} {
		got := heldBandFor(c.v, carried, c.on)
		if (got != nil) != c.want {
			t.Errorf("%s: carried %v, want %v", c.name, got != nil, c.want)
			continue
		}
		if got != nil && (got.Tier != whatif.TierOLS || got.Line != line || len(got.Readings.All) != 1) {
			t.Errorf("%s: carried %+v, want the OLS fit's", c.name, *got)
		}
	}
	// A copy: what a state carries does not move with the map.
	got := heldBandFor(VariantState{Variant: "decode", Tier: whatif.TierHeld, Line: line}, carried, true)
	got.Tier = whatif.TierPinnedB
	if carried["decode"].Tier != whatif.TierOLS {
		t.Error("the state's held band aliases the replay's")
	}
}
