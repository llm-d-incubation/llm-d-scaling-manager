package whatifapi

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// aggTrue is the aggregated fleet the backtest's synthetic recording is
// drawn from: four pods of a small dense model, its step t = B + A k + c x
// and its Z. A test that recovers it from cycles drawn from it shows the fit
// is self-consistent, not that it reads a real recording.
func aggTrue() whatif.RankMixture {
	step := whatif.StepCost{B: 0.006, A: 0.004, C: 3e-6, InvKV: 1 / 2e6, S0Floor: 0.004, Service: whatif.AggServiceHybrid, Output: 250}
	m := whatif.RankMixture{V: 60000, Shares: []float64{0.25, 0.25, 0.25, 0.25}, Step: &step,
		Parts: &whatif.ZParts{Overhead: whatif.ZPart{A: 0.02, B: 1e-6, Identified: true},
			Remainder: whatif.ZPart{A: 0.05, B: 4e-6, Identified: true, AtMean: true}}}
	m.A0, m.Beta = 0.07, 5e-6
	return m
}

// aggExp is a cumulative histogram of an exponential of mean x at rate r,
// on fixed bucket edges as an engine's are, so that cycles of other means
// pool into one histogram.
func aggExp(x, r float64) map[float64]float64 {
	h := map[float64]float64{}
	for b := 1.0; b < 1e6; b *= 1.08 {
		h[b] = r * (1 - math.Exp(-b/x))
	}
	h[math.Inf(1)] = r
	return h
}

// aggCycles is n cycles of the true fleet, 20 a step at one rate and one
// shape; over[i] at a step multiplies its router arrivals past what the
// pods complete (the pods' rate stays the step's own). It returns the
// series, the router's latency and the mixture cycles.
func aggCycles(t *testing.T, n int, t0 time.Time, rateOf func(step int) (arrival, completed float64)) ([]SeriesSample, []LatencySample,
	[]whatif.MixtureCycle) {
	t.Helper()
	m := aggTrue()
	s, l, c := make([]SeriesSample, n), make([]LatencySample, n), make([]whatif.MixtureCycle, n)
	var mean, p90 float64
	var ranks []whatif.MixtureRankReading
	var decodes []whatif.RankDecode
	var comp, prom map[float64]float64
	var pre float64
	for i := range n {
		k := i / 20
		arrival, rate := rateOf(k)
		xm := 400 * (0.8 + 0.4*float64(k%7)/6)
		lm := 700 * (0.8 + 0.4*float64(k%5)/4)
		if i%20 == 0 {
			comp, prom = aggExp(xm, rate), aggExp(lm, rate)
			st := whatif.MixtureStep{Ranks: []whatif.MixtureRank{{Rate: rate, Computed: xm, Prompt: lm}},
				RankDecodes: []whatif.RankDecode{{Output: 250, SpecPerStep: -1, ITL: 1}}, PromptMean: lm}
			mm := m.AtStep(st)
			d, u := mm.Draws(rate, comp, prom, 4000)
			require.Nil(t, u, "cycle %d at %.3g r/s", i, rate)
			var q []float64
			mean, q = d.Stats(mm.A0, mm.Beta, 0.9)
			p90 = q[0]
			qp := d.QueuePrefillMean()
			lam := rate / 4
			tStep := mm.Step.B / (1 - mm.Step.A*lam*250*(lm+125)*mm.Step.InvKV - mm.Step.C*lam*xm)
			kv := lam * tStep * 250 * (lm + 125) * mm.Step.InvKV
			td := mm.Step.B + mm.Step.A*kv
			es := mm.Step.S0Floor + td + xm/mm.V
			pf := es / (1 - lam*es)
			ranks, decodes = ranks[:0], decodes[:0]
			pre = 0
			for j := range 4 {
				r := whatif.MixtureRank{Rate: lam, PrefillTime: pf, QueueTime: math.Max(qp-pf, 0), TTFT: qp + 0.02 + 1e-6*lm, Computed: xm,
					Prompt: lm}
				ranks = append(ranks, whatif.MixtureRankReading{Key: "p" + strconv.Itoa(j), MixtureRank: r})
				decodes = append(decodes, whatif.RankDecode{ITL: tStep * (1 + 0.01*math.Sin(float64(7*k+j))), KVFill: kv, GenRate: lam * 250,
					SpecPerStep: -1, Output: 250})
				pre += r.TTFT / 4
			}
		}
		at := t0.Add(time.Duration(i) * btCycle)
		s[i] = SeriesSample{At: at, Rate: arrival, RateKnown: true, EngineRate: rate, Decode: 4, PromptTokens: 700, OutputTokens: 250,
			HasShape: true}
		l[i] = LatencySample{At: at, Router: &domain.RouterLatency{WindowSeconds: 300, TTFTSumRate: mean * rate, TTFTCountRate: rate,
			TTFTBuckets: []domain.LatencyBucket{{UpperBound: p90, Rate: 0.9 * rate}, {UpperBound: 4 * p90, Rate: rate},
				{UpperBound: math.Inf(1), Rate: rate}}}}
		c[i] = whatif.MixtureCycle{At: at, Ranks: append([]whatif.MixtureRankReading(nil), ranks...), Computed: comp, Prompt: prom,
			Queue: map[float64]float64{0.3: rate, 1: rate, math.Inf(1): rate}, PrefillTTFT: pre, Aggregated: true,
			RankDecodes: append([]whatif.RankDecode(nil), decodes...)}
	}
	return s, l, c
}

// With ttftModel rank-mixture-agg on an aggregated fleet the backtest
// prices its TTFT at the router's arrivals: the steps under the knee are
// priced, with the engine's queue and prefill time beside the pods'; the
// steps whose arrivals run past the knee, where the pods complete no more,
// are refused as saturated. A refused step is still judged on the TPOT the
// planner prices on an aggregated fleet (#512); only its TTFT is unpriced.
// v2 refuses the aggregated fleet, and without a model the answer carries
// no trace of one.
func TestBacktest_RankMixtureAggRefusesPastTheKnee(t *testing.T) {
	r := &stubResolver{noPrefillRole: true}
	// The true fleet's knee at the mean shape (by bisection, as whatif's
	// tests find it: about 293 r/s), lower at the heaviest shape.
	knee := 280.0
	under := func(k int) (float64, float64) {
		x := knee * 0.6 * (0.25 + 0.75*float64(k%11)/10)
		return x, x
	}
	fs, fl, fc := aggCycles(t, 720, btT0.Add(-24*time.Hour), under)
	fit := btEntry(t, r, "fit", fs, fl, btConfig("H100"))
	fit.mixture, fit.doc.Source.Cycle = fc, 0
	ts, tl, tc := aggCycles(t, 360, btT0, func(k int) (float64, float64) {
		if k >= 12 {
			// Past the knee: the router's arrivals 1.4 x the knee, the pods
			// completing no more than they can at the heaviest shape.
			return 1.4 * knee, 0.6 * knee
		}
		return under(k)
	})
	test := btEntry(t, r, "test", ts, tl, btConfig("H100"))
	test.mixture = tc

	req := BacktestRequest{TTFTModel: string(whatif.QueueRankMixtureAgg), RankMixtureMinFitWindow: "2h", RankMixtureAggChunked: new(false)}
	out := btRun(t, fit, test, req)
	require.NotNil(t, out.RankMixture)
	require.Empty(t, out.RankMixture.Abstained)
	assert.Equal(t, string(whatif.QueueRankMixtureAgg), out.RankMixture.Model)
	require.NotNil(t, out.RankMixture.Aggregated)
	assert.Contains(t, strings.Join(out.RankMixture.Aggregated.Classes, "; "), "engine flags not read")
	saturated, priced := 0, 0
	for _, st := range out.Steps {
		if st.RankMixture == nil {
			continue
		}
		switch {
		case st.RankMixture.Saturated:
			// Refused: the TTFT carries no figure, the planner having no
			// aggregated TTFT of its own.
			saturated++
			assert.Contains(t, st.RankMixture.Refused, "aggregated knee")
			for _, p := range st.TTFT {
				assert.Nil(t, p.Predicted.Value, "a saturated step's TTFT %s at %v", p.Statistic, st.Start)
			}
		case st.Excluded != "":
		case st.RankMixture.Refused == "":
			priced++
			ratio := st.RankMixture.QueuePrefill / st.RankMixture.MeasuredQueuePrefill
			assert.InDelta(t, 1, ratio, 0.25, "engine queue + prefill at %v", st.Start)
		}
	}
	assert.Positive(t, saturated, "the steps past the knee")
	assert.Positive(t, priced, "the steps under it")

	v2 := btRun(t, fit, test, BacktestRequest{TTFTModel: string(whatif.QueueRankMixture), RankMixtureMinFitWindow: "2h"})
	require.NotNil(t, v2.RankMixture)
	assert.Contains(t, v2.RankMixture.Abstained, "aggregated fleet", "v2 prices a prefill pool only")

	none := btRun(t, fit, test, BacktestRequest{})
	assert.Nil(t, none.RankMixture, "the default carries no trace of the model")
}

// A step whose cycles read no router arrival rate is priced at the pods'
// completions (whatif.MixtureStep.PriceRate) and flagged
// AggregatedAtCompletions: past the knee at the router's arrivals, it is
// still priced, since the arrivals were not read. Steps that read the rate
// carry no such flag.
func TestBacktest_RankMixtureAggPricesAtCompletionsWithNoArrival(t *testing.T) {
	r := &stubResolver{noPrefillRole: true}
	knee := 280.0
	under := func(k int) (float64, float64) {
		x := knee * 0.6 * (0.25 + 0.75*float64(k%11)/10)
		return x, x
	}
	fs, fl, fc := aggCycles(t, 720, btT0.Add(-24*time.Hour), under)
	fit := btEntry(t, r, "fit", fs, fl, btConfig("H100"))
	fit.mixture, fit.doc.Source.Cycle = fc, 0
	const blind = 12 * 20
	ts, tl, tc := aggCycles(t, 360, btT0, func(k int) (float64, float64) {
		if k >= blind/20 {
			return 1.4 * knee, 0.6 * knee
		}
		return under(k)
	})
	for i := blind; i < len(ts); i++ {
		// No router rate: the cycle's rate is the pods' completions.
		ts[i].Rate, ts[i].RateKnown = ts[i].EngineRate, false
	}
	test := btEntry(t, r, "test", ts, tl, btConfig("H100"))
	test.mixture = tc

	out := btRun(t, fit, test, BacktestRequest{TTFTModel: string(whatif.QueueRankMixtureAgg), RankMixtureMinFitWindow: "2h", RankMixtureAggChunked: new(false)})
	require.NotNil(t, out.RankMixture)
	require.Empty(t, out.RankMixture.Abstained)
	from := btT0.Add(blind * btCycle)
	flagged := 0
	for _, st := range out.Steps {
		if st.RankMixture == nil || st.Excluded != "" {
			continue
		}
		assert.False(t, st.RankMixture.Saturated, "no step is past the knee at its completions: %v", st.Start)
		at := false
		for _, p := range st.TTFT {
			at = at || slices.Contains(p.Predicted.Flags, string(whatif.AggregatedAtCompletions))
		}
		switch {
		case at:
			flagged++
			assert.False(t, st.Start.Before(from.Add(-5*time.Minute)), "a step that read the rate is not flagged: %v", st.Start)
		case !st.Start.Before(from) && st.RankMixture.Refused == "":
			t.Errorf("a priced step with no arrival rate is not flagged %s: %v", whatif.AggregatedAtCompletions, st.Start)
		}
	}
	assert.Positive(t, flagged, "the steps with no arrival rate")
}

// An aggregated source has no prefill variant. The aggregated model
// backtests it; the default backtests it too (#512), with no trace of the
// model, and a P/D fit is refused against it in main's words.
func TestBacktest_RankMixtureAggTakesASourceWithNoPrefillVariant(t *testing.T) {
	r := &stubResolver{}
	under := func(k int) (float64, float64) { x := 280 * 0.6 * (0.25 + 0.75*float64(k%11)/10); return x, x }
	fs, fl, fc := aggCycles(t, 720, btT0.Add(-24*time.Hour), under)
	fit := btEntry(t, r, "fit", fs, fl, btConfig("H100"))
	fit.mixture, fit.doc.Source.Cycle = fc, 0
	ts, tl, tc := aggCycles(t, 240, btT0, under)
	test := btEntry(t, r, "test", ts, tl, btConfig("H100"))
	test.mixture = tc
	fit.doc.Fleet.Prefill, test.doc.Fleet.Prefill = nil, nil

	out := btRun(t, fit, test, BacktestRequest{TTFTModel: string(whatif.QueueRankMixtureAgg), RankMixtureMinFitWindow: "2h", RankMixtureAggChunked: new(false)})
	require.NotNil(t, out.RankMixture)
	assert.Empty(t, out.RankMixture.Abstained)

	none := btRun(t, fit, test, BacktestRequest{})
	assert.Nil(t, none.RankMixture, "the default carries no trace of the model")

	pd := btEntry(t, r, "pd", fs, fl, btConfig("H100"))
	_, err := backtestQuestionOf(pd, test, BacktestRequest{TTFTModel: string(whatif.QueueRankMixtureAgg)}, time.Time{}, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not the same kind of fleet")
}

// at-replicas with the aggregated model prices an aggregated report's
// load shape (it has no measured one): its row is priced at the recorded
// pods and refused as saturated at a fleet too small for the load.
func TestApplyAggregated_PricesTheLoadShape(t *testing.T) {
	_, _, c := aggCycles(t, 40, btT0, func(int) (float64, float64) { return 100, 100 })
	mm := &mainMixture{rq: &rankMixtureQ{m: aggTrue()}, prefill: 4, pooled: whatif.MixtureStepOf(c, btT0),
		info: TTFTModelInfo{Model: string(whatif.QueueRankMixtureAgg)}}
	report := func(pods int) *ReportResponse {
		return &ReportResponse{Fleet: ReportFleet{Decode: pods}, Shapes: []ReportShape{{Label: ShapeLoad,
			Table: []ReportRow{{Rate: 100, TTFT: []ReportStat{{Statistic: "p90", Figure: refusedFigure(&Refusal{Reason: "NoPrefillReplicas"})}}}}}}}
	}
	at := report(4)
	mm.applyToReport(at, ReportQuery{})
	f := at.Shapes[0].Table[0].TTFT[0].Figure
	require.NotNil(t, f.Value, "priced at the recorded pods: %+v", f.Refused)
	assert.Positive(t, *f.Value)

	small := report(1)
	mm.applyToReport(small, ReportQuery{})
	f = small.Shapes[0].Table[0].TTFT[0].Figure
	require.NotNil(t, f.Refused, "a quarter of the pods takes 4 x the load: past the knee")
	assert.Equal(t, string(whatif.Saturated), f.Refused.Reason)
	assert.Contains(t, f.Refused.Detail, "aggregated knee")
}
