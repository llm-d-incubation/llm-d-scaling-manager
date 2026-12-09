package saturation

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

var stepShareT0 = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

// longKV is a long-context request's KV: a replica runs a few sequences
// at the TPOT target, where the single-sequence step is priced.
const longKV = 100_000.0

// stepShareRows is one decode window of variant whose busy step is
// b (1 - eps pi1(n)) + c n: three readings near one sequence and twelve at
// 20 or more, so the window identifies eps (itl.SequenceReadings.SingleStepShare).
func stepShareRows(variant string, eps float64) []domain.ReplicaMetrics {
	const b, c = 0.010, 0.0002
	rows := make([]domain.ReplicaMetrics, 0, 15)
	for _, n := range []float64{1.0, 1.1, 1.2, 20, 22, 24, 26, 28, 30, 32, 34, 36, 38, 40, 42} {
		t := b*(1-eps*itl.SingleStepFraction(n)) + c*n
		rows = append(rows, domain.ReplicaMetrics{VariantName: variant, AvgITL: t, AvgITLKnown: true,
			GenerationTokenRate: n / t, GenerationTokenRateKnown: true, KvCacheUsage: 0.5})
	}
	return rows
}

// recordWindow feeds rows to a one row a cycle, a second apart from t0.
func recordWindow(a *SaturationAnalyzer, key string, hw whatif.HardwareKey, rows []domain.ReplicaMetrics) {
	for i, rm := range rows {
		a.noteStepShareWindow(key, hw, []domain.ReplicaMetrics{rm}, rm.VariantName, itl.Admission{}, itl.Model{}, false,
			stepShareT0.Add(time.Duration(i)*time.Second))
	}
}

// stepShareAt sets a's clock to t.
func stepShareAt(a *SaturationAnalyzer, t time.Time) *SaturationAnalyzer {
	a.now = func() time.Time { return t }
	return a
}

// The C38 wiring end to end: one run's decode windows go out in its learned
// state, a seed made from it carries them, and a controller on the same
// hardware prices its decode at their pooled eps: the analytic tail's mean
// for a p95 TPOT is the tail's at that eps, not at 0. The run's own
// snapshot carries the windows too, and prices nothing.
func TestStepSharePool_WindowsToSeedToPricedTPOT(t *testing.T) {
	hw := whatif.HardwareKey{Accelerator: "H100", GPUs: 1, Model: "m"}
	producer := stepShareAt(NewSaturationAnalyzer(capacity.NewStore()), stepShareT0.Add(time.Minute))
	recordWindow(producer, "k1", hw, stepShareRows("a", 0.05))
	recordWindow(producer, "k2", hw, stepShareRows("b", 0.07))

	exported := producer.exportLearnedState()
	require.Len(t, exported.PriorWindows, 2, "one window per key")
	for _, w := range exported.PriorWindows {
		assert.True(t, w.StepShareIdentified)
		assert.False(t, w.RunStart.IsZero(), "the window names its run")
	}
	assert.InDelta(t, 0.05, exported.PriorWindows[0].StepShare, 1e-9)
	assert.InDelta(t, 0.07, exported.PriorWindows[1].StepShare, 1e-9)

	raw, err := json.Marshal(exported)
	require.NoError(t, err)
	var doc LearnedState
	require.NoError(t, json.Unmarshal(raw, &doc))

	consumer := func(seed bool) *cycle {
		c := fillGateCycle(t, map[string]bool{SwitchTPOTAnalyticTail: true}, domain.RoleDecode, "", true)
		stepShareAt(c.a, stepShareT0.Add(2*time.Minute))
		c.a.capacityStore.Update("ns", "m", "v", capacity.Record{AcceleratorName: "H100", GpuCount: 1}, stepShareT0)
		d := doc
		d.Seed = seed
		rep := c.a.restoreLearnedState(d)
		assert.Equal(t, 2, rep.PriorWindows)
		c.cfg.SLO.TPOT.Percentile = 95
		return c
	}

	seeded := consumer(true)
	eps := seeded.a.StepShare("ns", "m", "v", domain.RoleDecode)
	assert.InDelta(t, 0.06, eps, 1e-9, "the median of the seed's two windows")
	assert.Zero(t, seeded.a.StepShare("ns", "m", "v", domain.RolePrefill), "a prefill variant is not priced on eps")

	rm := fillGateRow()
	line := seeded.itlModels["v"]
	tail := func(eps float64) float64 {
		return whatif.NewAnalyticTail(whatif.Decode{Line: line, CapacityTokens: float64(rm.TotalKvCapacityTokens),
			SingleStepShare: eps}, 0.95, longKV, 500, whatif.SpecDecode{}).MeanFor(0.032)
	}
	got := seeded.tpotMeanTarget(rm, longKV, 500, nil)
	assert.InDelta(t, tail(eps), got, 1e-15, "the tail prices the pooled eps")
	require.NotEqual(t, tail(0), tail(eps), "premise: eps moves the mean")

	own := consumer(false)
	assert.Zero(t, own.a.StepShare("ns", "m", "v", domain.RoleDecode), "a run's own windows price nothing")
	assert.InDelta(t, tail(0), own.tpotMeanTarget(rm, longKV, 500, nil), 1e-15, "with no seed the tail is C36's")
	assert.Len(t, own.a.exportLearnedState().PriorWindows, 2, "and are written again for a later seed")
}

// The planner-fill decode prices the pooled eps too: on a long-context
// decode, where a replica holds a few sequences at the target, a shorter
// single-sequence step meets the TPOT at a higher fill, so the replica
// carries more KV. With no seed it is the fill at eps 0.
func TestStepSharePool_PlannerFillPricesTheEps(t *testing.T) {
	hw := whatif.HardwareKey{Accelerator: "H100", GPUs: 1, Model: "m"}
	capacityAt := func(seed bool) int64 {
		c := fillGateCycle(t, map[string]bool{SwitchDecodeAtPlannerFill: true}, domain.RoleDecode, "", true)
		stepShareAt(c.a, stepShareT0)
		c.a.capacityStore.Update("ns", "m", "v", capacity.Record{AcceleratorName: hw.Accelerator, GpuCount: hw.GPUs}, stepShareT0)
		if seed {
			ws := []PriorWindowSnapshot{
				{Accelerator: "H100", GPUs: 1, Model: "m", RunStart: stepShareT0.Add(-3 * time.Hour), StepShare: 0.25, StepShareIdentified: true, At: stepShareT0},
				{Accelerator: "H100", GPUs: 1, Model: "m", RunStart: stepShareT0.Add(-2 * time.Hour), StepShare: 0.35, StepShareIdentified: true, At: stepShareT0},
			}
			require.Equal(t, 2, c.a.restoreLearnedState(LearnedState{PriorWindows: ws, Seed: true}).PriorWindows)
			require.InDelta(t, 0.3, c.a.StepShare("ns", "m", "v", domain.RoleDecode), 1e-12, "premise: the pooled eps")
		}
		return c.decodePlannerCapacity(fillGateRowAt(0.6), longKV, 500, deploymentParams())
	}
	none, pooled := capacityAt(false), capacityAt(true)
	require.Positive(t, none, "premise: the fill prices the decode")
	assert.Greater(t, pooled, none, "the pooled eps raises the fill the target allows")
}

// The class prior reads the same pool (C39): its Ratio is the median of
// the seed's windows within the variant's hardware, and the class table's
// with no seed.
func TestStepSharePool_ClassPriorPooled(t *testing.T) {
	a := stepShareAt(NewSaturationAnalyzer(capacity.NewStore()), stepShareT0)
	a.capacityStore.Update("ns", "m", "v", capacity.Record{AcceleratorName: "H100", GpuCount: 1}, stepShareT0)
	ws := []PriorWindowSnapshot{
		{Accelerator: "H100", GPUs: 1, Model: "m", RunStart: stepShareT0.Add(-3 * time.Hour), Ratio: 2, At: stepShareT0},
		{Accelerator: "H100", GPUs: 1, Model: "m", RunStart: stepShareT0.Add(-2 * time.Hour), Ratio: 4, At: stepShareT0},
		{Accelerator: "H200", GPUs: 1, Model: "m", RunStart: stepShareT0.Add(-time.Hour), Ratio: 40, At: stepShareT0},
	}
	p := whatif.DecodePrior{Cell: "dense", Ratio: 10}
	assert.Equal(t, p, a.PooledClassPrior(p, "ns", "m", "v"), "no seed: the class table")
	require.Equal(t, 3, a.restoreLearnedState(LearnedState{PriorWindows: ws, Seed: true}).PriorWindows)
	assert.InDelta(t, 3, a.PooledClassPrior(p, "ns", "m", "v").Ratio, 1e-12, "within the hardware")
}

// The pool is bounded and aged: a seed's window past BucketRetention, or
// one naming no run or hardware, is not installed, and no more than
// maxPriorWindows are kept.
func TestStepSharePool_BoundedAndAged(t *testing.T) {
	a := stepShareAt(NewSaturationAnalyzer(capacity.NewStore()), stepShareT0)
	horizon := a.horizons.BucketRetention
	ok := PriorWindowSnapshot{Accelerator: "H100", GPUs: 1, Model: "m", RunStart: stepShareT0, Ratio: 1, At: stepShareT0}
	old, noRun := ok, ok
	old.At = stepShareT0.Add(-horizon - time.Minute)
	noRun.RunStart = time.Time{}
	assert.Equal(t, 1, a.restorePriorWindows([]PriorWindowSnapshot{ok, old, noRun}, true, stepShareT0, horizon))

	many := make([]PriorWindowSnapshot, maxPriorWindows+5)
	for i := range many {
		many[i] = ok
	}
	a.restorePriorWindows(many, true, stepShareT0, horizon)
	ws, _ := a.SeededWindows()
	assert.Len(t, ws, maxPriorWindows)
}

// A speculating engine's window counts each row's sequences and reads its
// ITL per accepted token once, whichever unit its rows reach the window in:
// vLLM's step time, divided here (SwitchITLPerToken off), or the time per
// accepted token itlRows made of it (on), or SGLang's own per-token reading,
// whose fixture carries a counter all the same. The rows go through itlRows
// and the admission the cycle builds (analyze.go), and the window
// identifies the eps the rows were made at: an MTP decode window read in
// tokens a step is still priced at its own eps.
func TestStepSharePool_SpeculatingRowsAreCountedOnce(t *testing.T) {
	const eps, accepted = 0.05, 1.5
	hw := whatif.HardwareKey{Accelerator: "H100", GPUs: 1, Model: "m"}
	truth := stepShareRows("v", eps)
	withCounter := func(perStep bool) []domain.ReplicaMetrics {
		rows := stepShareRows("v", eps)
		for i := range rows {
			if perStep {
				rows[i].AvgITL *= 1 + accepted
			}
			rows[i].SpecAcceptedPerStep, rows[i].SpecAcceptedPerStepKnown = accepted, true
		}
		return rows
	}
	for _, tc := range []struct {
		name     string
		params   *capacity.EngineParams
		perToken bool
		rows     []domain.ReplicaMetrics
	}{
		{"vLLM MTP, switch off: step time, divided here", specParams(), false, withCounter(true)},
		{"vLLM MTP, switch on: already per accepted token", specParams(), true, withCounter(true)},
		{"SGLang, switch off: per token as read", specParamsSGLang(), false, withCounter(false)},
		{"SGLang, switch on: per token as read", specParamsSGLang(), true, withCounter(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := stepShareAt(NewSaturationAnalyzer(capacity.NewStore()), stepShareT0.Add(time.Minute))
			a.itlPerToken = tc.perToken
			adm := itl.Admission{Drafts: tc.params.SpeculativeTokens(), PerTokenRows: a.itlPerToken || itlStepOf(tc.params).PerToken}
			rows, _ := a.itlRows(tc.rows, "v", tc.params)
			require.Len(t, rows, len(truth))
			for i, rm := range rows {
				r, ok := sequenceReadingOf(rm, adm, stepShareT0)
				require.True(t, ok, "row %d is read", i)
				assert.InDelta(t, truth[i].GenerationTokenRate*truth[i].AvgITL, r.Sequences, 1e-9, "row %d: the sequences it ran", i)
				assert.InDelta(t, truth[i].AvgITL, r.ITLSec, 1e-12, "row %d: its ITL per accepted token", i)
				a.noteStepShareWindow("k", hw, []domain.ReplicaMetrics{rm}, "v", adm, itl.Model{}, false,
					stepShareT0.Add(time.Duration(i)*time.Second))
			}
			ws := a.exportLearnedState().PriorWindows
			require.Len(t, ws, 1, "the window is recorded")
			assert.True(t, ws[0].StepShareIdentified, "the window identifies eps")
			assert.InDelta(t, eps, ws[0].StepShare, 1e-9, "at the eps the rows were made at")
		})
	}
}
