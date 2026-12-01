package whatif

import (
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The fit window cut into its steps, as the v2 fits read it: a window of
// cycles a few kilobytes each, reduced to one FitStep a step. The rank
// mixture and the TPOT distribution fit a window of cycles in two parts.
// The first reads each step at its anchor, its last cycle: the anchor's
// router reading, and the cycles of the anchor's measurement window pooled.
// The second reads the whole window pooled: the computed-token and prompt
// histograms every rate is priced at (MixtureWindowFit.Pooled), the output
// lengths (TPOTWindowFit.Inv) and each step's mean rate. A FitStep holds the
// first part as the fits read it, and its bucket's share of the second as
// sums, so a window of FitSteps fits as its cycles fit (FitStepsOf,
// FitMixtureWindowSteps, FitTPOTWindowSteps). The controller's v2 learners
// keep their window so (slo.SwitchV2WindowEvidence), and a ConfigMap per
// model keeps it across a restart (EncodeFitWindow).

// FitStep is one step of a fit window, read as the v2 fits read it.
type FitStep struct {
	// Start is the step's bucket (its cycles' time truncated to the step),
	// First its first cycle's time and At its anchor's, the last cycle.
	// Cycles is the cycles in the bucket.
	Start, First, At time.Time
	Cycles           int
	// Mixture is the step as the rank mixture fits it, its router TTFT set
	// (mixtureStepAt), where MixtureSkip is MixtureStepFitted; Even the
	// ranks of its window's last cycle recorded with no rate of their own.
	Mixture     MixtureStep
	MixtureSkip MixtureSkip
	Even        int
	// Computed and Prompt are the bucket's cycles' prefill histograms,
	// summed over them: the window's pooled histograms are their sum over
	// the steps over the window's cycles.
	Computed, Prompt map[float64]float64
	// TPOT is the step as the TPOT distribution fits it (RouterTPOTStepAt),
	// where TPOTOK. RateSum and RateN are the bucket's known arrival rates
	// summed and counted, MeanRunning and Accepted the anchor's decode
	// reading (Accepted where AcceptedOK).
	TPOT        TPOTDistStep
	TPOTOK      bool
	RateSum     float64
	RateN       int
	MeanRunning float64
	Accepted    float64
	AcceptedOK  bool
	// Output is the bucket's cycles' output-length histograms summed, and
	// GroupCV2 the CV^2 of each cycle's decode groups summed over the
	// GroupN cycles that read two groups or more.
	Output   map[float64]float64
	GroupCV2 float64
	GroupN   int
	// RouterTPOT is the anchor's router TPOT histogram (TPOTWindowOf),
	// where RouterTPOTOK: the default model's R_q read from the window.
	RouterTPOT   TPOTWindow
	RouterTPOTOK bool
}

// FitStepsOf is cycles cut into steps of step, in time order, each read as
// the v2 fits read it. Each step's anchor window may reach into the bucket
// before it: cycles holds that bucket's cycles too where it holds the step's
// (a caller keeping a window's last steps as cycles keeps them so).
func FitStepsOf(cycles []FitCycle, step time.Duration) []FitStep {
	cycles = sortedByTime(cycles)
	order, anchors := stepAnchors(cycles, step)
	out := make([]FitStep, len(order))
	at := make(map[time.Time]int, len(order))
	for i, k := range order {
		at[k] = i
		out[i].Start = k
	}
	for i := range cycles {
		c := &cycles[i]
		s := &out[at[c.At.UTC().Truncate(step)]]
		if s.Cycles == 0 {
			s.First = c.At
		}
		s.Cycles++
		s.Computed = sumBuckets(sumHist(s.Computed, c.Mixture.Computed), c.Mixture.ComputedBuckets)
		s.Prompt = sumBuckets(sumHist(s.Prompt, c.Mixture.Prompt), c.Mixture.PromptBuckets)
		s.Output = sumHist(s.Output, c.Decode.Output)
		if v, ok := GroupCV2(c.Decode.Groups); ok {
			s.GroupCV2 += v
			s.GroupN++
		}
		if c.RateKnown {
			s.RateSum += c.Rate
			s.RateN++
		}
	}
	for i, k := range order {
		a, s := anchors[k], &out[i]
		s.At = cycles[a].At
		s.Mixture, s.MixtureSkip, s.Even = mixtureStepAt(cycles, a)
		s.TPOT, s.TPOTOK = RouterTPOTStepAt(cycles, &cycles[a])
		d := cycles[a].Decode
		s.MeanRunning = d.MeanRunning
		s.Accepted, s.AcceptedOK = acceptedOf(d.Groups)
		s.RouterTPOT, s.RouterTPOTOK = TPOTWindowOf(cycles[a].Router)
	}
	return out
}

// sumBuckets is out with bs added to it by upper bound, as sumHist adds a
// map: a compact cycle's histogram (MixtureCycle.Compact).
func sumBuckets(out map[float64]float64, bs []domain.LatencyBucket) map[float64]float64 {
	for _, b := range bs {
		if out == nil {
			out = make(map[float64]float64, len(bs))
		}
		out[b.UpperBound] += b.Rate
	}
	return out
}

// sumHist is out with h added to it by edge; nil while neither holds one.
func sumHist(out, h map[float64]float64) map[float64]float64 {
	for e, v := range h {
		if out == nil {
			out = make(map[float64]float64, len(h))
		}
		out[e] += v
	}
	return out
}

// FitMixtureWindowSteps is FitMixtureWindow on the window's steps, in time
// order (FitStepsOf): the same fit, every rate priced at the steps' pooled
// histograms. The pooled step holds the computed-token and prompt
// histograms only, which are all Price reads.
func FitMixtureWindowSteps(steps []FitStep, slots int, tolerance float64, sw RankMixtureSwitches) MixtureWindowFit {
	var t mixtureStepTally
	for i := range steps {
		t.add(steps[i].Mixture, steps[i].MixtureSkip, steps[i].Even)
	}
	rq, fitted, err := fitRankMixtureSteps(t, len(steps), slots, sw)
	return mixtureWindowOf(rq, fitted, err, func() MixtureStep { return PooledSteps(steps) }, sw, tolerance)
}

// PooledSteps is the steps' cycles pooled into one step at the last
// anchor: each histogram the mean of the cycles' (MixtureStepOf).
func PooledSteps(steps []FitStep) MixtureStep {
	out := MixtureStep{Computed: map[float64]float64{}, Prompt: map[float64]float64{}, Queue: map[float64]float64{}}
	n := 0
	for i := range steps {
		n += steps[i].Cycles
	}
	if len(steps) > 0 {
		out.At = steps[len(steps)-1].At
	}
	if n == 0 {
		return out
	}
	for i := range steps {
		for e, v := range steps[i].Computed {
			out.Computed[e] += v
		}
		for e, v := range steps[i].Prompt {
			out.Prompt[e] += v
		}
	}
	for e := range out.Computed {
		out.Computed[e] /= float64(n)
	}
	for e := range out.Prompt {
		out.Prompt[e] /= float64(n)
	}
	return out
}

// FitTPOTWindowSteps is FitTPOTWindow on the window's steps, in time order
// (FitStepsOf): the same fit, every rate priced at the steps' pooled output
// lengths. A step carries no lengths of its own (TPOTDistStep.Law), so the
// per-length mixture fits each step at its E[1/(L-1)].
func FitTPOTWindowSteps(steps []FitStep, slots, spec int, model string, minSteps int) TPOTWindowFit {
	q, least := newTPOTDistFitted(slots, spec, model, minSteps)
	var fitted []TPOTDistStep
	var accepted []float64
	busiest := 0.0
	for i := range steps {
		s := &steps[i]
		if !s.TPOTOK {
			continue
		}
		fitted = append(fitted, s.TPOT)
		if s.RateN > 0 {
			q.StepRates = append(q.StepRates, s.RateSum/float64(s.RateN))
		}
		busiest = max(busiest, s.MeanRunning)
		if s.AcceptedOK {
			accepted = append(accepted, s.Accepted)
		}
	}
	tq := q.fitSteps(fitted, accepted, busiest, least, slots, spec)
	return tpotWindowOf(tq, func() (float64, float64, []LengthGroup, bool) {
		var output map[float64]float64
		g2, n := 0.0, 0
		for i := range steps {
			output = sumHist(output, steps[i].Output)
			g2 += steps[i].GroupCV2
			n += steps[i].GroupN
		}
		if n > 0 {
			g2 /= float64(n)
		}
		inv, ok := InverseOutputLength(output)
		var law []LengthGroup
		if ok && tq.PerLength {
			law, _ = OutputLengthLaw(output)
		}
		return inv, g2, law, ok
	})
}

// RouterTPOTWindowsOf is the router TPOT histogram of each step's anchor
// that read one (TPOTWindowOf): the windows the default model's R_q is read
// from (TPOTRatioFromWindows). The anchors' windows of a router that
// measures over the step tile the window without overlap.
func RouterTPOTWindowsOf(steps []FitStep) []TPOTWindow {
	var out []TPOTWindow
	for i := range steps {
		if steps[i].RouterTPOTOK {
			out = append(out, steps[i].RouterTPOT)
		}
	}
	return slices.Clip(out)
}
