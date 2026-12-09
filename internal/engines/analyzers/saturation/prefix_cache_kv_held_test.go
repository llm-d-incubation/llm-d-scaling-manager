package saturation

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// A resident reading once taken is held (withHeldResidentKV): a cycle whose
// reading fails a gate is priced from the last one taken, not from the
// hit-discounted shape. The tests drive the analyzer through Analyze, so they
// run on the commit before the hold and fail there.

// heldRig is one analyzer pricing variant-d's decode replicas under a fitted
// line, on a clock each cycle steps by 15 s.
type heldRig struct {
	a     *SaturationAnalyzer
	clock time.Time
}

func newHeldRig(t *testing.T) *heldRig {
	t.Helper()
	store := capacity.NewStore()
	store.Update("test-ns", "test-model", "variant-d", capacity.Record{
		AcceleratorName: "H200", GpuCount: 1, EngineParams: declaredParams(1024),
	}, time.Now())
	r := &heldRig{a: NewSaturationAnalyzer(store), clock: time.Now()}
	r.a.now = func() time.Time { return r.clock }
	r.a.publishLine(r.a.itlPhysicsKey("test-ns", "test-model", "variant-d", "H200", 1, ""),
		"a fitted line", itl.Model{A: 0.08, B: 0.01}, r.clock)
	return r
}

// cycle runs one cycle of rows with the ITL band's floor at minK and returns
// the first derived-mu line.
func (r *heldRig) cycle(t *testing.T, rows []domain.ReplicaMetrics, minK float64) map[string]any {
	t.Helper()
	ctx, logs := observedCtx(t)
	in := makeAnalyzerInput(rows, []domain.VariantReplicaState{{VariantName: "variant-d", Role: domain.RoleDecode,
		AcceleratorName: "H200", CurrentReplicas: len(rows), GPUsPerReplica: 1}})
	cfg := *in.Config.(*config.ScalingPolicy)
	cfg.AnalyzerTuning.ITLBand.MinObservableK = minK
	in.Config = &cfg
	_, err := r.a.Analyze(ctx, in)
	require.NoError(t, err)
	fields := requireLogged(t, logs, "derived-mu")
	require.Equal(t, true, fields["ok"], "the line prices mu: %v", fields)
	r.clock = r.clock.Add(15 * time.Second)
	return fields
}

// aboveContextRows is a decode fleet at a fill of 0.10: ten requests each on
// a 1,000,000-token cache, 10,000 tokens a request where the shape (1000 in,
// 100 out, hit 0.5) says 550 and the whole context 1050.
func aboveContextRows() []domain.ReplicaMetrics {
	rows := make([]domain.ReplicaMetrics, 3)
	for i := range rows {
		rows[i] = hitRow("pod-"+string(rune('a'+i)), 1000, 100, 1_000_000, 0.10, 10)
	}
	return rows
}

// The band's floor moves across the replicas' fill from one cycle to the
// next (0.05, 0.15, ...) while the fleet holds still at 0.10. On a cycle
// under the floor no replica passes the fill gate. Before the hold, those
// cycles fell back to the discount, 550 a request against the 10,000 read on
// the others, and the derived mu moved 18x with the floor. Held, every cycle
// prices 10,000, and the bound says the reading is above the context.
func TestKVResidentHeld_AFloorThatCrossesTheFillDoesNotFlipThePrice(t *testing.T) {
	r := newHeldRig(t)
	const cycles = 12
	kv := make([]float64, 0, cycles)
	rates := make([]float64, 0, cycles)
	for c := range cycles {
		minK := 0.05
		if c%2 == 1 {
			minK = 0.15
		}
		got := r.cycle(t, aboveContextRows(), minK)
		kv = append(kv, got["kvReqPerSeq"].(float64))
		rates = append(rates, got["rate"].(float64))
		assert.Equal(t, residentBoundAboveContext, got["residentKVBound"], "cycle %d (floor %.2f)", c, minK)
	}
	for c, v := range kv {
		assert.InDelta(t, 10_000, v, 1e-6, "cycle %d: the KV a request holds, read or held: %v", c, kv)
	}
	lo, hi := rates[0], rates[0]
	for _, v := range rates {
		lo, hi = min(lo, v), max(hi, v)
	}
	assert.InDelta(t, 1, hi/lo, 1e-9, "the derived mu holds still: %v", rates)
}

// Before any reading is taken there is nothing to hold: a fleet under the
// floor from its first cycle is priced at the discount, as before.
func TestKVResidentHeld_NoReadingYetIsTheDiscount(t *testing.T) {
	r := newHeldRig(t)
	got := r.cycle(t, aboveContextRows(), 0.15)
	assert.Equal(t, residentBoundNoReading, got["residentKVBound"])
	assert.InDelta(t, 550, got["kvReqPerSeq"], 1e-6)
}

// withinContextRows is a fleet whose requests hold 1000 tokens each, inside
// the context (1050): fifty on a 100,000-token cache at fill k.
func withinContextRows(k float64) []domain.ReplicaMetrics {
	return []domain.ReplicaMetrics{hitRow("pod-a", 1000, 100, 100_000, k, int(k*100))}
}

// A reading inside the context is held for K2DerivedWindow, then the price
// falls back to the discount. One above the context is held past it: no shape
// figure describes an engine that holds KV beyond its prompt and output.
func TestKVResidentHeld_HeldForTheWindowOrUntilReplacedAboveTheContext(t *testing.T) {
	inside := newHeldRig(t)
	got := inside.cycle(t, withinContextRows(0.5), 0.15)
	require.Equal(t, residentBoundNone, got["residentKVBound"], "premise: a reading inside the context")
	require.InDelta(t, 1000, got["kvReqPerSeq"], 1e-6)
	start := inside.clock.Add(-15 * time.Second)
	for inside.clock.Sub(start) <= K2DerivedWindow {
		got = inside.cycle(t, withinContextRows(0.10), 0.15)
		assert.InDelta(t, 1000, got["kvReqPerSeq"], 1e-6, "held within the window, at %s", inside.clock.Sub(start))
	}
	got = inside.cycle(t, withinContextRows(0.10), 0.15)
	assert.Equal(t, residentBoundNoReading, got["residentKVBound"], "past the window")
	assert.InDelta(t, 550, got["kvReqPerSeq"], 1e-6)

	above := newHeldRig(t)
	above.cycle(t, aboveContextRows(), 0.05)
	above.clock = above.clock.Add(2 * K2DerivedWindow)
	got = above.cycle(t, aboveContextRows(), 0.15)
	assert.Equal(t, residentBoundAboveContext, got["residentKVBound"], "above the context, held past the window")
	assert.InDelta(t, 10_000, got["kvReqPerSeq"], 1e-6)

	// A new reading replaces it at once: 20,000 a request at a fill of 0.20.
	rows := aboveContextRows()
	for i := range rows {
		rows[i].KvUsageInstant = 0.20
	}
	got = above.cycle(t, rows, 0.15)
	assert.InDelta(t, 20_000, got["kvReqPerSeq"], 1e-6, "the cycle's own reading")
	got = above.cycle(t, aboveContextRows(), 0.15)
	assert.InDelta(t, 20_000, got["kvReqPerSeq"], 1e-6, "and it is the one held")
}
