package collector

import (
	"math"
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The client's TTFT behind a coordinator (registration/router_layout.go).
// A coordinated request makes two calls: the prefill phase, a non-streaming
// call for one token that returns when the prefill and its KV are ready, and
// the decode phase, the streamed call whose first token the client waits
// for. The decode-phase EPP's TTFT starts when the prefill phase has ended,
// so where the coordinator exports no TTFT of its own the router's TTFT read
// low by the whole prefill phase. The collector reads the client's TTFT as
//
//	TTFT = prefill phase + coordinator overhead + decode-phase TTFT
//
// with the prefill phase the prefill-phase EPPs' request duration and the
// overhead the coordinator's time outside every EPP (its own work, its
// render call, the gateway hops). The mean is the sum of the three means.
// The histogram is the distribution of the sum, the two phases taken as
// independent and the overhead as a constant at its mean: the decode
// phase's CDF convolved with the prefill phase's law, each prefill bucket's
// mass spread evenly over the bucket, the decode CDF linear inside its
// buckets. Mass in the prefill phase's +Inf bucket is placed past every
// bound, so the combined histogram never reads a request as faster than it
// may have been.

// phaseSubsamples is how many points each prefill bucket's mass is spread
// over.
const phaseSubsamples = 16

// ttftSourceOf is the source the router's TTFT histogram was read from for
// modelID: TTFTSourceCoordinator where its series carry the coordinator's
// label, "" otherwise.
func ttftSourceOf(result *source.MetricResult, modelID string) string {
	for _, v := range modelValues(result, modelID) {
		if v.Labels[registration.TTFTSourceLabel] == domain.TTFTSourceCoordinator {
			return domain.TTFTSourceCoordinator
		}
	}
	return ""
}

// coordinatorOverheadOf is the coordinator's mean time outside the EPPs for
// modelID, seconds, held at 0 from below (a read under 0 is the two clocks'
// noise); ok false where the query returned none for the model.
func coordinatorOverheadOf(result *source.MetricResult, modelID string) (float64, bool) {
	var sum float64
	n := 0
	for _, v := range finiteValues(result) {
		if eppSeriesModel(v.Labels) == modelID {
			sum += v.Value
			n++
		}
	}
	if n != 1 {
		return 0, false
	}
	return max(sum, 0), true
}

// combineTTFTPhases sets out's TTFT to the client's where the coordinator
// fronts modelID and exports no TTFT of its own, and says where the TTFT was
// read (RouterLatency.TTFTSource). out already holds the router's TTFT as
// read: the coordinator's, or the decode-phase EPPs'. A single-EPP layout
// returns nothing from the phase queries and is left as it was.
func combineTTFTPhases(out *domain.RouterLatency, results map[string]*source.MetricResult, modelID string) {
	if ttftSourceOf(results[registration.QuerySLORouterTTFTBuckets], modelID) == domain.TTFTSourceCoordinator {
		out.TTFTSource = domain.TTFTSourceCoordinator
		return
	}
	overhead, overheadOK := coordinatorOverheadOf(results[registration.QuerySLORouterCoordinatorOverhead], modelID)
	prefill := routerBuckets(results[registration.QuerySLORouterPrefillPhaseBuckets], modelID)
	pSum, pCount := routerMeanRates(results[registration.QuerySLORouterPrefillPhaseSum],
		results[registration.QuerySLORouterPrefillPhaseCount], modelID)
	if len(prefill) == 0 || len(out.TTFTBuckets) == 0 {
		// No prefill phase of its own: a coordinator in front of one EPP
		// serving both phases reads the decode phase alone, and says so; no
		// coordinator is the router's TTFT, as before.
		if overheadOK && len(out.TTFTBuckets) > 0 {
			out.TTFTSource = domain.TTFTSourceDecodePhase
			out.CoordinatorOverhead, out.CoordinatorOverheadKnown = overhead, true
		}
		return
	}
	combined := CombinePhaseBuckets(prefill, out.TTFTBuckets, overhead)
	if combined == nil {
		return
	}
	out.TTFTSource = domain.TTFTSourceCombinedPhases
	out.PrefillPhaseBuckets, out.PrefillPhaseSumRate, out.PrefillPhaseCountRate = prefill, pSum, pCount
	out.DecodePhaseTTFTBuckets, out.DecodePhaseTTFTSumRate, out.DecodePhaseTTFTCountRate =
		out.TTFTBuckets, out.TTFTSumRate, out.TTFTCountRate
	out.CoordinatorOverhead, out.CoordinatorOverheadKnown = overhead, overheadOK
	out.TTFTBuckets = combined
	// The mean is the three means' sum over the decode phase's requests, the
	// streamed ones the TTFT counts. Without the prefill phase's mean, or the
	// decode phase's, there is no mean: the pair reads as absent, as a
	// failed _sum query does.
	if out.TTFTCountRate > 0 && pCount > 0 {
		mean := out.TTFTSumRate/out.TTFTCountRate + pSum/pCount + overhead
		out.TTFTSumRate = mean * out.TTFTCountRate
	} else {
		out.TTFTSumRate, out.TTFTCountRate = 0, 0
	}
}

// CombinePhaseBuckets is the cumulative histogram of prefill + shift +
// decode, at the union of the two histograms' finite bounds and +Inf, in
// decode's rates (its requests): the phases taken as independent, shift
// seconds added to every request. Each prefill bucket's mass is spread
// evenly over the bucket, its +Inf bucket's past every bound; the decode
// CDF is linear inside each bucket and flat past its last finite bound. Nil
// where either histogram holds no requests.
func CombinePhaseBuckets(prefill, decode []domain.LatencyBucket, shift float64) []domain.LatencyBucket {
	pTotal, dTotal := totalOf(prefill), totalOf(decode)
	if !(pTotal > 0) || !(dTotal > 0) {
		return nil
	}
	dCDF := func(t float64) float64 {
		if !(t > 0) {
			return 0
		}
		lo, prev := 0.0, 0.0
		for _, b := range decode {
			if math.IsInf(b.UpperBound, 1) {
				break
			}
			if t <= b.UpperBound {
				w := b.UpperBound - lo
				if !(w > 0) {
					return b.Rate / dTotal
				}
				return (prev + (b.Rate-prev)*(t-lo)/w) / dTotal
			}
			lo, prev = b.UpperBound, b.Rate
		}
		return prev / dTotal
	}
	type point struct{ x, w float64 }
	var points []point
	lo, prev := 0.0, 0.0
	for _, b := range prefill {
		if math.IsInf(b.UpperBound, 1) {
			break
		}
		if m := (b.Rate - prev) / pTotal; m > 0 {
			for k := range phaseSubsamples {
				x := lo + (float64(k)+0.5)/phaseSubsamples*(b.UpperBound-lo)
				points = append(points, point{x: x, w: m / phaseSubsamples})
			}
		}
		lo, prev = b.UpperBound, b.Rate
	}
	var bounds []float64
	for _, h := range [][]domain.LatencyBucket{prefill, decode} {
		for _, b := range h {
			if !math.IsInf(b.UpperBound, 1) {
				bounds = append(bounds, b.UpperBound)
			}
		}
	}
	slices.Sort(bounds)
	bounds = slices.Compact(bounds)
	out := make([]domain.LatencyBucket, 0, len(bounds)+1)
	for _, t := range bounds {
		var f float64
		for _, p := range points {
			f += p.w * dCDF(t-shift-p.x)
		}
		out = append(out, domain.LatencyBucket{UpperBound: t, Rate: min(f, 1) * dTotal})
	}
	return append(out, domain.LatencyBucket{UpperBound: math.Inf(1), Rate: dTotal})
}

// totalOf is a cumulative histogram's +Inf rate, 0 without one.
func totalOf(h []domain.LatencyBucket) float64 {
	for _, b := range h {
		if math.IsInf(b.UpperBound, 1) {
			return b.Rate
		}
	}
	return 0
}
