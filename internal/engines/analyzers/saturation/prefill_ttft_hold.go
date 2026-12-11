package saturation

import (
	"cmp"
	"math"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/aggregation"
)

// The measured-point hold on a prefill scale-down under a TTFT objective.
//
// Prefill is sized on throughput: the floor orders lambda / mu replicas and
// the composite runs them at up to the scale-up threshold, and the resident KV
// a P/D prefill holds is a few percent of k1. Neither reads the time to first
// token. A prefill replica is a processor-sharing server: the time a prompt
// spends in it grows as 1 / (1 - rho) of its busy share rho, so a fleet run
// at the scale-up threshold of mu serves the same throughput with each
// prompt in the engine several times longer, and the TTFT tail the policy
// states is broken while every throughput figure reads fine. Replayed on a
// recorded P/D window that met a p90 TTFT target at its running prefill count,
// the controller asked for less than half of it on most cycles, on the floor
// alone; at that count the busiest rank would have run at over 90 %.
//
// What the controller does measure is the operating point: the router's TTFT
// histogram at the running count, and on each prefill replica its request
// rate, its time in the engine and its ranks. So a scale-down is priced from
// there and only from there: at n replicas the same arrivals put each rank at
// rho(n) = rho0 * n0 / n, and the measured TTFT at the objective's percentile
// moves by the prefill time's change at that percentile,
//
//	T(n) = T0 + k * P0 * ((1 - rho0) / (1 - rho(n)) - 1),   k = -ln(1 - q),
//
// with P0 the rate-weighted mean time in the engine and k the quantile q of an
// exponential response (2.30 at p90), the tail a processor-sharing server
// gives a job of mean size. A mean objective (config.SLOObjective.Mean) is
// held the same way at its mean: T0 the router's mean TTFT, its histogram's
// sum over its count, and k = 1, the mean of that exponential. The hold is the smallest n at or under n0 whose
// T(n) meets the target, and n0 itself where the measured TTFT already misses
// it: the floor and occupancy may still order more, the hold only keeps the
// role from shrinking below it.
//
// Under the count it held last cycle (none on the first), a count must meet
// the target with the policy's own margin, scaleDown / scaleUp of it (0.82 at
// 0.70 / 0.85): the band the composite keeps a count in, read on the TTFT.
// At or over it the target alone holds. Without the band the hold followed
// the measurement's noise: replayed on a recorded P/D hour at a 3.1 s p90
// target, T(2) read 3.01 to 3.09 s from one cycle to the next and the hold
// moved between 2 and 3 on it, under the planner's minimum of 3, on a count
// priced 0.3 to 3 % inside the target. A count once held is left only when
// its T misses the target, or when a lower one clears the margin.
//
// Nothing is held without a TTFT objective, a router TTFT histogram, or a
// prefill row with its rate, time and ranks: the
// figures stand as before. It never orders a replica the running fleet does
// not have, so it cannot overshoot; and it moves with the measurement each
// cycle, so a fleet scaled down to the hold re-anchors there.

// prefillTTFTMemo is the count a model's TTFT hold held prefill at last
// cycle, and when (SaturationAnalyzer.prefillTTFTHeld).
type prefillTTFTMemo struct {
	n    int
	seen time.Time
}

// lastPrefillTTFTHold is the count the model's TTFT hold held prefill at last
// cycle; 0 for none.
func (a *SaturationAnalyzer) lastPrefillTTFTHold(namespace, modelID string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.prefillTTFTHeld[namespace+"|"+modelID].n
}

// notePrefillTTFTHold remembers n as the count the model's TTFT hold held
// prefill at this cycle.
func (a *SaturationAnalyzer) notePrefillTTFTHold(namespace, modelID string, n int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.prefillTTFTHeld[namespace+"|"+modelID] = prefillTTFTMemo{n: n, seen: a.now()}
}

// prefillHold is the hold priced for one cycle: n replicas, from what.
type prefillHold struct {
	n, running       int
	measured, target float64
	busy, inEngine   float64
	at               float64
}

// prefillTTFTHold prices the hold on in's prefill rows (rolesByVariant names
// the roles) against cfg's TTFT objective; last is the count it held last
// cycle (0 for none), under which a count needs the policy's margin. ok is
// false where nothing is held.
func prefillTTFTHold(in domain.AnalyzerInput, cfg *config.ScalingPolicy, rolesByVariant map[string]string, last int) (prefillHold, bool) {
	if cfg == nil || cfg.SLO == nil || cfg.SLO.TTFT == nil || in.RouterLatency == nil {
		return prefillHold{}, false
	}
	target := cfg.SLO.TTFT.Target.Seconds()
	if !finitePositive(target) {
		return prefillHold{}, false
	}
	measured, k, ok := holdMeasured(in.RouterLatency, cfg.SLO)
	if !ok {
		return prefillHold{}, false
	}
	var rate, work, ranks float64
	running := 0
	for _, rm := range in.ReplicaMetrics {
		if domain.CanonicalRole(rolesByVariant[rm.VariantName]) != domain.RolePrefill || !rm.Ready {
			continue
		}
		t := rm.AvgServiceTime
		if rm.AvgPrefillTimeKnown && finitePositive(rm.AvgPrefillTime) {
			t = rm.AvgPrefillTime
		}
		if !finitePositive(rm.RequestRate) || !finitePositive(t) {
			continue
		}
		running++
		rate += rm.RequestRate
		work += rm.RequestRate * t
		ranks += float64(rm.Ranks())
	}
	if running == 0 || !(ranks > 0) {
		return prefillHold{}, false
	}
	busy, inEngine := work/ranks, work/rate
	h := prefillHold{n: running, running: running, measured: measured, target: target, busy: busy, inEngine: inEngine, at: measured}
	if !(busy < 1) || measured > target {
		// Saturated, or missing already: no shrink.
		return h, true
	}
	from := min(last, running)
	margin := releaseMargin(cfg)
	for n := 1; n < running; n++ {
		rho := busy * float64(running) / float64(n)
		if !(rho < 1) {
			continue
		}
		limit := target
		if n < from {
			limit = target * margin
		}
		if t := measured + k*inEngine*((1-busy)/(1-rho)-1); t <= limit {
			h.n, h.at = n, t
			break
		}
	}
	return h, true
}

// holdMeasured is the router's TTFT at slo's TTFT statistic and the factor
// k of the exponential tail at it: at a percentile q, the histogram's q
// quantile and -ln(1 - q); at a mean, the sum over the count and 1. ok is
// false where the statistic is not read.
func holdMeasured(rl *domain.RouterLatency, slo *config.SLOPolicy) (measured, k float64, ok bool) {
	if slo.TTFTMean() {
		if !(rl.TTFTCountRate > 0) {
			return 0, 0, false
		}
		m := rl.TTFTSumRate / rl.TTFTCountRate
		return m, 1, finitePositive(m)
	}
	q := float64(slo.TTFTPercentile()) / 100
	if !(q > 0 && q < 1) {
		return 0, 0, false
	}
	m, ok := bucketQuantile(rl.TTFTBuckets, q)
	return m, -math.Log(1 - q), ok
}

// releaseMargin is the share of the TTFT target a count under the one held
// must meet: the policy's scale-down boundary over its scale-up threshold
// (saturation's), 1 where they do not make a ratio under 1.
func releaseMargin(cfg *config.ScalingPolicy) float64 {
	up, down := cfg.AnalyzerThresholds(domain.SaturationAnalyzerName)
	if m := down / up; m > 0 && m < 1 {
		return m
	}
	return 1
}

// bucketQuantile is the q-quantile of a cumulative latency histogram, by
// linear interpolation inside its bucket as histogram_quantile takes it, the
// buckets repaired to be monotone. ok is false with no +Inf bucket, no
// request, or a quantile in the +Inf bucket.
func bucketQuantile(in []domain.LatencyBucket, q float64) (float64, bool) {
	bs := make([]domain.LatencyBucket, 0, len(in))
	for _, b := range in {
		if math.IsNaN(b.UpperBound) || !(b.Rate >= 0) || math.IsInf(b.Rate, 0) {
			continue
		}
		bs = append(bs, b)
	}
	slices.SortFunc(bs, func(x, y domain.LatencyBucket) int { return cmp.Compare(x.UpperBound, y.UpperBound) })
	if len(bs) == 0 || !math.IsInf(bs[len(bs)-1].UpperBound, 1) {
		return 0, false
	}
	for i := 1; i < len(bs); i++ {
		bs[i].Rate = max(bs[i].Rate, bs[i-1].Rate)
	}
	total := bs[len(bs)-1].Rate
	if !(total > 0) {
		return 0, false
	}
	rank := q * total
	lower, below := 0.0, 0.0
	for _, b := range bs {
		if b.Rate < rank {
			lower, below = b.UpperBound, b.Rate
			continue
		}
		if math.IsInf(b.UpperBound, 1) {
			return 0, false
		}
		if b.Rate == below {
			return b.UpperBound, true
		}
		return lower + (b.UpperBound-lower)*(rank-below)/(b.Rate-below), true
	}
	return 0, false
}

// holdPrefillAtTTFT raises the prefill role's demand so the composite does
// not release it below h.n replicas: to the scale-down boundary's share of
// h.n - 1/2 replicas' supply, which h.n replicas hold under the boundary and
// h.n - 1 do not. It returns how much the model-level total moves, 0 where
// the demand already holds that many.
func holdPrefillAtTTFT(roleDemand map[string]float64, variants []domain.VariantCapacity, scaleDown float64, h prefillHold) float64 {
	if roleDemand == nil || !(scaleDown > 0) || h.n < 1 {
		return 0
	}
	demand, ok := roleDemand[domain.RolePrefill]
	if !ok {
		return 0
	}
	rc, ok := aggregation.AggregateByRole(variants)[domain.RolePrefill]
	replicas := 0
	for _, vc := range variants {
		if domain.CanonicalRole(vc.Role) == domain.RolePrefill {
			replicas += vc.ReplicaCount
		}
	}
	if !ok || !(rc.TotalSupply > 0) || replicas < 1 {
		return 0
	}
	floorTo := scaleDown * rc.TotalSupply / float64(replicas) * (float64(h.n) - 0.5)
	if demand >= floorTo {
		return 0
	}
	roleDemand[domain.RolePrefill] = floorTo
	raiseVariantsToRoles(variants, map[string]float64{domain.RolePrefill: floorTo})
	return floorTo - demand
}
