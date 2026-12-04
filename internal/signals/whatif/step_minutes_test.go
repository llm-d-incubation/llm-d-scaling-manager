package whatif

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// minutesOf is a Prefill's step-minute mixture of minutes at rates, each
// holding an equal share of the step's time: its request share is its rate's.
func minutesOf(rates ...float64) ([MaxStepMinutePoints]LoadPoint, int) {
	var out [MaxStepMinutePoints]LoadPoint
	var tot float64
	for _, r := range rates {
		tot += r
	}
	for i, r := range rates {
		out[i] = LoadPoint{Load: r, Rate: r, Share: r / tot}
	}
	return out, len(rates)
}

// stepMinuteFleets is the fleets the step-minute tests price on: processor
// sharing at a narrow and a wide prompt (the wide one the larger of it and
// first come, SpreadBeyondProcessorSharing) and first come.
func stepMinuteFleets() map[string]TTFTFleet {
	fcfs := psFleet(0.5, 1)
	fcfs.ProcessorSharing = false
	return map[string]TTFTFleet{"ps": psFleet(0.0577, 1), "ps-wide": psFleet(3, 1), "fcfs": fcfs, "fcfs-narrow": func() TTFTFleet {
		f := psFleet(0.0577, 1)
		f.ProcessorSharing = false
		return f
	}()}
}

// One minute at the step's rate is the step priced at its mean, to the bit:
// the mixture's off path and its one-point path are one price.
func TestStepMinutes_OneMinuteAtTheMeanIsTheStepMean(t *testing.T) {
	for name, fl := range stepMinuteFleets() {
		knee := lowerKnee(t, fl)
		one := fl
		one.Prefill.StepMinutes, one.Prefill.NStepMinutes = minutesOf(1)
		for _, share := range []float64{0.2, 0.5, 0.8, 0.93} {
			for _, q := range []float64{0, 0.9, 0.95} {
				a, b := psTTFT(t, fl, share*knee, q), psTTFT(t, one, share*knee, q)
				if a.Seconds != b.Seconds || a.Parts.EngineWait != b.Parts.EngineWait {
					t.Errorf("%s at %.2f of the knee, q %g: %.17g s (wait %.17g) with one minute, %.17g s (wait %.17g) without",
						name, share, q, b.Seconds, b.Parts.EngineWait, a.Seconds, a.Parts.EngineWait)
				}
			}
		}
	}
}

// A step whose rate moves reads at least its mean's figure, and above it
// where the queue is convex enough to show (Jensen): the wait and the
// stretch rise faster than the rate, and the busier minute holds more of
// the requests.
func TestStepMinutes_AMovingRateNeverReadsUnderTheMean(t *testing.T) {
	for name, fl := range stepMinuteFleets() {
		knee := lowerKnee(t, fl)
		mix := fl
		mix.Prefill.StepMinutes, mix.Prefill.NStepMinutes = minutesOf(0.8, 1, 1.2)
		for _, share := range []float64{0.1, 0.3, 0.5, 0.7, 0.85, 0.93} {
			for _, q := range []float64{0, 0.5, 0.9, 0.95, 0.99} {
				a, b := psTTFT(t, fl, share*knee, q), psTTFT(t, mix, share*knee, q)
				if b.Seconds < a.Seconds*(1-1e-9) {
					t.Errorf("%s at %.2f of the knee, q %g: the mixture %.6g s, under the step mean's %.6g s", name, share, q, b.Seconds, a.Seconds)
				}
				if share == 0.7 && !(b.Seconds > a.Seconds*(1+1e-4)) {
					t.Errorf("%s at %.2f of the knee, q %g: the mixture %.6g s, not above the step mean's %.6g s", name, share, q, b.Seconds, a.Seconds)
				}
			}
		}
	}
}

// The mixture's mean wait is the minutes' waits weighted by their requests:
// each minute priced on its own at its rate (no margin on V_P, so the
// minutes' plans are the step's), and their EngineWait mixed by share.
func TestStepMinutes_TheMeanWaitIsTheMinutesMixed(t *testing.T) {
	rates, shares := []float64{0.7, 1.1, 1.3}, []float64{0.25, 0.5, 0.25}
	var pts [MaxStepMinutePoints]LoadPoint
	var tot float64
	for i, r := range rates {
		tot += shares[i] * r
	}
	for i, r := range rates {
		pts[i] = LoadPoint{Load: r, Rate: r, Share: shares[i] * r / tot}
	}
	for name, fl := range stepMinuteFleets() {
		knee := lowerKnee(t, fl)
		mix := fl
		mix.Prefill.StepMinutes, mix.Prefill.NStepMinutes = pts, len(rates)
		rate := 0.6 * knee
		var want float64
		for i, r := range rates {
			want += pts[i].Share * psTTFT(t, fl, rate*r, 0).Parts.EngineWait
		}
		got := psTTFT(t, mix, rate, 0).Parts.EngineWait
		nearRel(t, name+" mean wait", got, want, 1e-9)
	}
}

// Near the knee the busiest minute is held under maxLoadUtilization: the
// spread narrows about 1, the time mean stays 1, and the figure is finite
// and never under the step's.
func TestStepMinutes_HeldUnderTheCapNearTheKnee(t *testing.T) {
	var p Prefill
	p.StepMinutes, p.NStepMinutes = minutesOf(0.6, 1, 1.4)
	for _, rho := range []float64{0.5, 0.7, 0.8, 0.9, 0.94} {
		ms := p.stepMinutesAt(rho)
		if len(ms) != 3 {
			t.Fatalf("rho %g: %d minutes, want 3", rho, len(ms))
		}
		var top, timeMean, timeTot, shares float64
		for _, m := range ms {
			top = max(top, m.rate)
			timeMean += m.share / m.rate
			timeTot += m.share / m.rate * m.rate
			shares += m.share
		}
		if rho*top > maxLoadUtilization*(1+1e-12) {
			t.Errorf("rho %g: the busiest minute at %g, past %g", rho, rho*top, maxLoadUtilization)
		}
		nearRel(t, "shares", shares, 1, 1e-12)
		// The time mean of the rates: sum(t_m r_m)/sum(t_m), t_m = share/rate.
		nearRel(t, "time mean", timeTot/timeMean, 1, 1e-12)
	}
	if ms := p.stepMinutesAt(maxLoadUtilization); ms != nil {
		t.Errorf("at the cap: %v, want the step's mean (nil)", ms)
	}
	for name, fl := range stepMinuteFleets() {
		knee := lowerKnee(t, fl)
		mix := fl
		mix.Prefill.StepMinutes, mix.Prefill.NStepMinutes = minutesOf(0.6, 1, 1.4)
		for _, share := range []float64{0.9, 0.95, 0.97} {
			for _, q := range []float64{0, 0.9} {
				a, b := psTTFT(t, fl, share*knee, q), psTTFT(t, mix, share*knee, q)
				if !Finite(b.Seconds) || b.Seconds < a.Seconds*(1-1e-9) {
					t.Errorf("%s at %.2f of the knee, q %g: %g s, against the step mean's %g s", name, share, q, b.Seconds, a.Seconds)
				}
			}
		}
	}
}

// A window of minutes moving about each block's mean reads that spread; the
// points hold every request, at most MaxStepMinutePoints, in order, and the
// busier minutes carry more of the requests than of the time.
func TestStepMinuteWindow_ReadsTheModulation(t *testing.T) {
	var w StepMinuteWindow
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	for i := range 2 * 60 * 4 {
		at := start.Add(time.Duration(i) * 15 * time.Second)
		w.NoteAt(at, 40*(1+0.3*math.Sin(2*math.Pi*float64(i)/20)))
	}
	pts, n, blocks := w.Mixture()
	if blocks != 24 {
		t.Errorf("%d blocks of 5 minutes in 2 hours, want 24", blocks)
	}
	if n == 0 || n > MaxStepMinutePoints {
		t.Fatalf("%d points", n)
	}
	var shares, req, timeTot, timeRate float64
	for i, m := range pts[:n] {
		if i > 0 && m.Rate < pts[i-1].Rate {
			t.Errorf("point %d at %g after %g: not in order", i, m.Rate, pts[i-1].Rate)
		}
		shares += m.Share
		req += m.Share * m.Rate
		timeTot += m.Share / m.Rate
		timeRate += m.Share
	}
	nearRel(t, "shares", shares, 1, 1e-12)
	nearRel(t, "time mean", timeRate/timeTot, 1, 0.01)
	if pts[n-1].Rate < 1.25 || pts[0].Rate > 0.75 {
		t.Errorf("points from %g to %g, want the 0.7-1.3 swing", pts[0].Rate, pts[n-1].Rate)
	}
	if !(req > 1.03) {
		t.Errorf("the request-weighted rate %g, want above 1 (E[r^2]/E[r] about 1.045)", req)
	}
}

// A steady rate read through a minute's counting noise is not a moving
// rate: the narrowing takes the noise out, and the points sit at 1.
func TestStepMinuteWindow_CountingNoiseIsNotAMovingRate(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 11))
	var w StepMinuteWindow
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	const rate = 20.0
	for i := range 6 * 60 * 4 {
		at := start.Add(time.Duration(i) * 15 * time.Second)
		// The variance a rate over a minute read every 15 s carries, m/45.
		w.NoteAt(at, rate+rng.NormFloat64()*math.Sqrt(rate/45))
	}
	pts, n, _ := w.Mixture()
	for _, m := range pts[:n] {
		if math.Abs(m.Rate-1) > 0.03 {
			t.Errorf("a point at %g of the step's rate from noise alone", m.Rate)
		}
	}
	// And a constant rate has no mixture at all.
	var c StepMinuteWindow
	for i := range 60 * 4 {
		c.NoteAt(start.Add(time.Duration(i)*15*time.Second), rate)
	}
	if _, n, _ := c.Mixture(); n != 0 {
		t.Errorf("a constant rate read %d points, want none", n)
	}
}

// Too few blocks read no mixture, a rate that is not positive is not kept,
// and the window holds FrontQueueSpan.
func TestStepMinuteWindow_NeedsBlocksAndHoldsItsSpan(t *testing.T) {
	var w StepMinuteWindow
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	for i := range 20 * 4 {
		w.NoteAt(start.Add(time.Duration(i)*15*time.Second), 10+float64(i%4))
	}
	if _, n, blocks := w.Mixture(); n != 0 || blocks != 4 {
		t.Errorf("20 minutes: %d points from %d blocks, want none from 4", n, blocks)
	}
	w.NoteAt(start.Add(time.Hour), 0)
	w.NoteAt(start.Add(time.Hour), math.NaN())
	if len(w.ats) != 80 {
		t.Errorf("%d cycles kept, want 80: a zero or NaN rate was kept", len(w.ats))
	}
	var long StepMinuteWindow
	for i := range 8 * 60 * 4 {
		long.NoteAt(start.Add(time.Duration(i)*15*time.Second), 10)
	}
	if span := long.ats[len(long.ats)-1].Sub(long.ats[0]); span > FrontQueueSpan {
		t.Errorf("the window spans %s, past %s", span, FrontQueueSpan)
	}
}

// The mixture is a distribution: its parts' weights, and the first-come
// wait's chance of a wait, are the minutes' own mixed by their shares, so a
// quantile of it is a quantile of the step's requests.
func TestStepMinutes_TheMixtureIsADistribution(t *testing.T) {
	var p Prefill
	p.StepMinutes, p.NStepMinutes = minutesOf(0.8, 1, 1.2)
	for name, fl := range stepMinuteFleets() {
		pl, u := fl.plan()
		if u != nil {
			t.Fatalf("%s: %v", name, u)
		}
		rate := 0.6 * lowerKnee(t, fl)
		pf := pl.pf.atRate(rate)
		rho := pf.utilization(rate)
		ms := p.stepMinutesAt(rho)
		mix, _, uu := pf.psStagesMixed(rate, pl.decodePods(), false, ms)
		if uu != nil {
			t.Fatalf("%s: %v", name, uu)
		}
		var sum float64
		for _, w := range mix.w {
			sum += w
		}
		nearRel(t, name+" the parts' weights", sum, 1, 1e-9)
		wait, _, ok := pf.engineWaitMixed(rho, ms)
		if !ok {
			t.Fatalf("%s: no mixed wait", name)
		}
		var pw, want float64
		for _, w := range wait.w {
			pw += w
		}
		for _, m := range ms {
			w, _ := pf.engineWait(rho * m.rate)
			for _, x := range w.w {
				want += m.share * x
			}
		}
		nearRel(t, name+" P(wait)", pw, want, 1e-12)
		single, _ := pf.engineWait(rho)
		var one float64
		for _, x := range single.w {
			one += x
		}
		if !(pw > one) {
			t.Errorf("%s: P(wait) %g with the minutes, not above the step's %g", name, pw, one)
		}
	}
}
