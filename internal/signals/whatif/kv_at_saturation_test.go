package whatif

import (
	"math"
	"slices"
	"testing"
)

// A measured k2 under the band top's sequences sets the knee and is named;
// one above every other limit moves nothing; none is the knee as before.
func TestSlotLimits_MeasuredK2(t *testing.T) {
	d := olsSweep()
	d.ReplicaCap = 1 << 20
	base := KneeRate(d).(Answer)
	top := math.Floor(d.Band.Hi * d.CapacityTokens / d.KVPerRequest)

	d.SaturatedKV = 0.5 * top * d.KVPerRequest
	under, ok := KneeRate(d).(Answer)
	if !ok {
		t.Fatal("refused")
	}
	if !slices.Equal(under.Basis.BoundBy, []Bound{BoundKVAtSaturation}) {
		t.Errorf("bound %v, want kv at saturation", under.Basis.BoundBy)
	}
	if !(under.Value < base.Value) {
		t.Errorf("knee %g with k2 at half the band top, want under %g", under.Value, base.Value)
	}
	if got := d.full().slots; got != math.Floor(0.5*top) {
		t.Errorf("slots %g, want %g", got, math.Floor(0.5*top))
	}

	d.SaturatedKV = 2 * top * d.KVPerRequest
	over := KneeRate(d).(Answer)
	if over.Value != base.Value || !slices.Equal(over.Basis.BoundBy, base.Basis.BoundBy) {
		t.Errorf("k2 above the band top moved the knee: %g by %v, want %g by %v", over.Value, over.Basis.BoundBy,
			base.Value, base.Basis.BoundBy)
	}

	for _, bad := range []float64{math.NaN(), math.Inf(1), -1} {
		d.SaturatedKV = bad
		if got := KneeRate(d).(Answer); got.Value != base.Value {
			t.Errorf("k2 %g moved the knee to %g", bad, got.Value)
		}
	}
}

// The batch cap and the band top keep a tie with a measured k2: each is
// given before it, so it names the knee only where it is lower than both.
func TestSlotLimits_MeasuredK2Tie(t *testing.T) {
	d := olsSweep()
	top := math.Floor(d.Band.Hi * d.CapacityTokens / d.KVPerRequest)
	d.ReplicaCap = int64(top)
	d.SaturatedKV = (top + 0.5) * d.KVPerRequest
	m := d.slotLimits()
	if m.By != BoundBatchCap || !slices.Equal(m.BoundBy, []Bound{BoundBatchCap, BoundBandTop, BoundKVAtSaturation}) {
		t.Errorf("tie %v named %v, want the batch cap first, then the band top and the k2", m.By, m.BoundBy)
	}
}
