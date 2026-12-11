package whatif

import "testing"

// A TPOT anchor's scale moves the latency, never the knee the fill measured
// against the rate: at a scale of 0.25 every TPOT is a quarter of the
// unscaled one at the same fill, and the knee is the unscaled knee, not 4
// times it, at one replica and at three; a scale of 2 doubles the TPOT and
// still lowers the knee.
func TestScaledHoldsTheKnee(t *testing.T) {
	for _, n := range []int{1, 3} {
		d := olsSweep()
		d.Replicas = n
		knee := mustAnswer(t, KneeRate(d)).Value
		low := d.Scaled(0.25)
		near(t, "TPOT at fill 0.3, scaled 0.25", low.Line.ITLAt(0.3), 0.25*d.Line.ITLAt(0.3), 1e-15)
		near(t, "knee, scaled 0.25", mustAnswer(t, KneeRate(low)).Value, knee, 1e-9*knee)
		if got := mustAnswer(t, KneeRate(d.Scaled(2))).Value; !(got < knee) {
			t.Errorf("%d replicas: knee scaled 2 = %.6g, want under %.6g", n, got, knee)
		}
		if d.KneeCap != 0 {
			t.Errorf("Scaled changed its receiver")
		}
	}
}
