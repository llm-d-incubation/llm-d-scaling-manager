package whatif

import (
	"fmt"
	"math"
	"slices"
	"testing"
)

// A TPOT anchor's scale under 1 moves the TPOT, not the rate a fill
// carries: at a scale of 0.25 and a headroom of 1, the rate a TPOT target
// allows is never past the knee it is held to. Read on the scaled steps
// the fill's rate is about 4 times the knee, and the planner would read a
// fleet as carrying 4 times what it does. A target the scaled line meets
// below k_full sets the same fill, and a rate no higher than the unscaled
// steps carry there.
func TestRateForTPOT_AScaleUnderOneNeverPassesTheKnee(t *testing.T) {
	for _, n := range []int{1, 3} {
		d := olsSweep()
		d.Replicas = n
		low := d.Scaled(0.25)
		knee := mustAnswer(t, KneeRate(low)).Value
		top := low.full().fill
		for name, target := range map[string]float64{
			"met past k_full":  2 * low.Line.ITLAt(top),
			"met under k_full": low.Line.ITLAt(top / 2),
		} {
			t.Run(fmt.Sprintf("%d replicas %s", n, name), func(t *testing.T) {
				a := mustAnswer(t, RateForTPOT(low, RateQuery{Target: TPOTTarget{Seconds: target}, Headroom: 1}))
				if a.Value > knee*(1+1e-9) {
					t.Errorf("rate %.6g r/s, past the knee %.6g r/s (%.3gx)", a.Value, knee, a.Value/knee)
				}
				if a.Basis.Uncapped > knee*(1+1e-9) {
					t.Errorf("uncapped %.6g r/s, past the knee %.6g r/s", a.Basis.Uncapped, knee)
				}
				want := float64(n) * d.replicaRate(a.Basis.Fill)
				near(t, "rate at the answer's fill, unscaled steps", a.Value, want, 1e-9*want)
			})
		}
	}
}

// Capacity under a TPOT anchor's scale is one figure: at the knee the
// closed-form fill (FillAtRate, fillAtReplicaRate) is the knee's own fill
// (Basis.Fill), and the admission chain's full state completes at the
// knee's rate, for a scale under 1 (read on the unscaled steps) and over 1
// (read on the scaled, slower ones).
func TestScaledCapacityAgreesWithTheKnee(t *testing.T) {
	for _, s := range []float64{0.25, 2} {
		for _, n := range []int{1, 3} {
			t.Run(fmt.Sprintf("scale %g, %d replicas", s, n), func(t *testing.T) {
				d := olsSweep()
				d.Replicas = n
				d = d.Scaled(s)
				k := mustAnswer(t, KneeRate(d))
				lam := k.Value / float64(n)
				fill, ok := d.fillAtReplicaRate(lam)
				if !ok {
					t.Fatalf("no fill at the knee's replica rate %.6g", lam)
				}
				near(t, "fill at the knee", fill, k.Basis.Fill, 1e-9)
				f := mustAnswer(t, FillAtRate(d, k.Value*(1-1e-12)))
				near(t, "FillAtRate just under the knee", f.Value, k.Basis.Fill, 1e-9)
				near(t, "the chain's full state", float64(n)*d.chainMu(d.full().slots), k.Value, 1e-9*k.Value)
				near(t, "saturation fill", d.saturationFill(), k.Basis.Fill, 1e-9)
			})
		}
	}
}

// cpuRow is a measured cpu row whose onset sets a fleet knee of at fleet
// requests a second on n replicas (one core a request a second).
func cpuRow(at float64, n int) ResourceModel {
	return ResourceModel{Component: ComponentEngine, Resource: BoundCPU, Unit: "cores",
		Full:  Limit{By: BoundCPU, Value: 32, Source: LimitStated},
		Onset: Limit{By: BoundCPU, Value: at / float64(n), Source: LimitMeasured},
		Fit:   UseFit{Base: 0, PerRate: 1, OK: true, Points: 20}}
}

// A knee held to the one its steps read unscaled is named by what set that
// knee. At a scale of 0.25 the scaled slots' knee is past a cpu row at twice
// the unscaled knee, which the scaled steps read as their bound; the
// unscaled slots' knee is under the row and sets the knee, so the slots name
// it, not the cpu.
func TestKneeRate_AScaleUnderOneNamesTheUnscaledBound(t *testing.T) {
	d := olsSweep()
	base := mustAnswer(t, KneeRate(d))
	d.Resources = []ResourceModel{cpuRow(2*base.Value, d.Replicas)}
	k := mustAnswer(t, KneeRate(d.Scaled(0.25)))
	near(t, "knee", k.Value, base.Value, 1e-9*base.Value)
	if !slices.Equal(k.Basis.BoundBy, base.Basis.BoundBy) {
		t.Errorf("bound by %v, want the unscaled knee's %v", k.Basis.BoundBy, base.Basis.BoundBy)
	}
}

// At a headroom of 1 the rate a TPOT target allows is held to the knee where
// a resource row sets the knee under the slots': a target met past k_full
// reads the slots' rate there, twice the cpu row's knee, and nothing else
// held it. The answer is the knee's, named by the row, at the fill the
// knee's rate holds; the target's own rate stays Basis.Uncapped.
func TestRateForTPOT_AtHeadroomOneHeldToAResourceKnee(t *testing.T) {
	for _, n := range []int{1, 3} {
		t.Run(fmt.Sprintf("%d replicas", n), func(t *testing.T) {
			d := olsSweep()
			d.Replicas = n
			base := mustAnswer(t, KneeRate(d))
			d.Resources = []ResourceModel{cpuRow(0.5*base.Value, n)}
			knee := mustAnswer(t, KneeRate(d))
			if !slices.Equal(knee.Basis.BoundBy, []Bound{BoundCPU}) {
				t.Fatalf("knee by %v, want cpu", knee.Basis.BoundBy)
			}
			target := 2 * d.Line.ITLAt(d.full().fill)
			a := mustAnswer(t, RateForTPOT(d, RateQuery{Target: TPOTTarget{Seconds: target}, Headroom: 1}))
			if a.Value > knee.Value*(1+1e-12) {
				t.Errorf("rate %.6g r/s, past the knee %.6g r/s [cpu]", a.Value, knee.Value)
			}
			near(t, "rate", a.Value, knee.Value, 1e-9*knee.Value)
			if !slices.Equal(a.Basis.BoundBy, []Bound{BoundCPU}) {
				t.Errorf("bound by %v, want cpu", a.Basis.BoundBy)
			}
			near(t, "fill at the knee's rate", a.Basis.Fill, d.saturationFill(), 1e-12)
			if !(a.Basis.Uncapped > knee.Value) {
				t.Errorf("uncapped %.6g r/s, want the target's own rate past the knee %.6g", a.Basis.Uncapped, knee.Value)
			}
		})
	}
}

// At a headroom of 1, a knee exactly equal to the rate a TPOT target allows
// is a tie: the rate stays the target's, and both bounds are named, the
// target's first. Before, the knee dropped out of the names, and a rate
// the knee holds read as set by the target alone. The cpu row is placed so
// that its knee is the target's rate to the last bit.
func TestRateForTPOT_AtHeadroomOneATieWithTheKneeNamesBoth(t *testing.T) {
	for _, n := range []int{1, 3} {
		t.Run(fmt.Sprintf("%d replicas", n), func(t *testing.T) {
			d := olsSweep()
			d.Replicas = n
			q := RateQuery{Target: TPOTTarget{Seconds: d.Line.ITLAt(0.4)}, Headroom: 1}
			free := mustAnswer(t, RateForTPOT(d, q))
			if !slices.Equal(free.Basis.BoundBy, []Bound{BoundTPOT}) {
				t.Fatalf("bound by %v, want the target alone", free.Basis.BoundBy)
			}
			at, tied := free.Value, false
			for i := 0; i < 16 && !tied; i++ {
				d.Resources = []ResourceModel{cpuRow(at, n)}
				k := mustAnswer(t, KneeRate(d))
				switch {
				case k.Value == free.Value:
					tied = true
				case k.Value < free.Value:
					at = math.Nextafter(at, math.Inf(1))
				default:
					at = math.Nextafter(at, 0)
				}
			}
			if !tied {
				t.Fatalf("no cpu row near %.17g r/s sets the knee to the target's rate", free.Value)
			}
			a := mustAnswer(t, RateForTPOT(d, q))
			if a.Value != free.Value {
				t.Errorf("rate %.17g, want the target's %.17g", a.Value, free.Value)
			}
			if want := []Bound{BoundTPOT, BoundCPU}; !slices.Equal(a.Basis.BoundBy, want) {
				t.Errorf("bound by %v, want %v", a.Basis.BoundBy, want)
			}
		})
	}
}
