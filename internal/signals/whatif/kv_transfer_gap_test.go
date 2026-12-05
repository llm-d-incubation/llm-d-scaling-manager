package whatif

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// labGapPoints are the decode pod's transfer points the lab P/D tier run
// (tierpd-small, issue 655) left in the series the row was read from: 14
// cycles at 0.02-0.15 r/s with the time per byte flat at 1.4-2.6 s/GB, then
// 3 at the 3.0 r/s step, where the decode was CPU-throttled and the time
// per byte read 14-16 s/GB. Nothing was read between 23 MB/s and 628 MB/s.
// Bytes a second, transfer seconds a second, tokens a second, requests a
// second, loads in flight; as the replay read them.
var labGapPoints = [][5]float64{
	{1.166e7, 0.01595, 79.08, 0.07268, 0.08333},
	{1.166e7, 0.01598, 79.07, 0.07268, 0.08333},
	{2.332e7, 0.03192, 158.2, 0.1454, 0.08333},
	{2.315e7, 0.035, 157, 0.1454, 0.08333},
	{2.023e7, 0.03099, 137.2, 0.1272, 0},
	{1.149e7, 0.01904, 77.91, 0.07268, 0},
	{2.915e6, 0.007596, 19.77, 0.01817, 0},
	{5.829e6, 0.01176, 39.53, 0.03633, 0},
	{8.744e6, 0.01583, 59.3, 0.0545, 0},
	{1.166e7, 0.01987, 79.07, 0.07268, 0},
	{1.749e7, 0.02438, 118.6, 0.109, 0},
	{1.458e7, 0.02022, 98.85, 0.09085, 0},
	{2.041e7, 0.02856, 138.4, 0.1272, 0},
	{2.332e7, 0.03251, 158.2, 0.1454, 0},
	{6.279e8, 9.036, 4317, 2.091, 9.75},
	{6.375e8, 9.905, 4323, 2.236, 10},
	{6.32e8, 9.875, 4286, 2.291, 10.08},
}

func transferPointsOf(rows [][5]float64) []TransferPoint {
	out := make([]TransferPoint, len(rows))
	for i, r := range rows {
		p := NotReadTransferPoint()
		p.BytesPerSecond, p.SecondsPerSecond, p.TokensPerSecond, p.Rate, p.InFlight = r[0], r[1], r[2], r[3], r[4]
		out[i] = p
	}
	return out
}

// Issue 655: the lab's points flat to 23 MB/s and risen only at 628 MB/s
// do not locate the onset. The row is a lower bound, "at least" the most a
// pod carried, and never sets the knee nor floors the controller; on the
// parent the onset read as measured at 23 MB/s and set a decode knee of
// 0.09 r/s on a decode that ran flat to 1.5 r/s.
func TestKVTransfer_ALowerBoundAcrossAGapNeverSetsTheKnee(t *testing.T) {
	tr := KVTransferOf(KVTransferInputs{Points: transferPointsOf(labGapPoints), Held: 1.398e8, PortRate: math.NaN(), Fallback: math.NaN()})
	assert.False(t, tr.Onset.Reached, "risen only past a gap: not located")
	assert.InDelta(t, 2.332e7, tr.Onset.Value, 1, "at least the most read flat")
	assert.False(t, tr.Plateau.seen(), "three points past the gap: no plateau")
	assert.Equal(t, LimitLowerBound, tr.Limit.Source)
	assert.InDelta(t, 6.375e8, tr.Limit.Value, 1, "the most a pod carried")

	row := tr.RowAt(0.4, 1, math.NaN())
	assert.Equal(t, LimitLowerBound, row.Knee.Source, "a lower-bound row")
	decode := Limit{By: BoundOperatingPoint, Value: 1.5, Source: LimitDerived}
	k := KneeOfResources([]ResourceRow{row}, decode)
	require.True(t, k.OK)
	assert.Equal(t, decode, k.Limit, "a lower bound never sets the knee")
	assert.False(t, KVTransferFloor(row).OK, "nor floors the controller")
	al := AtLeastOf([]ResourceRow{row}, decode)
	require.True(t, al.OK)
	assert.Equal(t, BoundKVTransfer, al.By, "it is reported as at least")

	m := tr.Model()
	fk := FleetKneeOf([]ResourceModel{m}, RowsAt([]ResourceModel{m}, 0.4, 1), 1)
	assert.False(t, fk.OK, "the shared knee's fleet minimum reads no firm transfer knee")
}

// The same link measured where it saturates: a plateau read past a gap in
// the use (the low cycles, then only the saturated ones) is measured, and
// sets the knee; the gap demotes only an onset it cannot locate.
func TestKVTransfer_AMeasuredPlateauPastAGapSetsTheKnee(t *testing.T) {
	const capacity = 1.5e9 // full at 30 req/s of 50 MB
	var points []TransferPoint
	for _, p := range linkRun(capacity) {
		if p.BytesPerSecond <= 0.1*capacity || p.BytesPerSecond >= capacity {
			points = append(points, p)
		}
	}
	tr := KVTransferOf(KVTransferInputs{Points: points, PortRate: math.NaN(), Fallback: math.NaN()})
	assert.False(t, tr.Onset.Reached, "the time per byte rose only past the gap")
	require.Equal(t, LimitMeasured, tr.Plateau.Source, "the loads stood while the bytes stopped")
	assert.InDelta(t, capacity, tr.Plateau.Value, 1)
	assert.Equal(t, tr.Plateau, tr.Limit)

	row := tr.RowAt(40, 2, math.NaN())
	assert.Equal(t, LimitMeasured, row.Knee.Source)
	assert.InDelta(t, 30, row.Knee.Value, 1e-6, "the plateau over 50 MB a request")
	k := KneeOfResources([]ResourceRow{row}, computeKnee)
	require.True(t, k.OK)
	assert.Equal(t, BoundKVTransfer, k.By, "a measured plateau sets the knee")
	assert.True(t, KVTransferFloor(row).OK, "and floors the controller")
}
