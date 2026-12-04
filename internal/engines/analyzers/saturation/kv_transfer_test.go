package saturation

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

const (
	transferNS      = "test-ns"
	transferModel   = "test-model"
	transferVariant = "d"
)

// transferRig is an analyzer with one decode variant whose arguments name
// a NIXL connector, its clock, and the decode throughput key its rows are
// priced under.
type transferRig struct {
	a      *SaturationAnalyzer
	clock  time.Time
	params *capacity.EngineParams
	key    string
}

func newTransferRig(on bool) *transferRig {
	r := &transferRig{a: NewSaturationAnalyzer(capacity.NewStore()), clock: propStart}
	r.a.now = func() time.Time { return r.clock }
	r.a.plannerKVTransfer = on
	r.params = mtParams(256, "vllm:v1")
	r.params.KVConnector = "NixlConnector"
	r.a.capacityStore.Update(transferNS, transferModel, transferVariant,
		capacity.Record{EngineParams: r.params, AcceleratorName: "H100", GpuCount: 1}, r.clock)
	r.key = r.a.throughputKey(transferModel, transferNS, transferVariant, "H100", 1, domain.RoleDecode, 8000, 200, 5)
	return r
}

// note reads one minute of one pod: offered requests a second over a link of
// capacity bytes a second, each request pulling 1000 tokens of 50 kB. The
// time per byte is flat to 70% of the link and rises past it; with the link
// full the bytes stand at it and the loads in flight pile up.
func (r *transferRig) note(offered, capacityBytes float64) {
	const tokens, perByte = 1000.0, 1e-9
	perRequest := tokens * 50e3
	moved := min(offered*perRequest, capacityBytes)
	spb := perByte * (1 + 3*max(0, moved/capacityBytes-0.7)/0.3)
	served := moved / perRequest
	inFlight := moved * spb
	if offered*perRequest > capacityBytes {
		inFlight += 2 * (offered - served)
	}
	rm := domain.ReplicaMetrics{VariantName: transferVariant, PodName: "d0", Ready: true, RequestRate: served, TokensInUse: 1,
		KVTransferRates:             []domain.KVTransferRate{{Kind: domain.KVTransferNIXL, ByteRate: moved, SecondsRate: moved * spb}},
		ExternalKVTransferTokenRate: served * tokens, ExternalKVTransferTokenRateKnown: true,
		KVFetchInProgress: inFlight, KVFetchInProgressKnown: true}
	r.a.noteKVTransfer(rm, domain.RoleDecode, r.key, windowArgs(r.params), r.params, admissionOf(rm))
	r.clock = r.clock.Add(time.Minute)
}

// staircase reads 0.5 to 60 requests a second a pod over the link.
func (r *transferRig) staircase(capacityBytes float64) {
	for i := range 120 {
		r.note(0.5*float64(i+1), capacityBytes)
	}
}

// Off from the constructor: nothing is recorded or read, and the engine
// names no namespace for the transfer queries.
func TestPlannerKVTransfer_OffFromTheConstructor(t *testing.T) {
	a := NewSaturationAnalyzer(capacity.NewStore())
	assert.False(t, a.plannerKVTransfer)
	assert.False(t, a.ReadsKVTransfer())
	r := newTransferRig(false)
	r.staircase(1.5e9)
	r.a.mu.Lock()
	assert.Empty(t, r.a.kvTransfers)
	assert.Empty(t, r.a.saturatedThroughput, "no transfer window")
	r.a.mu.Unlock()
	_, ok := r.a.KVTransferRow(transferNS, transferModel, transferVariant, nil, 40, 2, math.NaN())
	assert.False(t, ok)
	assert.False(t, r.a.KVTransferFloor(transferNS, transferModel, transferVariant, nil, 40, 2).OK)
}

// A link that saturates under the staircase: the row's knee is measured,
// under today's compute knee, and floors the controller; the fast-link
// control over the same staircase reads a lower bound that never does.
func TestPlannerKVTransfer_SaturatingLinkReadsAMeasuredKnee(t *testing.T) {
	slow := newTransferRig(true)
	slow.staircase(1.5e9)
	row, ok := slow.a.KVTransferRow(transferNS, transferModel, transferVariant, nil, 40, 2, math.NaN())
	require.True(t, ok)
	assert.Equal(t, whatif.LimitMeasured, row.Knee.Source)
	assert.Less(t, row.Knee.Value, 30.0, "under the full link's 30 req/s")
	assert.Greater(t, row.Knee.Value, 20.0)
	compute := whatif.Limit{By: whatif.BoundOperatingPoint, Value: 50, Source: whatif.LimitDerived}
	k := whatif.KneeOfResources([]whatif.ResourceRow{row}, compute)
	assert.Equal(t, whatif.BoundKVTransfer, k.By)
	assert.True(t, slow.a.KVTransferFloor(transferNS, transferModel, transferVariant, nil, 40, 2).OK)

	fast := newTransferRig(true)
	fast.staircase(100e9)
	row, ok = fast.a.KVTransferRow(transferNS, transferModel, transferVariant, nil, 40, 2, math.NaN())
	require.True(t, ok)
	assert.Equal(t, whatif.LimitLowerBound, row.Knee.Source)
	k = whatif.KneeOfResources([]whatif.ResourceRow{row}, compute)
	assert.Equal(t, compute.By, k.By, "the fast link moves nothing")
	assert.Equal(t, compute.Value, k.Value)
	assert.False(t, fast.a.KVTransferFloor(transferNS, transferModel, transferVariant, nil, 40, 2).OK, "no ratchet")

	tr, ok := fast.a.KVTransfer(transferNS, transferModel, transferVariant, nil)
	require.True(t, ok)
	assert.Equal(t, whatif.BytesPerTokenCounters, tr.BytesPerToken.Source)
	assert.InDelta(t, 50e3, tr.BytesPerToken.Value, 1e-6)
}

// A variant whose arguments name no connector or offload records nothing,
// nor does a row that is not decode or not serving.
func TestPlannerKVTransfer_OnlyWhereTheArgumentsNameAConnector(t *testing.T) {
	r := newTransferRig(true)
	r.params.KVConnector = ""
	r.staircase(1.5e9)
	r.a.mu.Lock()
	assert.Empty(t, r.a.kvTransfers)
	r.a.mu.Unlock()
	assert.False(t, NamesKVTransfer(nil))
	assert.True(t, NamesKVTransfer(&capacity.EngineParams{KVOffloadingSize: 64}))
	assert.True(t, NamesKVTransfer(&capacity.EngineParams{KVOffloadingBackend: "native"}))

	r = newTransferRig(true)
	rm := domain.ReplicaMetrics{VariantName: transferVariant, PodName: "d0", Ready: false, RequestRate: 1, TokensInUse: 1,
		KVTransferRates: []domain.KVTransferRate{{Kind: domain.KVTransferNIXL, ByteRate: 1e9, SecondsRate: 1}}}
	r.a.noteKVTransfer(rm, domain.RoleDecode, r.key, windowArgs(r.params), r.params, admissionOf(rm))
	rm.Ready = true
	r.a.noteKVTransfer(rm, domain.RolePrefill, r.key, windowArgs(r.params), r.params, admissionOf(rm))
	r.a.mu.Lock()
	assert.Empty(t, r.a.kvTransfers, "not serving, or not decode")
	r.a.mu.Unlock()
}

// An argument change clears the points: they were another engine's link.
func TestPlannerKVTransfer_ArgsChangeClears(t *testing.T) {
	r := newTransferRig(true)
	r.staircase(1.5e9)
	r.params = mtParams(512, "vllm:v1")
	r.params.KVConnector = "NixlConnector"
	r.note(1, 1.5e9)
	r.a.mu.Lock()
	defer r.a.mu.Unlock()
	s := r.a.kvTransfers[kvTransferKey(r.key)]
	require.NotNil(t, s)
	assert.Len(t, s.points, 1)
	assert.Zero(t, r.a.prefillBoundHeld[kvTransferKey(r.key)].tokens, "the held figure went with the window")
}

// The transfer window travels in the snapshot with its held figure, in
// bytes a second, and is restored; a snapshot with no transfer window (one
// written before it) restores as it was.
func TestPlannerKVTransfer_WindowRestoresAndOldSnapshotsDoNot(t *testing.T) {
	r := newTransferRig(true)
	r.staircase(100e9)
	key := kvTransferKey(r.key)
	r.a.mu.Lock()
	held := r.a.prefillBoundHeld[key].tokens
	r.a.mu.Unlock()
	require.Greater(t, held, 0.0, "precondition: a held figure")

	raw, err := json.Marshal(r.a.ExportLearnedState())
	require.NoError(t, err)
	var state LearnedState
	require.NoError(t, json.Unmarshal(raw, &state))
	require.Contains(t, state.Throughput, key)
	require.NotNil(t, state.Throughput[key].Held)
	assert.InDelta(t, held, state.Throughput[key].Held.Tokens, 1e-6)
	assert.Zero(t, state.Throughput[key].Held.Prompt, "bytes a second hold for any prompt")

	next := newTransferRig(true)
	next.clock = r.clock
	next.a.RestoreLearnedState(state)
	_, installed := next.a.installRestored(transferNS, transferModel, transferVariant)
	require.True(t, installed)
	next.a.mu.Lock()
	assert.InDelta(t, held, next.a.prefillBoundHeld[key].tokens, 1e-6, "the held figure is restored")
	next.a.mu.Unlock()

	// A snapshot from before the window: the old analyzer's state, written
	// without the switch, restores and re-exports unchanged.
	old := newTransferRig(false)
	old.staircase(100e9)
	before := old.a.ExportLearnedState()
	again := newTransferRig(true)
	again.clock = old.clock
	again.a.RestoreLearnedState(before)
	again.a.installRestored(transferNS, transferModel, transferVariant)
	after := again.a.ExportLearnedState()
	assert.Equal(t, before.Throughput, after.Throughput)
	assert.Equal(t, before.ThroughputArgs, after.ThroughputArgs)
}

// The negative control: a saturating link moves the knee below today's, and
// on the parent commit nothing read the transfer at all, so the knee there
// was the compute knee whatever the link did. This test cannot build on the
// parent (no KVTransferRow); its failure there is the evidence.
func TestPlannerKVTransfer_KneeBelowTodays(t *testing.T) {
	r := newTransferRig(true)
	r.staircase(1.5e9)
	row, ok := r.a.KVTransferRow(transferNS, transferModel, transferVariant, nil, 40, 2, math.NaN())
	require.True(t, ok)
	today := whatif.Limit{By: whatif.BoundOperatingPoint, Value: 50, Source: whatif.LimitDerived}
	k := whatif.KneeOfResources([]whatif.ResourceRow{row}, today)
	assert.Less(t, k.Value, today.Value)
}
