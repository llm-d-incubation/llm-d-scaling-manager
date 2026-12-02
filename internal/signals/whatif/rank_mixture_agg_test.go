package whatif

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// aggScenario is one synthetic aggregated fleet: its true step cost, its
// pods, prompts and outputs, and the engine flags as the planner would read
// them. The shapes span what the model must hold for any LLM: a small dense
// model on short prompts, a large MoE model on long prompts with
// speculative decoding and lockstep, and a fleet whose step budget binds.
type aggScenario struct {
	name     string
	step     StepCost
	v        float64
	pods     int
	xm, lm   float64
	ol, spec float64
	eng      AggEngine
	// load is the top of the fit's rates as a share of the knee.
	load float64
}

func aggScenarios() []aggScenario {
	return []aggScenario{
		{name: "small dense short prompts, flags not read", step: StepCost{B: 0.006, A: 0.004, C: 3e-6, InvKV: 1 / 2e6,
			S0Floor: 0.004, Service: AggServiceHybrid}, v: 60000, pods: 4, xm: 400, lm: 700, ol: 250, spec: -1, load: 0.75},
		{name: "large MoE long prompts, MTP, lockstep, flags read", step: StepCost{B: 0.025, A: 0.03, C: 1.2e-5, InvKV: 1 / 4e6,
			S0Floor: 0.01, Service: AggServiceHybrid}, v: 30000, pods: 8, xm: 6000, lm: 9000, ol: 800, spec: 1.5,
			eng: AggEngine{Read: true, Slots: 256, Chunked: true, Budget: 32768, DataParallel: 8, ExpertParallel: true}, load: 0.75},
		{name: "budget binds, flags read", step: StepCost{B: 0.012, A: 0.006, C: 5e-6, InvKV: 1 / 3e6, Budget: 1024,
			Service: AggServiceChunk}, v: 40000, pods: 4, xm: 3000, lm: 4000, ol: 300, spec: -1,
			eng: AggEngine{Read: true, Slots: 128, Chunked: true, Budget: 1024}, load: 0.7},
	}
}

// trueModel is the scenario's model as the synthetic recording is drawn
// from it: processor sharing per pod (K from the flags where read), the
// step cost, Z's overhead and remainder lines.
func (sc aggScenario) trueModel() RankMixture {
	shares := make([]float64, sc.pods)
	for i := range shares {
		shares[i] = 1 / float64(sc.pods)
	}
	step := sc.step
	step.Output, step.Spec = sc.ol, max(sc.spec, 0)
	step.Class.Speculative = sc.spec >= 0
	m := RankMixture{V: sc.v, Shares: shares, Slots: sc.eng.Slots, Step: &step,
		Parts: &ZParts{Overhead: ZPart{A: 0.02, B: 1e-6, Identified: true}, Remainder: ZPart{A: 0.05, B: 4e-6, Identified: true, AtMean: true}}}
	m.A0 = m.Parts.Overhead.A + m.Parts.Remainder.A
	m.Beta = m.Parts.Overhead.B + m.Parts.Remainder.B
	return m
}

// knee is the fleet rate past which the true model refuses, by bisection.
func (sc aggScenario) knee(t *testing.T, xm, lm float64) float64 {
	t.Helper()
	m := sc.trueModel()
	st := MixtureStep{Ranks: []MixtureRank{{Rate: 1, Computed: xm, Prompt: lm}},
		RankDecodes: []RankDecode{{Output: sc.ol, SpecPerStep: sc.spec, ITL: 1}}, PromptMean: lm}
	m = m.AtStep(st)
	lo, hi := 0.01, 1e6
	for range 40 {
		mid := math.Sqrt(lo * hi)
		if _, u := m.Draws(mid, expHist(xm), expHist(lm), 200); u == nil {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// steps draws n stationary steps of the scenario from its true model at
// rates up to load of the knee, the prompts and outputs moving step to step:
// each pod's ITL is its step time, its KV fill Little's, its prefill time
// the PS sojourn and its queue time the rest of the model's queue and
// prefill mean; the router's mean and p90 are the model's.
func (sc aggScenario) steps(t *testing.T, n int) []MixtureStep {
	t.Helper()
	m := sc.trueModel()
	t0 := time.Unix(2_000_000, 0)
	out := make([]MixtureStep, 0, n)
	for i := range n {
		xm := sc.xm * (0.8 + 0.4*float64(i%7)/6)
		lm := sc.lm * (0.8 + 0.4*float64(i%5)/4)
		knee := sc.knee(t, xm, lm)
		rate := knee * sc.load * (0.25 + 0.75*float64(i%11)/10)
		comp, prom := expHist(xm), expHist(lm)
		probe := MixtureStep{Ranks: []MixtureRank{{Rate: 1, Computed: xm, Prompt: lm}},
			RankDecodes: []RankDecode{{Output: sc.ol, SpecPerStep: sc.spec, ITL: 1}}, PromptMean: lm}
		mm := m.AtStep(probe)
		d, u := mm.Draws(rate, comp, prom, 6000)
		require.Nil(t, u, "%s step %d at %.3g of a knee %.3g", sc.name, i, rate, knee)
		mean, q := d.Stats(mm.A0, mm.Beta, 0.9)
		ld, why := mm.Step.loadOf(comp, prom)
		require.Empty(t, why)
		lam := rate / float64(sc.pods)
		tStep, td, why := mm.Step.solve(lam, ld)
		require.Empty(t, why)
		k := lam * tStep * ld.md * ld.kvq * mm.Step.InvKV
		var es float64
		hc := newCumHistMust(t, comp)
		for j := range 1000 {
			es += mm.Step.service(hc.ppf((float64(j)+0.5)/1000), td, mm.V) / 1000
		}
		pf := es / (1 - lam*es)
		qp := d.QueuePrefillMean()
		ov := 0.02 + 1e-6*lm
		ranks, decodes := make([]MixtureRank, sc.pods), make([]RankDecode, sc.pods)
		for j := range ranks {
			// The pods' ITL reads its step with a little noise, as a
			// minute's mean does.
			noise := 1 + 0.01*math.Sin(float64(7*i+j))
			ranks[j] = MixtureRank{Rate: lam, PrefillTime: pf, QueueTime: max(qp-pf, 0), TTFT: qp + ov, Computed: xm, Prompt: lm}
			decodes[j] = RankDecode{ITL: tStep * noise, KVFill: k, GenRate: lam * sc.ol, SpecPerStep: sc.spec, Output: sc.ol}
		}
		out = append(out, MixtureStep{At: t0.Add(time.Duration(i) * 5 * time.Minute), Rate: rate, Ranks: ranks, RankDecodes: decodes, Computed: comp,
			Prompt: prom, Queue: map[float64]float64{kvEdgeLo: 1, kvEdgeHi: 1, math.Inf(1): 1}, PrefillTTFT: qp + ov,
			PromptMean: lm, RouterMean: mean, RouterP90: q[0], Aggregated: true, Arrival: rate, ArrivalKnown: true})
	}
	return out
}

func newCumHistMust(t *testing.T, b map[float64]float64) cumHist {
	t.Helper()
	h, ok := newCumHist(b)
	require.True(t, ok)
	return h
}

// The classes are read from the recording and the flags, each on its own:
// no flags read leaves K to the fit and the budget to the fit; the flags'
// K, chunked prefill, budget and lockstep are read from them; speculative
// decoding is read from the spec-decode metrics and the KV term from the
// fill; a fleet without them detects neither.
func TestDetectAggClass(t *testing.T) {
	rank := func(kv, spec float64) MixtureStep {
		return MixtureStep{Ranks: []MixtureRank{{Rate: 1}}, RankDecodes: []RankDecode{{ITL: 0.02, KVFill: kv, SpecPerStep: spec}}, Computed: expHist(500)}
	}
	none := DetectAggClass([]MixtureStep{rank(-1, -1), rank(-1, -1)}, AggEngine{})
	assert.False(t, none.EngineRead)
	assert.Equal(t, "selected on the fit window", none.SlotsFrom)
	assert.Empty(t, none.BudgetFrom, "a budget not stated is the fit's")
	assert.False(t, none.Speculative, "negative: no spec-decode metrics, no speculative class")
	assert.False(t, none.KVRead, "negative: no fill read")
	assert.False(t, none.Lockstep, "negative: no flags, no lockstep")

	spec := DetectAggClass([]MixtureStep{rank(0.3, 1.2), rank(0.4, 1.4)}, AggEngine{})
	assert.True(t, spec.Speculative)
	assert.InDelta(t, 1.3, spec.SpecPerStep, 1e-9)
	assert.True(t, spec.KVRead)

	flags := DetectAggClass([]MixtureStep{rank(0.3, -1)}, AggEngine{Read: true, Slots: 64, Chunked: true, Budget: 256, DataParallel: 4,
		ExpertParallel: true})
	assert.Equal(t, 64, flags.Slots)
	assert.Equal(t, "max-num-seqs", flags.SlotsFrom)
	assert.Equal(t, 256.0, flags.Budget)
	assert.Equal(t, "max-num-batched-tokens", flags.BudgetFrom)
	assert.Greater(t, flags.BindsShare, 0.5, "most prompts of mean 500 are over a 256-token budget")
	assert.True(t, flags.Lockstep)

	dense := DetectAggClass([]MixtureStep{rank(0.3, -1)}, AggEngine{Read: true, Slots: 64, Chunked: true, Budget: 256, DataParallel: 4})
	assert.False(t, dense.Lockstep, "negative: data parallel without expert parallelism steps on its own")
	noChunk := DetectAggClass([]MixtureStep{rank(0.3, -1)}, AggEngine{Read: true, Slots: 1, Budget: 256})
	assert.Zero(t, noChunk.Budget, "negative: without chunked prefill no budget splits a prompt")
}

// An aggregated cycle is read only where the model has no prefill role:
// its both-role rows become ranks with their decode side, and a P/D
// fleet's cycle does not read a both-role row.
func TestMixtureCycleOf_Aggregated(t *testing.T) {
	row := domain.ReplicaMetrics{PodName: "a", VariantName: "agg", RequestRate: 2, RequestRateKnown: true, AvgPrefillTime: 0.2,
		AvgPrefillTimeKnown: true, AvgQueueTime: 0.01, AvgQueueTimeKnown: true, AvgTTFT: 0.3, AvgTTFTKnown: true, AvgInputTokens: 900,
		PrefillComputedTokenRate: 1200, PrefillComputedTokenRateKnown: true, AvgITL: 0.025, AvgITLKnown: true, KvUsageMean: 0.4,
		KvUsageMeanKnown: true, SpecAcceptedPerStep: 1.1, SpecAcceptedPerStepKnown: true, GenerationTokenRate: 500,
		GenerationTokenRateKnown: true, AvgOutputTokens: 250, EngineRanks: 1, Ready: true}
	in := domain.AnalyzerInput{ReplicaMetrics: []domain.ReplicaMetrics{row},
		VariantStates: []domain.VariantReplicaState{{VariantName: "agg", Role: "both"}}}
	c := MixtureCycleOf(in, time.Unix(0, 0), "", "agg")
	require.True(t, c.Aggregated)
	require.Len(t, c.Ranks, 1)
	r := c.Ranks[0]
	require.Len(t, c.RankDecodes, 1)
	d := c.RankDecodes[0]
	assert.Equal(t, 0.025, d.ITL)
	assert.Equal(t, 0.4, d.KVFill)
	assert.Equal(t, 1.1, d.SpecPerStep)
	assert.Equal(t, 500.0, d.GenRate)
	assert.Equal(t, 250.0, d.Output)
	assert.InDelta(t, 600.0, r.Computed, 1e-9)
	assert.Equal(t, 0.3, c.PrefillTTFT, "the aggregated pods' TTFT is the engine TTFT")

	pd := in
	pd.ReplicaMetrics = append([]domain.ReplicaMetrics{{PodName: "p", VariantName: "pre", RequestRate: 1, RequestRateKnown: true,
		EngineRanks: 1, Ready: true}}, row)
	pd.VariantStates = append([]domain.VariantReplicaState{{VariantName: "pre", Role: "prefill"}}, in.VariantStates...)
	c = MixtureCycleOf(pd, time.Unix(0, 0), "", "")
	assert.False(t, c.Aggregated)
	assert.Nil(t, c.RankDecodes, "negative: a P/D fleet's cycle reads no both-role row")
}

// The step cost is recovered from the pods' own ITL, KV fill and prefill
// tokens a step on every shape; a budget the flags state is the one priced,
// and none stated is the prior, never binding.
func TestFitStepCost_RecoversEveryShape(t *testing.T) {
	for _, sc := range aggScenarios() {
		t.Run(sc.name, func(t *testing.T) {
			steps := sc.steps(t, 33)
			class := DetectAggClass(steps, sc.eng)
			s0, v, _, err := FitPSInversion(steps)
			require.NoError(t, err)
			got, err := FitStepCost(steps, class, s0, v)
			require.NoError(t, err)
			assert.InEpsilon(t, sc.step.B, got.B, 0.1, "B")
			assert.InEpsilon(t, sc.step.A, got.A, 0.25, "A")
			assert.InEpsilon(t, sc.step.C, got.C, 0.15, "C")
			assert.InEpsilon(t, sc.step.InvKV, got.InvKV, 0.05, "InvKV, Little's on the fill")
			assert.True(t, got.AIdentified)
			assert.True(t, got.CIdentified)
			if sc.eng.Read && sc.eng.Budget > 0 {
				assert.Equal(t, float64(sc.eng.Budget), got.Budget, "the flags' budget")
			} else {
				// The service does not identify a budget: a grid fit on it
				// picked 256 tokens on this fleet, which has none.
				assert.Zero(t, got.Budget, "no budget stated: the prior, never binding")
				assert.Equal(t, AggBudgetPrior, got.Class.BudgetFrom)
			}
			assert.Equal(t, sc.spec >= 0, got.Class.Speculative)
		})
	}
}

// Past the knee an aggregated rate is refused as saturated, read at the
// router's arrivals. Read at what the pods completed, which stops at about
// their capacity, the same step is priced (the earlier attempt's reading:
// load from the first-token rate): the negative control.
func TestRankMixtureAgg_RefusesPastTheKnee(t *testing.T) {
	for _, sc := range aggScenarios() {
		t.Run(sc.name, func(t *testing.T) {
			m := sc.trueModel()
			knee := sc.knee(t, sc.xm, sc.lm)
			arrival := 1.3 * knee
			completed := 0.97 * knee
			st := MixtureStep{Rate: completed, Arrival: arrival, ArrivalKnown: true, Computed: expHist(sc.xm), Prompt: expHist(sc.lm),
				PromptMean: sc.lm, Aggregated: true,
				Ranks:       []MixtureRank{{Rate: completed, Computed: sc.xm, Prompt: sc.lm}},
				RankDecodes: []RankDecode{{Output: sc.ol, SpecPerStep: sc.spec, ITL: 0.05}}}
			mm := m.AtStep(st)
			rate, known := st.PriceRate()
			require.True(t, known)
			_, u := mm.Draws(rate, st.Computed, st.Prompt, DefaultMixtureDraws)
			require.NotNil(t, u, "past the knee at the arrivals")
			assert.Equal(t, Saturated, u.Reason)
			assert.Contains(t, u.Detail, "aggregated knee")

			_, u = mm.Draws(st.Rate, st.Computed, st.Prompt, DefaultMixtureDraws)
			assert.Nil(t, u, "negative control: read at the completions the same step is priced, not refused")
		})
	}
}

// Fitted on a synthetic recording of every shape, the model recovers what
// drew it: K selected or read, its own fit window priced (mean and p90
// within v2nl-line's bounds, so it does not abstain), and the queue and
// prefill time of held-out steps within 0.8-1.25; past the knee it
// refuses. The steps are drawn from the model the fit assumes, so this
// shows the fit is self-consistent, not that it reads a real recording.
func TestFitRankMixtureAgg_RecoversASyntheticFleet(t *testing.T) {
	for _, sc := range aggScenarios() {
		t.Run(sc.name, func(t *testing.T) {
			all := sc.steps(t, 33)
			fit, test := all[:22], all[22:]
			o := RankMixtureSwitches{Agg: true, Engine: sc.eng, MinFitWindow: time.Hour}.Options(sc.eng.Slots)
			m, diag, err := FitRankMixtureAgg(fit, o)
			require.NoError(t, err)
			require.NotNil(t, m.Step)
			if sc.eng.Read {
				assert.Equal(t, sc.eng.Slots, m.Slots, "K from the flags")
			}
			assert.InDelta(t, 1, diag.FitMean, 0.2, "the fit window's own mean")
			assert.InDelta(t, 1, diag.FitP90, 0.25, "the fit window's own p90")
			ratios := make([]float64, 0, len(test))
			for _, st := range test {
				meas, ok := MeasuredQueuePrefill(st)
				require.True(t, ok)
				rate, _ := st.PriceRate()
				d, u := m.AtStep(st).Draws(rate, st.Computed, st.Prompt, DefaultMixtureDraws)
				require.Nil(t, u)
				ratios = append(ratios, d.QueuePrefillMean()/meas)
			}
			med := medianOf(ratios)
			assert.True(t, med >= 0.8 && med <= 1.25, "held-out queue + prefill median ratio %.3g", med)

			knee := sc.knee(t, sc.xm, sc.lm)
			st := test[0]
			st.Arrival = 1.5 * knee
			rate, _ := st.PriceRate()
			_, u := m.AtStep(st).Draws(rate, expHist(sc.xm), expHist(sc.lm), DefaultMixtureDraws)
			assert.NotNil(t, u, "the fitted model refuses past the true knee")
		})
	}
}

// ArrivalIn is the router's mean arrival rate over (from, to], known only
// where every cycle in it read the rate and one read a positive rate; a
// step that is not known prices at its completions (PriceRate).
func TestArrivalIn(t *testing.T) {
	t0 := time.Unix(1000, 0)
	at := func(i int, rate float64, known bool) FitCycle {
		return FitCycle{At: t0.Add(time.Duration(i) * time.Minute), Rate: rate, RateKnown: known}
	}
	from, to := t0, t0.Add(3*time.Minute)
	rate, known := ArrivalIn([]FitCycle{at(0, 99, true), at(1, 2, true), at(2, 4, true), at(3, 6, true), at(4, 99, true)}, from, to)
	assert.True(t, known)
	assert.InDelta(t, 4, rate, 1e-12, "the mean over (from, to]: the cycles at from and past to are left out")
	_, known = ArrivalIn([]FitCycle{at(1, 2, true), at(2, 4, false), at(3, 6, true)}, from, to)
	assert.False(t, known, "one cycle with no router rate")
	_, known = ArrivalIn([]FitCycle{at(1, 2, true), at(2, math.NaN(), true)}, from, to)
	assert.False(t, known, "a rate that is not finite")
	_, known = ArrivalIn([]FitCycle{at(1, 0, true), at(2, 0, true)}, from, to)
	assert.False(t, known, "no positive rate")
	_, known = ArrivalIn([]FitCycle{at(5, 2, true)}, from, to)
	assert.False(t, known, "no cycle in the window")

	st := MixtureStep{Rate: 3, Arrival: 5, ArrivalKnown: true}
	r, ok := st.PriceRate()
	assert.True(t, ok)
	assert.Equal(t, 5.0, r)
	st.ArrivalKnown = false
	r, ok = st.PriceRate()
	assert.False(t, ok)
	assert.Equal(t, 3.0, r, "the completions")
}

// The non-negative least squares holds every coefficient at 0 or above
// and is the free fit where that is feasible.
func TestNNLS(t *testing.T) {
	x0 := []float64{1, 1, 1, 1}
	x1 := []float64{0, 1, 2, 3}
	w := []float64{1, 1, 1, 1}
	c, ok := nnls([][]float64{x0, x1}, []float64{1, 3, 5, 7}, w)
	require.True(t, ok)
	assert.InDelta(t, 1, c[0], 1e-9)
	assert.InDelta(t, 2, c[1], 1e-9)
	c, ok = nnls([][]float64{x0, x1}, []float64{7, 5, 3, 1}, w)
	require.True(t, ok)
	assert.Zero(t, c[1], "a falling line is held flat")
	assert.InDelta(t, 4, c[0], 1e-9)
}
