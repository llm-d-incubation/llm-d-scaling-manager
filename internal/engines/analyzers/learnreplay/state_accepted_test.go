package learnreplay

import (
	"bytes"
	"context"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A row's sequences divide its step time by the tokens a step emits. A
// count of drafts over k by more than a rounding error is no count a step
// produced: the row reads the running gauge, and none without it. One over
// k by a rounding error, at or under k, and with no k stated, as read, as
// the ITL line reads it (domain.AcceptedOverMax). An infinite count is no
// count at any k (domain.ReplicaMetrics.AcceptedPerStep): one token a step, not zero
// sequences.
func TestRowSequences_WithholdsTheDraftsOverK(t *testing.T) {
	rm := fitRowInput(0.5, 210).ReplicaMetrics[0]
	rm.SpecAcceptedPerStep, rm.SpecAcceptedPerStepKnown = 4.5, true
	assert.Zero(t, itl.RowSequences(rm, 3), "4.5 drafts over k 3, no gauge: none")
	rm.RunningRequests, rm.RunningRequestsKnown = 40, true
	assert.InDelta(t, 40, itl.RowSequences(rm, 3), 1e-9, "4.5 drafts over k 3: the gauge")
	assert.InDelta(t, 210/5.5, itl.RowSequences(rm, 0), 1e-9, "no k: as read")
	assert.InDelta(t, 210/5.5, itl.RowSequences(rm, 5), 1e-9, "under k: as read")
	rm.SpecAcceptedPerStep = 3.000001
	assert.InDelta(t, 210/4.000001, itl.RowSequences(rm, 3), 1e-12, "over k by rounding: as read")
	// The edges at run time, as AcceptedOverMax computes the bound: a
	// constant expression is rounded once and can land a ulp over it.
	k := 3
	rm.SpecAcceptedPerStep = float64(k) * (1 + domain.AcceptedRoundingAllowance)
	assert.InDelta(t, 210/(1+rm.SpecAcceptedPerStep), itl.RowSequences(rm, k), 1e-12, "at the allowance's edge: as read")
	rm.SpecAcceptedPerStep = float64(k) * (1 + 2*domain.AcceptedRoundingAllowance)
	assert.InDelta(t, 40, itl.RowSequences(rm, k), 1e-9, "just past the allowance: the gauge")
	rm.SpecAcceptedPerStep = math.Inf(1)
	assert.InDelta(t, 210, itl.RowSequences(rm, 3), 1e-9, "an infinite count: no reading, one token a step")
	assert.InDelta(t, 210, itl.RowSequences(rm, 0), 1e-9, "an infinite count with no k: the same")
}

// specRecording is a recording of one Analyze whose decode row of variant v
// accepted 3.5 drafts a step, where v was filed with num_speculative_tokens
// 2. The row is a line row: 100 tokens/s at a 10 ms step and half the cache,
// with 40 running.
func specRecording(t *testing.T) []byte {
	t.Helper()
	in := ttftInput()
	row := &in.ReplicaMetrics[0]
	row.RequestRate, row.RequestRateKnown = 2, true
	row.SpecAcceptedPerStep, row.SpecAcceptedPerStepKnown = 3.5, true
	row.GenerationTokenRate, row.GenerationTokenRateKnown = 100, true
	row.KvUsageMean, row.KvUsageMeanKnown = 0.5, true
	row.RunningRequests, row.RunningRequestsKnown = 40, true
	f := newFixture(replayAt)
	f.buf.Reset()
	rec := learnrec.New(f.buf, 0)
	f.attach(rec)
	rec.Record(learnrec.KindStart, replayAt, defaultStart())
	f.store.FileScaleTarget(in.Namespace, in.ModelID, "v", "H100", 1, capacity.EngineParams{Engine: inferenceengine.EngineVLLM,
		MaxNumSeqs: 64, SpeculativeConfig: `{"method":"mtp","num_speculative_tokens":2}`}, false, replayAt)
	_, err := f.sat.Analyze(context.Background(), in)
	require.NoError(t, err)
	require.NoError(t, rec.Err())
	return bytes.Clone(f.buf.Bytes())
}

// The decode series reads the switch from the caller's options, as
// StatesFrom does: unset, the planner's (on), and the row over the filed k
// gives no token time; set off, the row is read as it is.
func TestDecodeSeriesFrom_ReadsTheSwitchFromTheOptions(t *testing.T) {
	raw := specRecording(t)
	q, v := StateQuery{Namespace: "ns", ModelID: "m"}, SeriesVariants{Decode: "v"}

	on, err := DecodeSeriesFrom(BytesSource(raw), Options{}, q, v)
	require.NoError(t, err)
	require.Len(t, on, 1)
	assert.Empty(t, on[0].Groups, "the planner's switches: 3.5 drafts over the filed k 2 give no token time")

	off, err := DecodeSeriesFrom(BytesSource(raw), Options{Switches: map[string]map[string]bool{
		PackageSLO: {slo.SwitchSpecAcceptedAtMostK: false}}}, q, v)
	require.NoError(t, err)
	require.Len(t, off, 1)
	require.Len(t, off[0].Groups, 1, "switched off: the row is read as it is")
	assert.InDelta(t, 3.5, off[0].Groups[0].Accepted, 1e-12)
	assert.InDelta(t, 0.01/4.5, off[0].Groups[0].TokenTime, 1e-12)
}

// The decode series reads a row's accepted drafts against the k its variant
// was filed with, and a variant filed with no speculation as it is.
func TestDecodeSeries_ReadsTheDraftsAgainstTheFiledK(t *testing.T) {
	drafts := filedDrafts{}
	drafts.file(capacity.FileScaleTargetEvent{Namespace: "ns", ModelID: "m", Variant: "d1",
		Params: capacity.EngineParams{Engine: inferenceengine.EngineVLLM, SpeculativeConfig: `{"num_speculative_tokens":2}`}})
	drafts.file(capacity.FileScaleTargetEvent{Namespace: "ns", ModelID: "m", Variant: "d2",
		Params: capacity.EngineParams{Engine: inferenceengine.EngineVLLM}})
	row := func(v string) domain.ReplicaMetrics {
		return domain.ReplicaMetrics{PodName: v + "-0", VariantName: v, Ready: true, RequestRate: 1, RequestRateKnown: true,
			AvgITL: 0.06, AvgITLKnown: true, SpecAcceptedPerStep: 3.5, SpecAcceptedPerStepKnown: true,
			RunningRequests: 4, RunningRequestsKnown: true}
	}
	at := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	in := seriesInput(1, row("d1"), row("d2"))
	c := decodeCycleOf(in, at, SeriesVariants{Decode: "d1"}, drafts.of(in))
	assert.Empty(t, c.Groups, "3.5 drafts over the filed k 2: no token time")
	assert.Equal(t, 1, c.RanksReported, "its running sequences are still read")

	fit := row("d1")
	fit.SpecAcceptedPerStep = 2
	in = seriesInput(1, fit, row("d2"))
	c = decodeCycleOf(in, at, SeriesVariants{Decode: "d1"}, drafts.of(in))
	require.Len(t, c.Groups, 1)
	assert.InDelta(t, 2, c.Groups[0].Accepted, 1e-12)
	assert.InDelta(t, 0.02, c.Groups[0].TokenTime, 1e-12, "a 60 ms step emitting 3 tokens")

	c = decodeCycleOf(in, at, SeriesVariants{Decode: "d2"}, drafts.of(in))
	require.Len(t, c.Groups, 1)
	assert.InDelta(t, 3.5, c.Groups[0].Accepted, 1e-12, "no k filed: as read")

	in = seriesInput(1, row("d1"))
	c = decodeCycleOf(in, at, SeriesVariants{Decode: "d1"}, nil)
	require.Len(t, c.Groups, 1)
	assert.InDelta(t, 3.5, c.Groups[0].Accepted, 1e-12, "switch off: as read")
}

// The planner's line rows read the store's k through StatesFrom: switch
// unset (the planner's, on), the row's 3.5 drafts over the filed k 2 read the
// running gauge, 40; set off, Little over the step's tokens, 100 x 0.01 /
// 4.5. Unset and off must differ, or the wiring from the store to
// itl.RowSequences is not reached.
func TestStatesFrom_LineRowsReadTheStoresK(t *testing.T) {
	raw := specRecording(t)
	rowsOf := func(opts Options) []whatif.LineRow {
		t.Helper()
		st, err := StateFrom(context.Background(), BytesSource(raw), opts, StateQuery{})
		require.NoError(t, err)
		for _, v := range st.Variants {
			if v.Variant == "v" {
				return v.LineRows
			}
		}
		t.Fatalf("no variant v in the state")
		return nil
	}
	on := rowsOf(Options{})
	require.Len(t, on, 1, "precondition: the row is a line row")
	assert.InDelta(t, 40, on[0].Sequences, 1e-9, "on: over the filed k, the gauge")

	off := rowsOf(Options{Switches: map[string]map[string]bool{PackageSLO: {slo.SwitchSpecAcceptedAtMostK: false}}})
	require.Len(t, off, 1)
	assert.InDelta(t, 100*0.01/4.5, off[0].Sequences, 1e-12, "off: read as it is")
}

// lines.note hands each variant's k to both of its itl.RowSequences reads: the
// line row's and the below-band row's. Twelve cycles a fill take each pod off
// its ramp, where a below-band row is read.
func TestLineSamplesNote_ReadsKForBothRows(t *testing.T) {
	spec := func(fill float64) domain.AnalyzerInput {
		in := fitRowInput(fill, 210)
		rm := &in.ReplicaMetrics[0]
		rm.SpecAcceptedPerStep, rm.SpecAcceptedPerStepKnown = 4.5, true
		rm.RunningRequests, rm.RunningRequestsKnown = 40, true
		return in
	}
	read := func(kOf whatif.MaxAccepted) (line, below []float64) {
		in := append(repeated(12, spec(0.5)), repeated(12, spec(0.05))...)
		l := newLineSamples()
		for i, c := range in {
			l.note(c, i+1, lineT0.Add(time.Duration(i)*15*time.Second), nil, kOf)
		}
		for _, r := range l.rows("v") {
			line = append(line, r.Sequences)
		}
		_, below = l.below.Evidence("v").BelowBand()
		return line, below
	}
	line, below := read(func(string) int { return 3 })
	require.NotEmpty(t, line, "precondition: line rows")
	require.NotEmpty(t, below, "precondition: below-band rows")
	for _, n := range line {
		assert.InDelta(t, 40, n, 1e-9, "the line row: over k 3, the gauge")
	}
	for _, n := range below {
		assert.InDelta(t, 40, n, 1e-9, "the below-band row: over k 3, the gauge")
	}

	line, below = read(nil)
	require.NotEmpty(t, line)
	require.NotEmpty(t, below)
	assert.InDelta(t, 210/5.5, line[0], 1e-9, "no k: as read")
	assert.InDelta(t, 210/5.5, below[0], 1e-9, "no k: as read")
}

// The planner reads the drafts against k; the controller's constructor does
// not (slo's TestSpecAcceptedAtMostK_OffFromTheConstructor).
func TestPlannerSwitches_TheSpecAcceptedAtMostKIsOn(t *testing.T) {
	assert.True(t, PlannerSwitches()[PackageSLO][slo.SwitchSpecAcceptedAtMostK])
	assert.Nil(t, maxAccepted(capacity.NewStore(), domain.AnalyzerInput{}, false), "off: read as they are")
}

// The series a replay collects in its own pass (SeriesSet) read the drafts
// against the filed k as DecodeSeriesFrom does: a row over the filed k gives
// no token time in both.
func TestSeriesSet_ReadsTheDraftsAgainstTheFiledK(t *testing.T) {
	raw := specRecording(t)
	q, v := StateQuery{Namespace: "ns", ModelID: "m"}, SeriesVariants{Decode: "v"}
	_, _, set, err := StatesRead(context.Background(), BytesSource(raw), Options{}, q, nil,
		ReadOptions{Series: &SeriesWant{Decode: true}})
	require.NoError(t, err)
	got, ok, err := set.Decode(v)
	require.NoError(t, err)
	require.True(t, ok)
	own, err := DecodeSeriesFrom(BytesSource(raw), Options{}, q, v)
	require.NoError(t, err)
	require.Len(t, own, 1)
	assert.Empty(t, own[0].Groups, "the decode series' own pass: no token time over the filed k")
	assert.Equal(t, own, got, "the set's decode series is the decode series' own")
}
