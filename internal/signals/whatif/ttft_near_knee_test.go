package whatif

import (
	"reflect"
	"testing"
)

// The near-knee guard (#489) declines a TTFT at or past its share of the
// prefill knee, NearKneeGuarded, and changes nothing else: under the share,
// and with the guard off, every figure is the one priced without it, and a
// rate the model already refuses keeps its own refusal. Question 1 does not
// move.
//
// Negative control: with nearKnee returning nil (the guard not wired), the
// "past the share" cases fail.
func TestNearKneeGuard_DeclinesPastItsShare(t *testing.T) {
	off := measuredFleet(0.04)
	knee := mustTTFT(t, ttftAt(t, off, 1, 0)).PrefillKnee
	if !(knee > 0) {
		t.Fatalf("the fixture prices no prefill knee: %g", knee)
	}
	on := off
	on.NearKneeGuard = 0.85
	for _, c := range []struct {
		share   float64
		decline bool
	}{{0.5, false}, {0.84, false}, {0.85, true}, {0.95, true}} {
		rate := c.share * knee
		for _, q := range []float64{0, 0.9} {
			want := TTFTAt(off, rate, q)
			got := TTFTAt(on, rate, q)
			if !c.decline {
				if !reflect.DeepEqual(want, got) {
					t.Errorf("share %g q %g: under the guard the figure moved: %v against %v", c.share, q, got, want)
				}
				continue
			}
			if _, ok := want.(TTFT); !ok {
				t.Fatalf("share %g q %g: off, the fixture refuses (%v): no figure to decline", c.share, q, want)
			}
			u, ok := got.(Unanswerable)
			if !ok || u.Reason != NearKneeGuarded {
				t.Errorf("share %g q %g: want NearKneeGuarded, got %v", c.share, q, got)
			}
		}
	}
	// At the knee the model's own refusal stands.
	if u, ok := TTFTAt(on, knee*1.01, 0).(Unanswerable); !ok || u.Reason != Saturated {
		t.Errorf("past the knee: want Saturated, got %v", TTFTAt(on, knee*1.01, 0))
	}
	// Question 1 does not move.
	target := TTFTTarget{Seconds: 0.2}
	if a, b := RateForTTFT(off, target), RateForTTFT(on, target); !reflect.DeepEqual(a, b) {
		t.Errorf("the rate answer moved: %v against %v", b, a)
	}
}

// The share is checked: 0 is off, a share under 1 is a guard, anything else
// is refused.
func TestCheckNearKneeGuard(t *testing.T) {
	for share, ok := range map[float64]bool{0: true, 0.85: true, 0.999: true, 1: false, 1.5: false, -0.1: false} {
		if err := CheckNearKneeGuard(share); (err == nil) != ok {
			t.Errorf("share %g: err %v, want ok %v", share, err, ok)
		}
	}
}
