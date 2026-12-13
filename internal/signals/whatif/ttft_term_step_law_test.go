package whatif

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
)

// The decode step law (prefill/decode_step_law.go): decode's part of a TTFT is
// x0 + x1*P + k*tau, tau the decode step at the load. The truths below are the
// shape the 15 units of a P/D fleet read, not their figures: x0 under zero,
// a transfer per whole-prompt token, k steps.

var lawT0 = time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)

// priorK is prefill.StepCountPrior, stated as a figure so that the test reads
// the same on a tree without it.
const priorK = 7.4

// lawTruth is D in seconds at a whole prompt of p tokens and a step of tau
// seconds.
type lawTruth struct{ x0, x1, k float64 }

func (l lawTruth) at(p, tau float64) float64 { return l.x0 + l.x1*p + l.k*tau }

// lawRow is a quiet decode row read at step tau (its AvgITL) and prompt p,
// accepted drafts a step speculating, its TTFT the truth plus a jitter of at
// most 2 ms that no fit term can absorb.
func lawRow(pod string, l lawTruth, p, tau, accepted float64, i int) domain.ReplicaMetrics {
	return domain.ReplicaMetrics{
		PodName: pod, Ready: true, AvgTTFT: l.at(p, tau) + 0.002*math.Sin(1.7*float64(i)), AvgTTFTKnown: true,
		AvgITL: tau, AvgITLKnown: true, RequestRate: 5, RequestRateKnown: true,
		AvgInputTokensRecent: p, AvgInputTokens: p, CapacityQueueKnown: true,
		SpecAcceptedPerStep: accepted, SpecAcceptedPerStepKnown: accepted > 0,
	}
}

// feedLaw gives w minutes rows from minute from on, one a minute: the prompt
// cycles over 40k to 120k whole tokens and the step over steps.
func feedLaw(w *prefill.DecodeTermWindow, from, minutes int, l lawTruth, steps []float64, accepted float64, perToken bool) {
	prompts := []float64{40000, 70000, 95000, 120000}
	for i := from; i < from+minutes; i++ {
		row := lawRow("d", l, prompts[i%len(prompts)], steps[i%len(steps)], accepted, i)
		w.Observe(prefill.DecodeTermCycle{Now: lawT0.Add(time.Duration(i) * time.Minute), Decode: []domain.ReplicaMetrics{row},
			PromptTokens: 5000, SpeculatingHeld: true, ITLPerToken: perToken})
	}
}

// termD is D as the term prices it at a whole prompt of p tokens and the line
// at itl: its engine part at p and its step part (termPlan.at).
func termD(d DecodeTerm, p, itl float64) float64 {
	fixed, perToken := d.EngineAt(p, 0)
	return fixed + perToken*p + d.PerStep*max(itl-d.FromITL, 0)
}

// Load that has not moved, so no slope of its own: the term must still rise
// with the step time at the priced load by k steps, on a speculating engine
// whose line is per token as on one read per step, and stand at the law there.
func TestDecodeStepLaw_TheTermRisesWithTheStepTimeAtLoad(t *testing.T) {
	truth := lawTruth{x0: -0.03, x1: 2.34e-6, k: priorK}
	quiet := []float64{0.030, 0.032, 0.034}
	for _, tc := range []struct {
		name     string
		accepted float64
		perToken bool
	}{{"one token a step", 0, false}, {"speculating, line per token", 2.5, true}} {
		t.Run(tc.name, func(t *testing.T) {
			w := prefill.NewDecodeTermWindow()
			feedLaw(w, 0, 60, truth, quiet, tc.accepted, tc.perToken)
			d := TermFromEstimate(w.Estimate())
			require.False(t, d.EngineOmitted)
			tokens := 1.0
			if tc.perToken {
				tokens = 1 + tc.accepted
			}
			// The line reads a step over the tokens it emits where it is per
			// token; the step at load is 60 ms, twice the quiet one.
			lo, hi := termD(d, 80000, 0.032/tokens), termD(d, 80000, 0.060/tokens)
			assert.InDelta(t, truth.k, (hi-lo)/(0.060-0.032), 0.3, "seconds of D per second of step, the steps before the first token")
			assert.InDelta(t, truth.at(80000, 0.060), hi, 0.010, "D at the loaded step")
		})
	}
}

// The prompt moves while load does not: the term must carry the transfer per
// whole-prompt token, not a figure held at one prompt.
func TestDecodeStepLaw_TheTermUsesThePromptTransfer(t *testing.T) {
	truth := lawTruth{x0: -0.03, x1: 2.34e-6, k: priorK}
	w := prefill.NewDecodeTermWindow()
	feedLaw(w, 0, 60, truth, []float64{0.030, 0.032, 0.034}, 0, false)
	d := TermFromEstimate(w.Estimate())
	assert.Zero(t, d.Engine.HeldPromptTokens)
	assert.InDelta(t, truth.x1, d.Engine.PerToken, 0.05*truth.x1, "transfer per whole-prompt token")
	for _, p := range []float64{20000, 80000, 150000} {
		assert.InDelta(t, truth.at(p, 0.032), termD(d, p, 0.032), 0.010, "D at %v whole-prompt tokens", p)
	}
}

// A new engine configuration is a new deployment: its x1 is its own, read from
// its own rows, not a blend with the one before.
func TestDecodeStepLaw_X1StartsOverOnAConfigChange(t *testing.T) {
	quiet := []float64{0.030, 0.032, 0.034}
	nov := lawTruth{x0: -0.03, x1: 2.34e-6, k: priorK}
	dec := lawTruth{x0: -0.03, x1: 0.30e-6, k: priorK}
	w := prefill.NewDecodeTermWindow()
	w.Under("H100", "--args-a")
	feedLaw(w, 0, 120, nov, quiet, 0, false)
	w.Under("H100", "--args-b")
	feedLaw(w, 120, 20, dec, quiet, 0, false)
	d := TermFromEstimate(w.Estimate())
	assert.InDelta(t, dec.x1, d.Engine.PerToken, 0.1*dec.x1, "x1 of the new configuration")
	assert.InDelta(t, dec.at(80000, 0.032), termD(d, 80000, 0.032), 0.010)
}

// k is the class's, not the deployment's: a deployment whose load moved reads
// it, under the prior's 7.4, and the next one, whose load has not moved,
// prices with the same k after its own x0 and x1 start over.
func TestDecodeStepLaw_KIsSharedAcrossWindows(t *testing.T) {
	truth := lawTruth{x0: 0.01, x1: 1.0e-6, k: 5}
	w := prefill.NewDecodeTermWindow()
	w.Under("H100", "--args-a")
	feedLaw(w, 0, 120, truth, []float64{0.020, 0.030, 0.045, 0.060, 0.025}, 0, false)
	first := TermFromEstimate(w.Estimate())
	require.Less(t, first.PerStep, priorK-0.5, "the first deployment moves k from the prior toward its reading")
	require.Greater(t, first.PerStep, truth.k-0.01, "one deployment never reads k for the class alone")
	w.Under("H100", "--args-b")
	feedLaw(w, 120, 20, truth, []float64{0.030, 0.032, 0.034}, 0, false)
	d := TermFromEstimate(w.Estimate())
	assert.InDelta(t, first.PerStep, d.PerStep, 1e-9, "the second deployment prices with the first's k")
	assert.InDelta(t, truth.at(80000, 0.032), termD(d, 80000, 0.032), 0.010, "its own x0 and x1 at the shared k, where it read")
}
