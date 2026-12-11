package whatif

import (
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// A TPOT anchor's scale moves the latency, never the knee the fill measured
// against the rate: at a scale of 0.25 every TPOT is a quarter of the
// unscaled one at the same fill, and the knee is the unscaled knee, not 4
// times it, at one replica and at three, with a prefill share and without;
// a scale of 2 doubles the TPOT and still lowers the knee.
func TestScaledHoldsTheKnee(t *testing.T) {
	for _, share := range []bool{false, true} {
		for _, n := range []int{1, 3} {
			d := olsSweep()
			d.Replicas = n
			if share {
				d.Prefill = PrefillShare{SecPerToken: 2e-5, TokensPerRequest: 4000}
			}
			knee := mustAnswer(t, KneeRate(d)).Value
			low := d.Scaled(0.25)
			near(t, "TPOT at fill 0.3, scaled 0.25", low.Line.ITLAt(0.3), 0.25*d.Line.ITLAt(0.3), 1e-15)
			near(t, "knee, scaled 0.25", mustAnswer(t, KneeRate(low)).Value, knee, 1e-9*knee)
			if got := mustAnswer(t, KneeRate(d.Scaled(2))).Value; !(got < knee) {
				t.Errorf("share %v, %d replicas: knee scaled 2 = %.6g, want under %.6g", share, n, got, knee)
			}
			near(t, "knee, scaled 0.5 twice", mustAnswer(t, KneeRate(d.Scaled(0.5).Scaled(0.5))).Value, knee, 1e-9*knee)
			if d.StepScale != 0 {
				t.Errorf("Scaled changed its receiver")
			}
		}
	}
}

// The unscaled knee a scaled Decode is held to is read off the Decode as it
// stands: a replica count set after the scale, or a resample's line (scaled
// as the point's is), is held to its own unscaled knee, the same as the
// Decode scaled after the change; never to the knee of the Decode that was
// scaled.
func TestScaledKneeFollowsTheDecode(t *testing.T) {
	d := olsSweep()
	low := d.Scaled(0.25)
	low.Replicas = 4
	four := d
	four.Replicas = 4
	want := mustAnswer(t, KneeRate(four)).Value
	near(t, "knee at 4 replicas, set after the scale", mustAnswer(t, KneeRate(low)).Value, want, 1e-9*want)

	// A resample with a steeper line than the point's: its own unscaled
	// knee is under the point's, and it is held there, not at the point's.
	steep := itl.Model{A: 2 * d.Line.A, B: d.Line.B}
	r := d
	r.Line = steep
	own := mustAnswer(t, KneeRate(r)).Value
	if point := mustAnswer(t, KneeRate(d)).Value; !(own < point) {
		t.Fatalf("resample knee %.6g, want under the point's %.6g", own, point)
	}
	scaled := d.Scaled(0.25)
	scaled.Line = itl.Model{A: 0.25 * steep.A, B: 0.25 * steep.B}
	near(t, "resample knee, scaled 0.25", mustAnswer(t, KneeRate(scaled)).Value, own, 1e-9*own)
}
