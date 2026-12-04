package prefill

import (
	"math"
)

// The prefix hit at another rate, for the CPU KV tier's effect on the
// prefill knee (docs/proposals/shared-knee.md, "3. KV storage tier"). A
// full tier has no knee of its own: when it is too small for the working
// set, the faster the fleet writes into it the shorter a block stays, its
// hit falls, and the computed tokens a request rise. The reuse-gap law
// (HitModel) already prices the hit at rateRatio times the fit's fleet rate
// (HitAt): R' grows as rate'^(1-a), so a = 1 (gaps that move with the rate)
// holds the hit, and a = 0 (gaps fixed in seconds, a user's think time)
// lets it fall with every request more. ComputedScaleAtRate reads that
// move as the computed tokens' ratio, and FitHitElasticity reads a from the
// fleet's own readings of the hit at the rates it carried.

// RateHit is one reading of the total prefix hit (1 - computed / whole
// prompt, every tier) at RateRatio times the fit's fleet rate, on the fit's
// prefill count.
type RateHit struct {
	RateRatio, Hit float64
}

// MinElasticityPoints is the fewest readings FitHitElasticity fits a from,
// and MinElasticitySpread the least ratio of the highest rate read to the
// lowest: a rate that did not move says nothing of how the hit moves with
// it. Stated, not measured.
const (
	MinElasticityPoints = 5
	MinElasticitySpread = 1.25
)

// elasticityGrid is the step of the grid FitHitElasticity searches a over,
// in [0, 1].
const elasticityGrid = 0.02

// ComputedScaleAtRate is the computed tokens a request at to times the
// fit's fleet rate on count prefill pods, over those at from times it on the
// same count: (1 - h')/(1 - h), h the hit the caller's prompt was read at,
// at the rate from, and h' its move by the law's total hit between the two rates
// (hitMove.move). 1 where the law holds the hit (a = 1), and where h is not
// in [0, 1); false where the law does not price both rates.
func (m HitModel) ComputedScaleAtRate(count int, from, to, h float64) (float64, bool) {
	_, t0, ok0 := m.HitAt(count, from)
	_, t1, ok1 := m.HitAt(count, to)
	if !ok0 || !ok1 {
		return 0, false
	}
	if !(h >= 0 && h < 1) || !(t0 > 0) || !(t0 < 1) || t1 == t0 {
		return 1, true
	}
	hp := min(max(hitMove{t0: t0, t1: t1}.move(h), 0), math.Nextafter(1, 0))
	return (1 - hp) / (1 - h), true
}

// FitHitElasticity is a, the elasticity of the reuse gaps with the rate,
// read from points on the law's fit count: the a in [0, 1], on a grid of
// elasticityGrid, whose law moves the fit's total hit (m.TotalHit) to the
// hits read at their rates with the least squared error. false with fewer
// than MinElasticityPoints readings, rates that span under
// MinElasticitySpread, or a law that prices none of them. The fit says how
// the hit moves; whether it fell at all is the caller's reading (an onset
// of the miss against the store rate), not this one's.
func FitHitElasticity(m HitModel, points []RateHit) (float64, bool) {
	var ps []RateHit
	lo, hi := math.Inf(1), 0.0
	for _, p := range points {
		if p.RateRatio > 0 && !math.IsInf(p.RateRatio, 0) && p.Hit >= 0 && p.Hit < 1 {
			ps = append(ps, p)
			lo, hi = min(lo, p.RateRatio), max(hi, p.RateRatio)
		}
	}
	if len(ps) < MinElasticityPoints || !(hi >= lo*MinElasticitySpread) {
		return 0, false
	}
	best, bestErr := 0.0, math.Inf(1)
	for i := 0; float64(i)*elasticityGrid <= 1+1e-9; i++ {
		mm := m
		mm.A = min(float64(i)*elasticityGrid, 1)
		_, t0, ok := mm.HitAt(m.FitCount, 1)
		if !ok || !(t0 > 0) || !(t0 < 1) {
			continue
		}
		sse := 0.0
		for _, p := range ps {
			_, t1, ok := mm.HitAt(m.FitCount, p.RateRatio)
			if !ok {
				sse = math.Inf(1)
				break
			}
			d := hitMove{t0: t0, t1: t1}.move(m.TotalHit) - p.Hit
			sse += d * d
		}
		// The lower a on a tie: the hit that falls more, the fewer
		// requests a pod is priced to carry.
		if sse < bestErr {
			best, bestErr = mm.A, sse
		}
	}
	if math.IsInf(bestErr, 1) {
		return 0, false
	}
	return best, true
}
