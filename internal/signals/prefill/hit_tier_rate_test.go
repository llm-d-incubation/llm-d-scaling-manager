package prefill

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tieredLaw is a law with a per-pod tier of ratio times the GPU KV and
// elasticity a, on four pods.
func tieredLaw(ratio, a float64) HitModel {
	m := HitModel{HInf: 0.95, Mu: math.Log(60), Sigma: 1.5, HorizonSeconds: 20, FitCount: 4, K: 1, A: a,
		Tiers: []HitTier{{Ratio: ratio}}}
	m.GPUHit, m.TotalHit, _ = m.HitAt(4, 1)
	return m
}

// The computed tokens a request at another rate: more at a higher rate
// under gaps fixed in seconds, none moved under gaps that move with the
// rate, and 1 at the fit's own rate.
func TestComputedScaleAtRate(t *testing.T) {
	m := tieredLaw(4, 0)
	s, ok := m.ComputedScaleAtRate(4, 1, 1, m.TotalHit)
	require.True(t, ok)
	assert.Equal(t, 1.0, s)
	up, ok := m.ComputedScaleAtRate(4, 1, 2, m.TotalHit)
	require.True(t, ok)
	assert.Greater(t, up, 1.05)
	down, _ := m.ComputedScaleAtRate(4, 1, 0.5, m.TotalHit)
	assert.Less(t, down, 1.0)

	held := tieredLaw(4, 1)
	s, ok = held.ComputedScaleAtRate(4, 1, 2, held.TotalHit)
	require.True(t, ok)
	assert.Equal(t, 1.0, s)

	_, ok = m.ComputedScaleAtRate(4, 1, 0, m.TotalHit)
	assert.False(t, ok)
}

// The elasticity read back from hits the law gives at a = 0.3, and refused
// on too few points or a rate that did not move.
func TestFitHitElasticity_ReadsTheLawBack(t *testing.T) {
	truth := tieredLaw(4, 0.3)
	var pts []RateHit
	for x := 0.5; x <= 2.5; x += 0.25 {
		_, t0, _ := truth.HitAt(4, 1)
		_, t1, _ := truth.HitAt(4, x)
		pts = append(pts, RateHit{RateRatio: x, Hit: hitMove{t0: t0, t1: t1}.move(truth.TotalHit)})
	}
	m := truth
	m.A = 1
	a, ok := FitHitElasticity(m, pts)
	require.True(t, ok)
	assert.InDelta(t, 0.3, a, elasticityGrid/2+1e-9)

	_, ok = FitHitElasticity(m, pts[:MinElasticityPoints-1])
	assert.False(t, ok, "too few points")
	flat := []RateHit{{1, 0.5}, {1.1, 0.5}, {1, 0.5}, {1.05, 0.5}, {1.1, 0.5}}
	_, ok = FitHitElasticity(m, flat)
	assert.False(t, ok, "the rate did not move")
}
