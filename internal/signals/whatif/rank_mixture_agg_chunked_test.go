package whatif

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// chunkModel is a one-pod aggregated model of the chunked form: step
// t = b + a k + c x, the budget and max-num-seqs given.
func chunkModel(b, a, c, invKV, budget float64, slots int, output float64) RankMixture {
	sc := &StepCost{B: b, A: a, C: c, InvKV: invKV, Service: AggServiceChunkStep, Output: output,
		Chunked: AggChunked{Budget: budget, BudgetFrom: "max-num-batched-tokens"}}
	return RankMixture{V: 1e9, Shares: []float64{1}, Slots: slots, Step: sc, Spread: 1,
		Parts: &ZParts{Overhead: ZPart{A: 0.01, Identified: true}, Remainder: ZPart{A: 0.02, Identified: true, AtMean: true}}}
}

// fixedPrompt is a histogram of prompts all in (2999, 3000].
func fixedPrompt() map[float64]float64 {
	return map[float64]float64{2999: 0, 3000: 1, math.Inf(1): 1}
}

// A prompt of U uncached tokens takes ceil(U / (b - n_d)) steps of the
// step time, behind the step in progress (half a step on average) and the
// first-come wait of M/G/1: priced on one pod against the closed form.
func TestAggChunked_PricesTheChunkedStep(t *testing.T) {
	// t = 10 ms; at 2 r/s and 100 decode steps a request, n_d = 2, so a
	// budget of 1002 leaves 1000 tokens a step and a 3000-token prompt
	// takes 3 steps.
	m := chunkModel(0.01, 0, 0, 0, 1002, 0, 100)
	const lam = 2.0
	d, u := m.Draws(lam, fixedPrompt(), fixedPrompt(), 64000)
	require.Nil(t, u)
	step, c := 0.01, 3.0
	rho := lam * step * c
	wait := lam * step * step * c * c / (2 * (1 - rho))
	want := step/2 + c*step + wait
	assert.InEpsilon(t, want, d.QueuePrefillMean(), 0.01, "residual + chunks + M/G/1 wait")
	assert.InDelta(t, rho, d.Checks.Rho[0], 1e-9)

	// Negative control: one token less of budget leaves 999 a step, and the
	// prompt takes a fourth step.
	m2 := chunkModel(0.01, 0, 0, 0, 1001, 0, 100)
	d2, u := m2.Draws(lam, fixedPrompt(), fixedPrompt(), 64000)
	require.Nil(t, u)
	assert.Greater(t, d2.QueuePrefillMean(), want+0.5*step, "the running decodes take their tokens off the budget")
}

// The knee is the least of the aggregated step, the batch cap and the step
// budget left, each the rate at which a pod first passes it; a rate just
// under it is priced and one just over it refused as saturated, naming the
// aggregated knee.
func TestAggChunked_KneeIsTheLeastOfItsLimits(t *testing.T) {
	cases := []struct {
		name string
		m    RankMixture
		by   Bound
	}{
		{"the step budget binds", chunkModel(0.02, 0, 1e-7, 0, 2048, 0, 200), BoundStepBudget},
		{"max-num-seqs binds", chunkModel(0.02, 0, 1e-7, 0, 1e6, 8, 200), BoundBatchCap},
		// The step equation's own root is never the first: t grows without
		// bound toward it, so rho = lam t E[c] reaches 1 before it does.
		{"the KV fills", chunkModel(0.02, 0.01, 1e-8, 1/2e5, 1e6, 0, 200), BoundAggregatedStep},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			comp, prom := expHist(1500), expHist(3000)
			k := tc.m.AggChunkedKnee(comp, prom)
			require.True(t, k.OK)
			assert.Equal(t, tc.by, k.By, "bound by")
			assert.Positive(t, k.Value)
			_, u := tc.m.Draws(0.98*k.Value, comp, prom, 4000)
			assert.Nil(t, u, "priced under the knee")
			_, u = tc.m.Draws(1.02*k.Value, comp, prom, 4000)
			require.NotNil(t, u, "refused past the knee")
			assert.Equal(t, Saturated, u.Reason)
			assert.Contains(t, u.Detail, "aggregated knee")
		})
	}
}

// A share s of non-streamed requests gets its first byte at the end of its
// generation: m_d steps of t added to s of the draws, so the mean moves by
// s m_d t.
func TestAggChunked_NonStreamedAddsItsGeneration(t *testing.T) {
	m := chunkModel(0.01, 0, 0, 0, 1002, 0, 100)
	d0, u := m.Draws(2, fixedPrompt(), fixedPrompt(), 64000)
	require.Nil(t, u)
	m.Step.Chunked.NonStreamed = 0.25
	d1, u := m.Draws(2, fixedPrompt(), fixedPrompt(), 64000)
	require.Nil(t, u)
	m0, _ := d0.Stats(m.A0, m.Beta)
	m1, _ := d1.Stats(m.A0, m.Beta)
	assert.InEpsilon(t, 0.25*100*0.01, m1-m0, 0.03)
}

// A percentile is read off the router histogram's bounds, linear inside
// the bucket it falls in, as histogram_quantile reads the measured one;
// with no bounds it is the continuous one.
func TestAggChunked_PercentilesReadOffTheBounds(t *testing.T) {
	m := chunkModel(0.01, 0, 0, 0, 1002, 0, 100)
	d, u := m.Draws(2, expHist(3000), expHist(3000), 16000)
	require.Nil(t, u)
	cont := m.AggChunkedStats(d, 0.9)
	assert.Equal(t, cont.Continuous, cont.Quantiles, "no bounds: the continuous figure")
	m.Step.Chunked.ReadBounds = []float64{0.05, 0.1, 0.2, 0.5, 1}
	got := m.AggChunkedStats(d, 0.9)
	assert.Equal(t, cont.Continuous, got.Continuous)
	var lo, hi float64
	for _, b := range m.Step.Chunked.ReadBounds {
		if b < got.Continuous[0] {
			lo = b
		} else {
			hi = b
			break
		}
	}
	require.Positive(t, hi)
	assert.GreaterOrEqual(t, got.Quantiles[0], lo)
	assert.LessOrEqual(t, got.Quantiles[0], hi)
	assert.NotEqual(t, got.Continuous[0], got.Quantiles[0], "read inside the bucket, linear")
	assert.Equal(t, cont.Mean, got.Mean, "the mean is not read off any bound")
}

// The chunked form's fit window has its minimum in data terms: 30 steps of
// two and a half hours, whose prefill tokens a step spread, fit with no
// "fit window under" refusal, where v2agg's own (the parent) refuses them
// for the 12 h it needs. Fewer steps, or a load that did not move, say so
// in those terms.
func TestFitAggChunked_TheWindowsMinimumIsInDataTerms(t *testing.T) {
	sc := aggScenarios()[2] // the budget binds, flags read
	steps := sc.steps(t, 30)
	o := RankMixtureSwitches{Agg: true, Engine: sc.eng}.Options(sc.eng.Slots)
	_, parent, err := FitRankMixtureAgg(steps, o)
	require.NoError(t, err)
	assert.True(t, parent.SpreadDefaulted, "negative control: v2agg's 12 h minimum refuses the window")

	o.AggChunked = true
	m, diag, err := FitRankMixtureAgg(steps, o)
	require.NoError(t, err)
	require.NotNil(t, m.Step)
	assert.Equal(t, AggServiceChunkStep, m.Step.Service)
	assert.False(t, diag.SpreadDefaulted)
	assert.Empty(t, m.Step.Chunked.Short)
	assert.Equal(t, 30, m.Step.Chunked.Steps)
	assert.GreaterOrEqual(t, m.Step.Chunked.Spread, MinAggPrefillSpread)

	m, _, err = FitRankMixtureAgg(steps[:20], o)
	require.NoError(t, err)
	assert.Contains(t, m.Step.Chunked.Short, "holds 20 steps")

	flat := make([]MixtureStep, 30)
	for i := range flat {
		flat[i] = steps[0]
		flat[i].At = steps[0].At.Add(time.Duration(i) * 5 * time.Minute)
	}
	m, _, err = FitRankMixtureAgg(flat, o)
	if err == nil {
		assert.Contains(t, m.Step.Chunked.Short, "did not move")
	}
}

// With no step budget read (no engine flags), the chunked TTFT is
// unsupported, said in words, not priced on a guessed budget.
func TestFitAggChunked_NoBudgetIsUnsupported(t *testing.T) {
	sc := aggScenarios()[0] // flags not read
	o := RankMixtureSwitches{Agg: true, AggChunked: true, Engine: sc.eng}.Options(0)
	_, _, err := FitRankMixtureAgg(sc.steps(t, 30), o)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported")
}

// The flags' budget wins over the engine's default, the default stands
// where the flags state none, and the drafts verified are the flags'
// num_speculative_tokens, else those accepted.
func TestAggChunkedOf(t *testing.T) {
	c, why := aggChunkedOf(AggClass{Budget: 4096, BudgetFrom: "max-num-batched-tokens"}, AggEngine{Read: true, DefaultBudget: 8192})
	require.Empty(t, why)
	assert.Equal(t, 4096.0, c.Budget)
	c, why = aggChunkedOf(AggClass{Speculative: true, SpecPerStep: 1.7}, AggEngine{Read: true, DefaultBudget: 8192})
	require.Empty(t, why)
	assert.Equal(t, 8192.0, c.Budget)
	assert.Equal(t, AggBudgetDefault, c.BudgetFrom)
	assert.Equal(t, 1.7, c.DraftTokens)
	c, _ = aggChunkedOf(AggClass{Speculative: true, SpecPerStep: 1.7}, AggEngine{Read: true, DefaultBudget: 8192, DraftTokens: 3})
	assert.Equal(t, 3.0, c.DraftTokens)
	_, why = aggChunkedOf(AggClass{}, AggEngine{})
	assert.Contains(t, why, "unsupported")
}
