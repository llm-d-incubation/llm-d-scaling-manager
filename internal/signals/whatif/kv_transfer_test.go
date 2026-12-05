package whatif

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The bytes per token: the counters where read on enough samples, the
// engine's figure as the prior, the model configuration's only as the
// fallback, and none where nothing is known.
func TestKVBytesPerToken_CountersThenEngineThenModelConfig(t *testing.T) {
	prior := &KVBytesPrior{Bytes: 54.7e3 * 1000, Tokens: 1000}
	got := KVBytesPerToken(41.6e3, OnsetMinPoints, prior, 70e3)
	assert.Equal(t, BytesPerToken{Value: 41.6e3, Source: BytesPerTokenCounters}, got)

	got = KVBytesPerToken(41.6e3, OnsetMinPoints-1, prior, 70e3)
	assert.Equal(t, BytesPerTokenEngine, got.Source, "too few samples: the engine's own figure")
	assert.InDelta(t, 54.7e3, got.Value, 1e-6)

	got = KVBytesPerToken(math.NaN(), 0, nil, 70e3)
	assert.Equal(t, BytesPerToken{Value: 70e3, Source: BytesPerTokenModelConfig}, got, "a nil prior falls back")

	got = KVBytesPerToken(math.NaN(), 0, &KVBytesPrior{Bytes: math.NaN(), Tokens: 1}, 0)
	assert.True(t, math.IsNaN(got.Value))
	assert.Empty(t, got.Source)
}

// linkRun is a decode pod's transfer under a rate staircase over a link of
// capacity bytes a second: each request moves bytesPerRequest bytes
// (tokens tokens of bytesPerToken). The time per byte is flat to 70% of
// the link and rises past it; once the link is full the bytes stand at it
// and the loads in flight pile up (two more a request a second past it).
func linkRun(capacity float64) []TransferPoint {
	const (
		tokens        = 1000.0
		bytesPerToken = 50e3
		perByte       = 1e-9 // 1 s a GB a handle
	)
	bytesPerRequest := tokens * bytesPerToken
	out := make([]TransferPoint, 0, 120)
	for i := range 120 {
		offered := 0.5 * float64(i+1) // 0.5 to 60 req/s
		moved := min(offered*bytesPerRequest, capacity)
		u := moved / capacity
		spb := perByte * (1 + 3*max(0, u-0.7)/0.3)
		served := moved / bytesPerRequest
		inFlight := moved * spb
		if offered*bytesPerRequest > capacity {
			inFlight += 2 * (offered - served)
		}
		p := NotReadTransferPoint()
		p.BytesPerSecond, p.SecondsPerSecond = moved, moved*spb
		p.TokensPerSecond, p.Rate, p.InFlight = served*tokens, served, inFlight
		out = append(out, p)
	}
	return out
}

// computeKnee is today's knee in the tests: the compute limit a replica
// carries, in requests a second.
var computeKnee = Limit{By: BoundOperatingPoint, Value: 50, Source: LimitDerived}

// A link that saturates: the bytes a second plateau while the loads in
// flight stand and the time per byte rises. The knee is measured, below
// today's compute knee, and names the transfer.
func TestKVTransfer_SaturatingLinkSetsTheKnee(t *testing.T) {
	const capacity = 1.5e9 // full at 30 req/s
	tr := KVTransferOf(KVTransferInputs{Points: linkRun(capacity), PortRate: math.NaN(), Fallback: math.NaN()})
	require.True(t, tr.Onset.Reached, "the time per byte rose")
	assert.Equal(t, OnsetCostSecondsPerByte, tr.OnsetCost)
	assert.Equal(t, LimitMeasured, tr.Plateau.Source, "the loads stood while the bytes stopped")
	assert.InDelta(t, capacity, tr.Plateau.Value, 1, "the plateau is the link")
	assert.Equal(t, tr.Plateau, tr.Full, "no port rate read: the plateau is full")
	assert.Equal(t, BytesPerTokenCounters, tr.BytesPerToken.Source)
	assert.InDelta(t, 50e3, tr.BytesPerToken.Value, 1e-6)
	assert.InDelta(t, 1000, tr.TokensPerRequest, 1e-9)

	row := tr.RowAt(40, 2, math.NaN())
	assert.Equal(t, LimitMeasured, row.Knee.Source)
	// The onset is past 70% of the link: 21 req/s at 50 MB a request; under
	// the full link's 30.
	assert.Greater(t, row.Knee.Value, 20.0)
	assert.Less(t, row.Knee.Value, 30.0)
	assert.InDelta(t, 20*50e6, row.Use, 1e-3, "20 req/s a pod")
	assert.InDelta(t, 20*50e6/capacity, row.Utilization, 1e-9)

	k := KneeOfResources([]ResourceRow{row}, computeKnee)
	require.True(t, k.OK)
	assert.Equal(t, BoundKVTransfer, k.By, "the transfer knee is under today's")
	assert.Less(t, k.Value, computeKnee.Value)
	assert.True(t, KVTransferFloor(row).OK, "a measured knee floors the controller")
}

// The fast-link control: the same staircase over a link far wider than it
// carries. Nothing rises and nothing stands: the limit is a lower bound,
// the most a pod carried, and the knee stays today's.
func TestKVTransfer_FastLinkMovesNothing(t *testing.T) {
	tr := KVTransferOf(KVTransferInputs{Points: linkRun(100e9), Held: 1e9, Fallback: math.NaN()})
	assert.False(t, tr.Onset.Reached)
	assert.False(t, tr.Plateau.seen())
	assert.Equal(t, LimitLowerBound, tr.Limit.Source)
	assert.InDelta(t, 60*50e6, tr.Limit.Value, 1e-3, "the most a pod carried, over the held figure")
	assert.Equal(t, tr.Limit, tr.Full)

	row := tr.RowAt(40, 2, math.NaN())
	assert.Equal(t, LimitLowerBound, row.Knee.Source)
	k := KneeOfResources([]ResourceRow{row}, computeKnee)
	assert.Equal(t, computeKnee.By, k.By, "a lower bound never sets the knee")
	assert.Equal(t, computeKnee.Value, k.Value)
	al := AtLeastOf([]ResourceRow{row}, computeKnee)
	require.True(t, al.OK)
	assert.Equal(t, BoundKVTransfer, al.By, "reported as at least")
}

// A rising rate that never saturates the link never floors the controller,
// however high it climbs: each new high raises only the lower bound.
func TestKVTransfer_RisingRateNeverRatchetsTheFloor(t *testing.T) {
	points := linkRun(100e9)
	for n := OnsetMinPoints; n <= len(points); n += 7 {
		tr := KVTransferOf(KVTransferInputs{Points: points[:n], Held: points[n-1].BytesPerSecond, Fallback: math.NaN()})
		row := tr.RowAt(points[n-1].Rate*2, 2, math.NaN())
		assert.False(t, KVTransferFloor(row).OK, "at %d points: no floor from a link that never saturated", n)
	}
}

// Loads standing at --max-num-inflight-kv-loads are the engine's stated
// cap, not the link.
func TestTransferPlateau_AtTheInflightCapIsStated(t *testing.T) {
	points := linkRun(1.5e9)
	hi := 0.0
	for _, p := range points {
		hi = max(hi, p.InFlight)
	}
	assert.Equal(t, LimitMeasured, TransferPlateau(points, int(hi*10)).Source, "far under the cap: the link")
	// The engine holds the loads at its cap: they stand there, the bytes
	// flat, and rise no further.
	const capLoads = 20
	for i := range points {
		points[i].InFlight = min(points[i].InFlight, capLoads)
	}
	got := TransferPlateau(points, capLoads)
	assert.Equal(t, LimitStated, got.Source, "standing at the cap")
	assert.InDelta(t, 1.5e9, got.Value, 1)
}

// A plateau needs the loads to stand: the bytes flat with the loads flat
// too (a load that simply stopped growing) is no plateau.
func TestTransferPlateau_NotSeenWithoutStandingLoads(t *testing.T) {
	points := make([]TransferPoint, 0, 40)
	for i := range 40 {
		p := NotReadTransferPoint()
		p.BytesPerSecond = 1e9 * float64(min(i+1, 20)) / 20
		p.InFlight = 0.5 * float64(min(i+1, 20))
		p.Rate = float64(min(i+1, 20))
		points = append(points, p)
	}
	assert.False(t, TransferPlateau(points, 0).seen())
	assert.False(t, TransferPlateau(nil, 0).seen())
}

// Where the node's port counters are read, the transmit wait per byte is
// the congestion onset's cost; the port rate is the stated full.
func TestKVTransfer_PortCountersWhenRead(t *testing.T) {
	points := linkRun(100e9) // the pod's own time per byte never rises
	for i := range points {
		u := points[i].BytesPerSecond / 2e9
		points[i].PortBytesPerSecond = points[i].BytesPerSecond * 1.2
		points[i].PortWaitPerSecond = points[i].PortBytesPerSecond * 1e-6 * (1 + 4*max(0, u-0.5))
	}
	tr := KVTransferOf(KVTransferInputs{Points: points, PortRate: 25e9, Fallback: math.NaN()})
	assert.Equal(t, OnsetCostPortWaitPerByte, tr.OnsetCost)
	require.True(t, tr.Onset.Reached)
	assert.Equal(t, Limit{By: BoundKVTransfer, Value: 25e9, Source: LimitStated}, tr.Full)
	assert.Equal(t, LimitMeasured, tr.Limit.Source)
	assert.InDelta(t, 1e9, tr.Limit.Value, 0.1e9, "half of 2 GB/s, where the wait starts rising")
}

// With no token series the knee still converts through the bytes a request
// moved as read; a what-if mix converts through the bytes a token.
func TestKVTransfer_PerRequest(t *testing.T) {
	points := linkRun(1.5e9)
	for i := range points {
		points[i].TokensPerSecond = math.NaN()
	}
	tr := KVTransferOf(KVTransferInputs{Points: points, Prior: &KVBytesPrior{Bytes: 60e3, Tokens: 1}, Fallback: math.NaN()})
	assert.True(t, math.IsNaN(tr.TokensPerRequest))
	assert.Equal(t, BytesPerTokenEngine, tr.BytesPerToken.Source)
	assert.InDelta(t, 50e6, tr.PerRequest(math.NaN()), 1e-3, "the bytes a request moved")
	assert.InDelta(t, 60e3*2000, tr.PerRequest(2000), 1e-3, "a what-if mix: bytes a token x tokens")

	empty := KVTransferOf(KVTransferInputs{Fallback: math.NaN()})
	row := empty.RowAt(10, 1, math.NaN())
	assert.True(t, math.IsNaN(row.Knee.Value), "nothing read: not seen")
	assert.False(t, empty.Limit.seen())
}
