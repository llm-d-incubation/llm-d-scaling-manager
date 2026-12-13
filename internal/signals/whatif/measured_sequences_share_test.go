package whatif

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shareDecode is the evening decode (eveningDecode) at ten replicas with a
// prefill share beside its steps, as an aggregated replica computes its
// prompts: 2,000 tokens a request at 10 us a token, 12% of a replica's time
// at 6 r/s on it.
func shareDecode() Decode {
	d := eveningDecode(10)
	d.Prefill = PrefillShare{SecPerToken: 1e-5, TokensPerRequest: 2000}
	return d
}

// shareCeiling is the rate C, bisected here, at which d's replicas, their
// steps stretched at C's own share, run the measured ceiling's sequences.
func shareCeiling(t *testing.T, d Decode) float64 {
	t.Helper()
	at := func(r float64) float64 {
		ck, _, ok := d.atRate(r).ceilingKnee()
		require.True(t, ok, "no ceiling at %g r/s", r)
		return ck
	}
	lo, hi := 0.0, at(0)
	for range 200 {
		mid := (lo + hi) / 2
		if at(mid) > mid {
			lo = mid
		} else {
			hi = mid
		}
	}
	require.Greater(t, lo, 0.0)
	return lo
}

// The share paths hold the measured ceiling as the plain ones do. At the
// default headroom the operating point is held at the ceiling's rate with
// the share, carried and named BoundMeasuredSequences, never refused as
// past it; the rate a loose target allows stops there too, named so. A
// rate asked past it is refused Saturated. With no ceiling the operating
// point is headroom times the share's knee, far past it.
func TestMeasuredSequences_TheSharePathsHoldTheCeiling(t *testing.T) {
	d := shareDecode()
	ck := shareCeiling(t, d)
	plain := eveningDecode(10)
	assert.Less(t, ck, eveningCeiling, "the share stretches the steps: fewer requests carry the ceiling's sequences")

	slo := SLOAtReplicas(d, ReplicasQuery{Headroom: 0.85})
	op, ok := slo.Rate.(Answer)
	require.True(t, ok, "the operating point is refused past the ceiling: %+v", slo.Rate)
	assert.InDelta(t, ck, op.Value, 1e-6*ck)
	assert.Equal(t, []Bound{BoundMeasuredSequences}, op.Basis.BoundBy)
	m, ok := slo.MeanTPOT.(Answer)
	require.True(t, ok)
	assert.NotContains(t, m.Flags, RefusedReason(Saturated))

	r, ok := RateForTPOT(d, RateQuery{Target: TPOTTarget{Seconds: 0.020}, Headroom: 0.85}).(Answer)
	require.True(t, ok)
	assert.LessOrEqual(t, r.Value, ck*(1+1e-6))
	assert.Equal(t, []Bound{BoundMeasuredSequences}, r.Basis.BoundBy)

	assert.True(t, PastKnee(SLOAtReplicas(d, ReplicasQuery{Rate: 1.5 * ck}).Rate), "a rate past the ceiling is carried")

	// The control: no ceiling.
	d.Measured, plain.Measured = MeasuredSequences{}, MeasuredSequences{}
	free, ok := SLOAtReplicas(d, ReplicasQuery{Headroom: 0.85}).Rate.(Answer)
	require.True(t, ok)
	assert.Greater(t, free.Value, 2*ck)
}
