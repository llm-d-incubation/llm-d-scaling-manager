package throughput

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
)

// The line per token (itl_per_token.go, issue #633). The fixtures are
// generic: a vLLM engine that speculates with three draft tokens, its
// replicas accepting one a step, so a step emits two tokens and reads twice
// the time per token.

// speculating is vLLM with three speculative tokens.
var speculating = capacity.EngineParams{Engine: inferenceengine.EngineVLLM,
	SpeculativeConfig: `{"method":"eagle","num_speculative_tokens":3}`}

// specFleet is steadyFleet read in step time, each step accepting accepted
// drafts, with the counter read when counted.
func specFleet(accepted float64, counted bool) []domain.ReplicaMetrics {
	rows := steadyFleet()
	for i := range rows {
		rows[i].AvgITL = (1 + accepted) * lineAt(rows[i].KvUsageInstant)
		rows[i].SpecAcceptedPerStep, rows[i].SpecAcceptedPerStepKnown = accepted, counted
	}
	return rows
}

// A speculating fleet's line is fitted per token: its slope is the line the
// fleet runs per token, as a fleet that does not speculate reads it. The
// parent commit fitted the step time, and read the slope more than twice
// as steep. The same holds with the steady gate off, on the window the
// analyzer keeps of its own.
func TestITLPerToken_ASpeculatingFleetsLineIsPerToken(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    func() *ThroughputAnalyzer
	}{
		{"the tracker", NewThroughputAnalyzer},
		{"the parent's window", newParentLineAnalyzer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plain := newLineRun(t, tc.a())
			spec := newLineRun(t, tc.a().WithCapacityStore(paramsStore(speculating)))
			for range 12 {
				plain.step(steadyFleet())
				spec.step(specFleet(1, true))
			}
			require.Positive(t, plain.slope(), "premise: the fleet fits a line")
			require.InDelta(t, plain.slope(), spec.slope(), 1e-9*plain.slope(),
				"the speculating fleet's line is not the per-token line (plain A %g, speculating A %g)",
				plain.slope(), spec.slope())
		})
	}
}

// The counter alone decides the division where the store knows no engine
// (the analyzer's Observe, or a variant with no record): a row that read two
// accepted drafts a step is read per token all the same.
func TestITLPerToken_TheCounterDividesWithNoEngineKnown(t *testing.T) {
	plain := newLineRun(t, NewThroughputAnalyzer())
	spec := newLineRun(t, NewThroughputAnalyzer())
	for range 12 {
		plain.step(steadyFleet())
		spec.step(specFleet(2, true))
	}
	require.InDelta(t, plain.slope(), spec.slope(), 1e-9*plain.slope())
}

// Flags that speculate with no counter read offer no reading: a step time of
// unknown length is not a time per token, and the line stays silent rather
// than price the step. The parent commit priced it.
func TestITLPerToken_SpeculatingFlagsWithNoCounterOfferNoReading(t *testing.T) {
	r := newLineRun(t, NewThroughputAnalyzer().WithCapacityStore(paramsStore(speculating)))
	var has bool
	for range 12 {
		_, has = r.step(specFleet(1, false))
	}
	read, _, _ := lineRead(r.a)
	require.Equal(t, 3, read.Considered, "premise: the rows reach the line")
	require.Zero(t, read.Offered, "a step time with no counter was taken as a reading")
	require.False(t, has, "the variant was priced from step times")
}

// The GPS check compares the line's token rate with the engine's generated
// tokens a second. A speculating fleet generating what its per-token line
// predicts is no mismatch; on the parent commit its line was the step time,
// predicted half the tokens, and every replica mismatched.
func TestITLPerToken_TheGPSCheckReadsTokens(t *testing.T) {
	probe := newLineRun(t, NewThroughputAnalyzer())
	probe.step(steadyFleet())
	st, ok := probe.a.VariantState("m", "ns", "v1")
	require.True(t, ok)
	require.Positive(t, st.Shape.KVreq, "premise: the fleet has a shape")
	rows := func() []domain.ReplicaMetrics {
		rows := specFleet(1, true)
		for i := range rows {
			k := rows[i].KvUsageInstant
			seqs := k * float64(rows[i].TotalKvCapacityTokens) / st.Shape.KVreq
			rows[i].GenerationTokenRate, rows[i].GenerationTokenRateKnown = seqs/lineAt(k), true
		}
		return rows
	}
	a := NewThroughputAnalyzer().WithCapacityStore(paramsStore(speculating))
	r := newLineRun(t, a)
	for range 12 {
		r.step(rows())
	}
	a.mu.Lock()
	mismatched := a.variantStates[variantKey("ns", "m", "v1")].gpsMismatched
	a.mu.Unlock()
	require.False(t, mismatched, "a fleet generating the tokens its per-token line predicts read as a GPS mismatch")
}

// An expert-parallel group of four Pods, each running an engine, is one row:
// the collector merges its engines (collector.collapseToGroups), and the line
// reads the merged row at its mean fill against its ITL, never each engine's
// fill against the group's shared step time. It held so before #633 too: a
// pin, not a fix.
func TestITLPerToken_AGroupOfEnginesIsOneReading(t *testing.T) {
	early := lineStart.Add(-time.Hour)
	group := lineRow("group-0", 0.40, lineAt(0.40), early)
	group.EngineRanks = 4
	for i, k := range []float64{0.25, 0.35, 0.45, 0.55} {
		e := lineRow("group-0-"+string(rune('a'+i)), k, lineAt(0.40), early)
		group.GroupEngines = append(group.GroupEngines, domain.EngineReadingOf(e))
	}
	r := newLineRun(t, NewThroughputAnalyzer())
	r.step([]domain.ReplicaMetrics{group})
	read, _, _ := lineRead(r.a)
	require.Equal(t, 1, read.Considered, "the group's engines were read one by one")
	require.Equal(t, 1, read.Offered)
}
