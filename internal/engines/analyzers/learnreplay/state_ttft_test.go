package learnreplay

import (
	"bytes"
	"context"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// goldenState is the state at a golden's cycle, 0 for the last.
func goldenState(t *testing.T, fixture string, cycle int) *State {
	t.Helper()
	gz, err := os.ReadFile(filepath.Join(goldenDir, fixture, RecordingName))
	require.NoError(t, err)
	raw, err := gunzip(gz)
	require.NoError(t, err)
	st, err := StateAt(context.Background(), raw, Options{}, StateQuery{Cycle: cycle})
	require.NoError(t, err)
	return st
}

// A recording made since Q1 reaches the state with a spread, and one made before
// reads as none. No golden has the histogram, so the prompt histogram of one,
// under the field's name, stands in for it.
func TestStateAt_ReadsTheHistogramFromTheRows(t *testing.T) {
	gz, err := os.ReadFile(filepath.Join(goldenDir, ttftSaturatedFixture, RecordingName))
	require.NoError(t, err)
	raw, err := gunzip(gz)
	require.NoError(t, err)
	carrying := bytes.ReplaceAll(raw, []byte("PromptTokensBuckets"), []byte("ComputedTokensBuckets"))
	require.NotEqual(t, raw, carrying, "the golden holds no prompt histogram to stand in")

	st, err := StateAt(context.Background(), carrying, Options{}, StateQuery{Cycle: 0})
	require.NoError(t, err)
	require.Len(t, st.Prefill, 1)
	got := st.Prefill[0].PromptWindow.Spread()
	assert.False(t, got.Assumed)
	assert.True(t, got.Clamped, "this run's prompts pass the histogram's last bound: %+v", got)

	before := goldenState(t, ttftSaturatedFixture, 0)
	assert.True(t, before.Prefill[0].PromptWindow.Spread().Assumed)
}

// A row's histogram reaches the state with its cycle's rates, Serving rows
// only, beside the prompt it is the spread of.
func TestTTFTSamples_CarryTheHistogram(t *testing.T) {
	inf := math.Inf(1)
	row := func(ready bool) domain.ReplicaMetrics {
		return domain.ReplicaMetrics{VariantName: "pre", Ready: ready, RequestRate: 1, RequestRateKnown: true,
			PrefillComputedTokenRate: 2000, PrefillComputedTokenRateKnown: true,
			ComputedTokensBuckets: []domain.LengthBucket{{UpperBound: 5000, Rate: 1}, {UpperBound: inf, Rate: 1}}}
	}
	in := domain.AnalyzerInput{ReplicaMetrics: []domain.ReplicaMetrics{row(true), row(true), row(false)},
		VariantStates: []domain.VariantReplicaState{{VariantName: "pre", Role: domain.RolePrefill}}}
	s := newTTFTSamples(false)
	// What the slo analyzer's window reads from the same rows.
	var same whatif.PromptWindow
	start := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	for i := range whatif.PromptWindowMinCycles {
		assert.True(t, same.Spread().Assumed, "before cycle %d", i)
		at := start.Add(time.Duration(i) * time.Minute)
		s.note(in, i, at)
		same.Note(in.ReplicaMetrics, i, at)
	}
	assert.Equal(t, same.Spread(), s.prompts["pre"].Spread())
	assert.False(t, same.Spread().Assumed)
	assert.Equal(t, whatif.PromptWindowMinCycles, func() int { _, _, _, n := s.prompts["pre"].Prompt(); return n }())
}

// The figures P2's comparison reads from each run's analyzer log, read here
// through the replay's state: V_P from run 2's busy minutes, a from run 4,
// each run refusing the other. The frozen figures are the TTFT page's
// ("What P1 learns on main"); P1's own log line is the same estimate.
func TestStateAt_ReadsP1Through(t *testing.T) {
	st := goldenState(t, ttftSaturatedFixture, 0)
	require.Len(t, st.Prefill, 1)
	ps := st.Prefill[0]
	require.True(t, ps.EstimateRead, "no estimate stamped with the cycle")
	assert.Equal(t, prefill.SourceBusyMinutes, ps.Estimate.VPSource)
	assert.InDelta(t, 134775, ps.Estimate.VP, 1)
	assert.Zero(t, ps.Estimate.A)
	assert.NotEmpty(t, ps.Estimate.ARefused)
	assert.Equal(t, 1, ps.Pods)
	assert.False(t, st.FlowControlSeries)

	st = goldenState(t, ttftOpenShortFixture, 0)
	require.Len(t, st.Prefill, 1)
	ps = st.Prefill[0]
	require.True(t, ps.EstimateRead)
	// The planner's replay turns on the median overhead and the low-load
	// test by rate (PlannerSwitches, issue
	// llm-d-incubation/llm-d-scaling-manager#306): 14.43 ms, where P1's
	// own replay, with the least overhead, reads 11.58 ms
	// (TestTTFTValidation_P1OnTheGoldens).
	assert.InDelta(t, 0.01443, ps.Estimate.A, 0.00001)
	// Its prefill pod never queued: the planner's replay takes the served
	// peak as a lower bound (saturation.SwitchPrefillVPServedUnqueued),
	// where P1's own refuses V_P.
	assert.Empty(t, ps.Estimate.VPRefused)
	assert.Equal(t, prefill.SourceServedPeak, ps.Estimate.VPSource)
	assert.True(t, ps.Estimate.VPLowerBound)
	assert.Equal(t, prefill.NeverQueued, ps.Estimate.VPLowerBoundReason)
	assert.Equal(t, prefill.AModelQuadratic, ps.Estimate.AModel)
	assert.Positive(t, ps.PromptTokens)
	assert.Positive(t, ps.PromptCycles)
	assert.LessOrEqual(t, ps.PromptCycles, shapeCycles)

	var decode *VariantState
	for i := range st.Variants {
		if domain.CanonicalRole(st.Variants[i].Role) == domain.RoleDecode {
			decode = &st.Variants[i]
		}
	}
	require.NotNil(t, decode, "no decode variant")
	assert.Positive(t, decode.DecodeTTFT.EngineTTFT.Seconds)
	assert.GreaterOrEqual(t, decode.DecodeTTFT.EngineTTFT.PromptTokens, whatif.MinDecodeTTFTPrompt)
	assert.Positive(t, decode.DecodeTTFT.TransferSeconds)
}

// A cycle before P1 learned a figure reads the estimate as it stood then.
func TestStateAt_TheEstimateIsTheCycles(t *testing.T) {
	early := goldenState(t, ttftOpenShortFixture, 3)
	late := goldenState(t, ttftOpenShortFixture, 0)
	require.Len(t, early.Prefill, 1)
	require.True(t, early.Prefill[0].EstimateRead)
	assert.Zero(t, early.Prefill[0].Estimate.A, "a learned by the third cycle")
	assert.Positive(t, late.Prefill[0].Estimate.A)
}

func prefillRow(pod string, computed, requests float64) domain.ReplicaMetrics {
	return domain.ReplicaMetrics{VariantName: "pre", PodName: pod, Ready: true,
		PrefillComputedTokenRate: computed, PrefillComputedTokenRateKnown: true,
		RequestRate: requests, RequestRateKnown: true}
}

func decodeRow(pod string, ttft, requests float64) domain.ReplicaMetrics {
	return domain.ReplicaMetrics{VariantName: "dec", PodName: pod, Ready: true, AvgTTFT: ttft, AvgTTFTKnown: true,
		RequestRate: requests, RequestRateKnown: true}
}

func pdInput(rows ...domain.ReplicaMetrics) domain.AnalyzerInput {
	return domain.AnalyzerInput{ReplicaMetrics: rows, VariantStates: []domain.VariantReplicaState{
		{VariantName: "pre", Role: domain.RolePrefill}, {VariantName: "dec", Role: domain.RoleDecode}}}
}

// A window learns the term from the rows a golden holds: each staircase phase,
// one prompt length, gives a slope and a base past the latch, with no router
// mean recorded. The slope is the step law's k: the deployment's own reading
// pooled with prefill.StepCountPrior, so it lies between that prior and D's own
// fit of the same rows (fit, the slope this test pinned before the law). The
// figures are the page's.
func TestGoldens_TheDecodeTermIsLearned(t *testing.T) {
	t.Parallel() // reads the goldens, writes nowhere
	for fixture, want := range map[string]struct{ base, step, fit float64 }{
		"ttft-staircase-a-off": {0.0025873, 7.2270, 7.0469},
		"ttft-staircase-b-off": {0.0362591, 6.9994, 6.6086},
		"ttft-staircase-b-on":  {0.0363308, 6.9182, 6.4443},
		"ttft-staircase-c-on":  {0.0383070, 7.7443, 8.0912},
	} {
		st := goldenState(t, fixture, 0)
		i := slices.IndexFunc(st.Variants, func(v VariantState) bool { return domain.CanonicalRole(v.Role) == domain.RoleDecode })
		require.GreaterOrEqual(t, i, 0, fixture)
		term := st.Variants[i].DecodeTTFT.Term
		assert.False(t, term.StepAssumed, fixture)
		assert.False(t, term.EngineOmitted, fixture)
		assert.InDelta(t, want.base, term.Engine.Base, 1e-6, fixture)
		assert.InDelta(t, want.step, term.PerStep, 1e-3, fixture)
		assert.True(t, term.StepLaw, fixture)
		assert.False(t, term.StepCountPrior, fixture)
		lo, hi := min(want.fit, prefill.StepCountPrior), max(want.fit, prefill.StepCountPrior)
		assert.True(t, lo < term.PerStep && term.PerStep < hi, "%s: k %v between the fit %v and the prior", fixture, term.PerStep, want.fit)
		assert.True(t, term.HopAssumed, fixture)
		assert.Equal(t, prefill.NoRouterMean, term.HopRefused, fixture)
	}
}

// The state's term is what the cycles teach: with no reading it is omitted,
// with a reading and no fit held and assumed, and a sweep of step times is the
// fit, whose slope the step law pools with its prior.
func TestTTFTSamples_TheTerm(t *testing.T) {
	term := func(s *ttftSamples) whatif.DecodeTerm {
		return whatif.TermFromEstimate(s.terms["dec"].Estimate())
	}
	args := func(string) string { return "" }
	row := func(step float64) domain.ReplicaMetrics {
		r := decodeRow("d0", 0.03+5*step, 10)
		r.AvgITL, r.AvgITLKnown, r.AvgInputTokens, r.AvgInputTokensRecent = step, true, 1000, 1000
		r.CapacityQueueKnown = true
		return r
	}
	s := newTTFTSamples(false)
	in := pdInput(prefillRow("p0", 1000, 1))
	s.note(in, 1, time.Unix(0, 0))
	s.noteTerm(in, time.Unix(0, 0), args)
	assert.True(t, term(s).EngineOmitted)

	in = pdInput(prefillRow("p0", 1000, 1), row(0.003))
	s.note(in, 2, time.Unix(60, 0))
	s.noteTerm(in, time.Unix(60, 0), args)
	held := term(s)
	assert.True(t, held.StepAssumed)
	assert.InDelta(t, 0.003, held.FromITL, 1e-12)

	for i := range 12 + prefill.FitSetCycles {
		in = pdInput(prefillRow("p0", 1000, 1), row(0.002+float64(i%6)*0.002))
		s.note(in, 3+i, time.Unix(int64(120+60*i), 0))
		s.noteTerm(in, time.Unix(int64(120+60*i), 0), args)
	}
	fit := term(s)
	assert.False(t, fit.StepAssumed)
	assert.InDelta(t, 5, s.terms["dec"].Estimate().Decode.PerStep, 1e-6, "the sweep is D's fit")
	// The rows hold the line exactly, so the reading's own variance is nil and
	// it weighs StepCountSpread², as the prior does: k is their mean.
	assert.True(t, fit.StepLaw)
	assert.False(t, fit.StepCountPrior)
	assert.InDelta(t, (5+prefill.StepCountPrior)/2, fit.PerStep, 1e-6)
	assert.True(t, fit.HopAssumed, "this recording holds no router mean")

	// A held router teaches no hop, here as in S1.
	busy := newTTFTSamples(false)
	for i := range 60 {
		rows := pdInput(prefillRow("p0", 1000, 1), row(0.003))
		for j := range rows.ReplicaMetrics {
			rows.ReplicaMetrics[j].AvgTTFT, rows.ReplicaMetrics[j].AvgTTFTKnown = 0.05, true
		}
		rows.RouterLatency = &domain.RouterLatency{WindowSeconds: 300, TTFTSumRate: 2, TTFTCountRate: 10}
		rows.SchedulerQueue = &domain.SchedulerQueueMetrics{QueueSize: 2}
		busy.noteTerm(rows, time.Unix(int64(15*i), 0), args)
	}
	assert.Equal(t, prefill.TooFewHopWindows, term(busy).HopRefused)

	// New engine arguments start the variant's readings again.
	s.noteTerm(in, time.Unix(6000, 0), func(string) string { return "a" })
	s.noteTerm(in, time.Unix(6060, 0), func(string) string { return "b" })
	assert.Equal(t, prefill.TooFewDecodeMinutes, term(s).EngineRefused)
}

// The prompt is computed tokens over requests across the cycles, and a cycle
// with no traffic does not read as a prompt of nothing.
func TestTTFTSamples_Prompt(t *testing.T) {
	s := newTTFTSamples(false)
	s.note(pdInput(prefillRow("p0", 1000, 1)), 1, time.Time{})
	s.note(pdInput(prefillRow("p0", 9000, 3)), 2, time.Time{})
	s.note(pdInput(prefillRow("p0", 0, 0)), 3, time.Time{})
	tokens, from, to, cycles := s.prompts["pre"].Prompt()
	assert.InDelta(t, 2500, tokens, 1e-9)
	assert.Equal(t, []int{1, 2, 2}, []int{from, to, cycles})

	var none *whatif.PromptWindow
	got, _, _, n := none.Prompt()
	assert.Zero(t, got)
	assert.Zero(t, n)
}

// A row that is not serving is not read: not Ready, or a warm-pool bridge.
func TestTTFTSamples_ReadsServingRowsOnly(t *testing.T) {
	s := newTTFTSamples(false)
	notReady := prefillRow("p1", 100000, 1)
	notReady.Ready = false
	bridge := prefillRow("p2", 100000, 1)
	bridge.FromWarmPool = true
	s.note(pdInput(prefillRow("p0", 2000, 1), notReady, bridge), 1, time.Time{})
	tokens, _, _, _ := s.prompts["pre"].Prompt()
	assert.InDelta(t, 2000, tokens, 1e-9)
	require.NotNil(t, s.shares["pre"])
	assert.Equal(t, 1, s.shares["pre"].Pods())
}

// f_raw is the busiest pod over the mean, a pod with no rate counting as one
// that computed nothing; the window is the largest and least over the cycles
// that read one, and restarts at another pod count.
func TestTTFTSamples_RawShare(t *testing.T) {
	share := func(rows ...domain.ReplicaMetrics) (float64, float64, bool) {
		s := newTTFTSamples(false)
		s.note(pdInput(rows...), 1, time.Time{})
		return s.shares["pre"].read()
	}
	// Four Ready pods, one unread: 3000 over 5000/4.
	unread := prefillRow("p3", 0, 1)
	unread.PrefillComputedTokenRateKnown = false
	got, _, _ := share(prefillRow("p0", 3000, 1), prefillRow("p1", 1000, 1), prefillRow("p2", 1000, 1), unread)
	assert.InDelta(t, 2.4, got, 1e-9)
	got, _, _ = share(prefillRow("p0", 0, 1), prefillRow("p1", 0, 1))
	assert.Zero(t, got, "no rate on any row")
	got, _, _ = share(prefillRow("p0", 500, 1))
	assert.Zero(t, got, "one pod has no share")

	s := newTTFTSamples(false)
	s.note(pdInput(prefillRow("p0", 900, 1), prefillRow("p1", 100, 1)), 1, time.Time{}) // 1.8, on two pods
	s.note(pdInput(prefillRow("p0", 500, 1)), 2, time.Time{})                           // one pod: restarts
	s.note(pdInput(prefillRow("p0", 300, 1), prefillRow("p1", 200, 1)), 3, time.Time{}) // two pods: restarts, 1.2
	s.note(pdInput(prefillRow("p0", 400, 1), prefillRow("p1", 200, 1)), 4, time.Time{}) // 1.33
	largest, least, full := s.shares["pre"].read()
	assert.InDelta(t, 4.0/3, largest, 1e-9)
	assert.InDelta(t, 1.2, least, 1e-9)
	assert.False(t, full)

	// An idle tail forgets nothing: S1 appends only the cycles that read one.
	for c := 5; c < 5+2*whatif.TTFTWindowCycles; c++ {
		s.note(pdInput(prefillRow("p0", 0, 0), prefillRow("p1", 0, 0)), c, time.Time{})
	}
	largest, _, full = s.shares["pre"].read()
	assert.InDelta(t, 4.0/3, largest, 1e-9)
	assert.False(t, full)

	for c := 20; c < 20+whatif.TTFTWindowCycles; c++ {
		s.note(pdInput(prefillRow("p0", 300, 1), prefillRow("p1", 200, 1)), c, time.Time{})
	}
	largest, least, full = s.shares["pre"].read()
	assert.InDelta(t, 1.2, largest, 1e-9)
	assert.InDelta(t, 1.2, least, 1e-9)
	assert.True(t, full)
}

// The decode engine's TTFT is a pair: the largest cycle's mean, with that
// cycle's prompt, each mean weighted by the rows' request rates.
func TestTTFTSamples_EngineTTFTIsAPair(t *testing.T) {
	s := newTTFTSamples(false)
	s.note(pdInput(prefillRow("p0", 8000, 1), decodeRow("d0", 0.1, 1), decodeRow("d1", 0.3, 3)), 1, time.Time{}) // 0.25 at 8000
	s.note(pdInput(prefillRow("p0", 2000, 1), decodeRow("d0", 0.05, 1)), 2, time.Time{})                         // 0.05 at 2000
	require.Len(t, s.engineTTFT["dec"], 2)
	assert.InDelta(t, 0.25, s.engineTTFT["dec"][0].Seconds, 1e-9)
	assert.InDelta(t, 8000, s.engineTTFT["dec"][0].PromptTokens, 1e-9)

	// No prompt in the cycle: nothing to pair it with, an empty slot.
	s.note(pdInput(prefillRow("p0", 0, 0), decodeRow("d0", 9, 1)), 3, time.Time{})
	require.Len(t, s.engineTTFT["dec"], 3)
	assert.Zero(t, s.engineTTFT["dec"][2])

	// Rows with no request rate read equally.
	u := newTTFTSamples(false)
	d0, d1 := decodeRow("d0", 0.1, 0), decodeRow("d1", 0.3, 0)
	u.note(pdInput(prefillRow("p0", 2000, 1), d0, d1), 1, time.Time{})
	assert.InDelta(t, 0.2, u.engineTTFT["dec"][0].Seconds, 1e-9)

	// The last 5 cycles, not the last 5 readings: idle cycles age a figure out.
	idle := func(c int) { s.note(pdInput(prefillRow("p0", 0, 0), decodeRow("d0", 0, 0)), c, time.Time{}) }
	idle(10)
	idle(11)
	idle(12)
	assert.InDelta(t, 0.05, largestTTFT(s.engineTTFT["dec"]).Seconds, 1e-12, "the 0.25 has aged out")
	idle(13)
	assert.Len(t, s.engineTTFT["dec"], whatif.TTFTWindowCycles)
	assert.Zero(t, largestTTFT(s.engineTTFT["dec"]))
}

// A zero is no reading of a latency: it does not pull a mean low.
func TestTTFTSamples_ZeroReadingsAreSkipped(t *testing.T) {
	s := newTTFTSamples(false)
	zero := decodeRow("d1", 0, 1)
	zero.AvgKVTransferTime, zero.AvgKVTransferTimeKnown = 0, true
	d0 := decodeRow("d0", 0.1, 1)
	d0.AvgKVTransferTime, d0.AvgKVTransferTimeKnown = 0.02, true
	in := pdInput(prefillRow("p0", 2000, 1), d0, zero)
	s.note(in, 1, time.Time{})
	s.noteTerm(in, time.Time{}, func(string) string { return "" })
	assert.InDelta(t, 0.1, s.engineTTFT["dec"][0].Seconds, 1e-12)
	assert.InDelta(t, 0.02, s.transfers["dec"].Reading().Quiet, 1e-12)
}

// The figures the CLI's closing note quotes, from the frozen table: the ratio
// of predicted to observed at the assumed spread, and the most under at the
// sent one. A move of the table fails here before the note goes stale.
func TestTTFTFrozen_TheNotesFigures(t *testing.T) {
	var assumed []float64
	under := 1.0
	for _, c := range ttftFrozen {
		if c.refused != "" {
			continue
		}
		r := c.predicted / c.observed
		if c.cv == s1PromptCV {
			assumed = append(assumed, r)
		} else {
			under = min(under, r)
		}
	}
	require.Len(t, assumed, 14)
	// 1.16 since prefill-a-median-overhead is on from the constructor (1.1
	// with the least overhead).
	assert.InDelta(t, 1.16, slices.Min(assumed), 0.05)
	assert.InDelta(t, 4.1, slices.Max(assumed), 0.05)
	assert.InDelta(t, 0.325, 1-under, 0.005) // the note rounds it to 33%
	assert.InDelta(t, 0.06, knownPromptCV, 0.005)
	over := 0
	for _, r := range assumed {
		if r > 1.25 {
			over++
		}
	}
	assert.Equal(t, 13, over, "reads over at all but one level")
}

// The largest TTFT comes with its own cycle's prompt.
func TestLargestTTFT(t *testing.T) {
	assert.Equal(t, whatif.DecodeTTFT{Seconds: 0.3, PromptTokens: 500}, largestTTFT([]whatif.DecodeTTFT{
		{Seconds: 0.1, PromptTokens: 9000}, {Seconds: 0.3, PromptTokens: 500}, {Seconds: 0.2, PromptTokens: 7000}}))
	assert.Zero(t, largestTTFT(nil))
}

// An estimate stashed at another cycle is not this cycle's.
func TestEstimateAt(t *testing.T) {
	now := time.Date(2026, 11, 5, 8, 0, 0, 0, time.UTC)
	stash := func(at time.Time, ok bool) func(string, string, string) (prefill.Estimate, time.Time, bool) {
		return func(ns, model, v string) (prefill.Estimate, time.Time, bool) {
			assert.Equal(t, []string{"ns", "m", "v"}, []string{ns, model, v})
			return prefill.Estimate{VP: 7}, at, ok
		}
	}
	est, ok := estimateAt(stash(now, true), "ns", "m", "v", now)
	assert.True(t, ok)
	assert.Equal(t, 7.0, est.VP)
	est, ok = estimateAt(stash(now.Add(-15*time.Second), true), "ns", "m", "v", now)
	assert.False(t, ok)
	assert.Zero(t, est.VP)
	_, ok = estimateAt(stash(now, false), "ns", "m", "v", now)
	assert.False(t, ok)
}

// Cycle 5 of the short run holds a wait histogram at rate 0 and no queue, on a
// run goldens.yaml describes as flow control off. The state reads no queue
// series there, as S1 does.
func TestStateAt_AZeroRateWaitHistogramIsNoFlowControl(t *testing.T) {
	assert.False(t, goldenState(t, ttftOpenShortFixture, 5).FlowControlSeries)
}

// The acceptance run holds a queue for one model of its three, and the state
// says so for that model and not for the others.
func TestStateAt_AQueueIsFlowControl(t *testing.T) {
	gz, err := os.ReadFile(filepath.Join(goldenDir, "acceptance", RecordingName))
	require.NoError(t, err)
	raw, err := gunzip(gz)
	require.NoError(t, err)
	for model, want := range map[string]bool{"model-01": true, "model-03": false} {
		st, err := StateAt(context.Background(), raw, Options{}, StateQuery{ModelID: model})
		require.NoError(t, err)
		assert.Equal(t, want, st.FlowControlSeries, model)
	}
}

// The transfer is the mean over the rows that read one, and an unread row is
// not a zero.
func TestTTFTSamples_Transfer(t *testing.T) {
	s := newTTFTSamples(false)
	d0 := decodeRow("d0", 0.1, 1)
	d0.AvgKVTransferTime, d0.AvgKVTransferTimeKnown = 0.02, true
	d1 := decodeRow("d1", 0.1, 1)
	s.noteTerm(pdInput(prefillRow("p0", 2000, 1), d0, d1), time.Time{}, func(string) string { return "" })
	assert.InDelta(t, 0.02, s.transfers["dec"].Reading().Figure(), 1e-12)
}

// The replay feeds the joint window as S1 does: only one prefill and one
// decode variant, keyed to their engines (a change sweeps it), and the
// prefill prompt read SGLang's way where the variant runs SGLang.
func TestTTFTSamples_TheJointFeedIsS1s(t *testing.T) {
	pre := domain.ReplicaMetrics{VariantName: "pre", PodName: "p0", Ready: true, RequestRate: 10, RequestRateKnown: true,
		AvgPrefillTime: 0.03, AvgPrefillTimeKnown: true, AvgQueueTimeKnown: true, AvgInputTokensRecent: 8000,
		PrefillComputedTokenRate: 40000, PrefillComputedTokenRateKnown: true}
	in := pdInput(pre)
	now := time.Unix(1_700_000_000, 0)
	args := func(string) string { return "args-a" }
	vllm := func(string) bool { return false }
	s := newTTFTSamples(false)
	for range prefill.MinJointReadings {
		s.noteJoint(in, now, args, vllm)
	}
	est := s.joint.Estimate()
	require.Empty(t, est.PrefillWorkRefused)
	assert.InDelta(t, 4000, est.PrefillWorkPrompt, 1e-9, "vLLM reads the prompt from the computed-token rate")

	sglang := newTTFTSamples(false)
	for range prefill.MinJointReadings {
		sglang.noteJoint(in, now, args, func(v string) bool { return v == "pre" })
	}
	assert.InDelta(t, 8000, sglang.joint.Estimate().PrefillWorkPrompt, 1e-9, "SGLang reads it from the prompt length")

	s.noteJoint(in, now, func(string) string { return "args-b" }, vllm)
	assert.Equal(t, prefill.NoQueueFreeMinutes, s.joint.Estimate().PrefillWorkRefused, "new arguments sweep the window")

	two := in
	two.VariantStates = append(slices.Clone(in.VariantStates), domain.VariantReplicaState{VariantName: "dec2", Role: domain.RoleDecode})
	other := newTTFTSamples(false)
	for range prefill.MinJointReadings {
		other.noteJoint(two, now, args, vllm)
	}
	assert.Equal(t, prefill.NoQueueFreeMinutes, other.joint.Estimate().PrefillWorkRefused, "two decode variants: not fed")
}

// The TTFT mean lags the queue: after the queue drains, the cycles inside
// prefill.DecodeTTFTLag read a high TTFT with none waiting. They carry the backlog, the
// window reads its largest, and no cycle is named calm until a whole window
// has passed clear of them.
func TestTTFTSamples_TheBacklogOutlivesTheQueue(t *testing.T) {
	row := func(ttft float64, capacity int) domain.ReplicaMetrics {
		r := decodeRow("d0", ttft, 10)
		r.CapacityQueueKnown, r.CapacityQueueLength, r.QueueLength = true, capacity, capacity+2
		return r
	}
	s := newTTFTSamples(false)
	t0 := time.Unix(1000, 0)
	cycle := 0
	step := func(ttft float64, capacity int) (whatif.DecodeTTFT, int) {
		cycle++
		s.note(pdInput(prefillRow("p0", 8000, 1), row(ttft, capacity)), cycle, t0.Add(time.Duration(cycle)*15*time.Second))
		top := largestTTFT(s.engineTTFT["dec"])
		top.Waiting = windowBacklog(s.engineTTFT["dec"])
		return top, s.backlogs["dec"].calm
	}
	for range 6 {
		step(0.15, 0)
	}
	_, calm := step(9, 136)
	require.Equal(t, 6, calm, "the cycle before the backlog is the calm one")
	// The queue is gone; the mean still reads it.
	for _, ttft := range []float64{6.8, 6.8, 3, 1, 0.5, 0.2, 0.16, 0.15} {
		top, c := step(ttft, 0)
		assert.Positive(t, top.Waiting, "cycle %d: the %.1f s figure is the queue's", cycle, top.Seconds)
		assert.Equal(t, 6, c, "cycle %d is not calm", cycle)
	}
	// Past the lag the cycles are clear, and a window of them is calm.
	var top whatif.DecodeTTFT
	for range whatif.TTFTWindowCycles + 1 {
		top, calm = step(0.15, 0)
	}
	assert.Zero(t, top.Waiting)
	assert.InDelta(t, 0.15, top.Seconds, 1e-9)
	assert.Equal(t, cycle, calm)
}

// A row that does not say why its requests wait reads no backlog and marks
// the window unread, for a window's length.
func TestTTFTSamples_AnUnreadBacklogIsSaid(t *testing.T) {
	s := newTTFTSamples(false)
	r := decodeRow("d0", 9, 10)
	r.QueueLength = 300
	s.note(pdInput(prefillRow("p0", 8000, 1), r), 1, time.Unix(0, 0))
	assert.Zero(t, s.engineTTFT["dec"][0].Waiting)
	assert.True(t, s.backlogs["dec"].unreadInView)
	known := decodeRow("d0", 0.1, 10)
	known.CapacityQueueKnown = true
	for i := range whatif.TTFTWindowCycles {
		s.note(pdInput(prefillRow("p0", 8000, 1), known), 2+i, time.Unix(int64(15*(i+1)), 0))
	}
	assert.False(t, s.backlogs["dec"].unreadInView)
}

// On b-off the last cycle's decode engine TTFT was read with hundreds waiting,
// and cycle 249 is the latest whose window carried none; at 240 the figure is
// calm.
func TestDecodeTTFT_WaitingAndCalmCycle(t *testing.T) {
	last := goldenState(t, "ttft-staircase-b-off", 0)
	early := goldenState(t, "ttft-staircase-b-off", 240)
	for _, c := range []struct {
		st      *State
		waiting bool
		calm    int
	}{{last, true, 249}, {early, false, 240}} {
		var d *DecodeTTFTState
		for i := range c.st.Variants {
			if c.st.Variants[i].DecodeTTFT.EngineTTFT.Seconds > 0 {
				d = &c.st.Variants[i].DecodeTTFT
			}
		}
		require.NotNil(t, d, "cycle %d", c.st.Cycle)
		assert.Equal(t, c.waiting, d.EngineTTFT.Waiting > 0, "cycle %d: %d waiting", c.st.Cycle, d.EngineTTFT.Waiting)
		assert.Equal(t, c.calm, d.CalmCycle, "cycle %d", c.st.Cycle)
		assert.False(t, d.CalmAt.IsZero(), "cycle %d", c.st.Cycle)
		assert.False(t, d.BacklogUnread, "the goldens carry the capacity series")
	}
}

// After a collapse the traffic often stops. An idle cycle reads no decode
// TTFT, so it is never named calm: answered there, the decode side would be
// left out, not read calm. The calm cycle stays the last one that read a calm
// figure until a window of such readings follows.
func TestTTFTSamples_AnIdleTailIsNotCalm(t *testing.T) {
	row := func(ttft float64, capacity int) domain.ReplicaMetrics {
		r := decodeRow("d0", ttft, 10)
		r.CapacityQueueKnown, r.CapacityQueueLength = true, capacity
		return r
	}
	s := newTTFTSamples(false)
	t0 := time.Unix(1000, 0)
	note := func(cycle int, rows ...domain.ReplicaMetrics) {
		s.note(pdInput(append([]domain.ReplicaMetrics{prefillRow("p0", 8000, 1)}, rows...)...), cycle, t0.Add(time.Duration(cycle)*15*time.Second))
	}
	for c := 1; c <= 6; c++ {
		note(c, row(0.15, 0))
	}
	note(7, row(9, 136))
	for c := 8; c <= 22; c++ {
		note(c)
	}
	assert.Equal(t, 6, s.backlogs["dec"].calm, "an idle tail names no calm cycle")
	for c := 23; c < 23+whatif.TTFTWindowCycles; c++ {
		note(c, row(0.15, 0))
	}
	assert.Equal(t, 22+whatif.TTFTWindowCycles, s.backlogs["dec"].calm, "a window of calm readings does")
}

// A window that begins inside a backlog's tail cannot see the backlog: its
// first cycles are not named calm on less than a whole window.
func TestTTFTSamples_AShortWindowIsNotCalm(t *testing.T) {
	s := newTTFTSamples(false)
	r := decodeRow("d0", 0.15, 10)
	r.CapacityQueueKnown = true
	for c := 1; c < whatif.TTFTWindowCycles; c++ {
		s.note(pdInput(prefillRow("p0", 8000, 1), r), c, time.Unix(int64(15*c), 0))
		assert.Zero(t, s.backlogs["dec"].calm, "cycle %d", c)
	}
	s.note(pdInput(prefillRow("p0", 8000, 1), r), whatif.TTFTWindowCycles, time.Unix(int64(15*whatif.TTFTWindowCycles), 0))
	assert.Equal(t, whatif.TTFTWindowCycles, s.backlogs["dec"].calm)
}
