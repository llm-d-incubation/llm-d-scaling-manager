package prefill

import (
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// V_P from the per-rank request-time law (Cycle.VPRankLaw).
//
// A prefill fleet that never queues for capacity has no source in
// capacity.go but the served peak, a lower bound. The service line
// (serviceline.go) reads the engines' prefill timing without a queue, but
// per row: an LWS group of four engines is one row, its time the engines'
// mean and its occupancy their sum over four, and its minutes are divided
// by processor sharing, which a chunked-prefill engine that serves the
// oldest request first does not do. On production P/D fleets whose prefill
// engines each run one data-parallel rank in their own Pod, the engines
// are independent servers: each rank's mean prefill time T at x computed
// tokens a request, read at under RankLawMaxOccupancy requests in prefill
// on that rank (Little's law, L = r*T), is the request's own time,
//
//	S(x) = s0 + s1*x
//
// fitted by least squares over those rank-minutes, one reading a rank a
// minute (domain.ReplicaMetrics.GroupEngines; a row with no engines is one
// reading of its own, its ranks' mean). No sharing is divided out: a
// quiet rank's T is S, a little over it where a second request overlapped,
// so the law reads a request's time at or over its own, and V_P at or
// under the rank's capacity.
//
// The law is confirmed on the busiest rank-minutes, at RankLawPlateauOccupancy
// requests in prefill or more: there a rank that serves one request at a
// time is busy all the minute, so its request rate times S(x) at its own
// prompt, u = r*S(x), is near one. The median u over at least
// MinRankLawPlateauMinutes such minutes:
//
//   - in [RankLawMinUtilization, RankLawMaxUtilization]: the law is the
//     rank's capacity (VPRankLawConfirmed), measured, not a bound;
//   - above RankLawMaxUtilization: the ranks serve more than the law says
//     (requests batched together, their fixed part shared), so the law is
//     a lower bound (LawBelowPlateau);
//   - under RankLawMinUtilization: busy ranks serve less than the law says,
//     so the law over-reads and is refused (PlateauBelowLaw).
//
// With fewer busy minutes the plateau is not seen: the law is taken,
// unconfirmed, as read (VPRankLawConfirmed false).
//
// A rank's capacity is 1/S(x) requests a second at prompt x, and over a
// prompt mix, since S is linear, 1/E[S] = 1/(s0 + s1*E[x]): the mix is an
// input, the law's two parameters are not moved by it. V_P is a row's, in
// computed tokens a second, at the request-weighted mean computed prompt of
// the rank-minutes kept, I = E[x]:
//
//	V_P = ranks * I / (s0 + s1*I)
//
// with its split (Estimate.VPRequestSeconds): s0 per request on a rank,
// s0/ranks pod-seconds on the row, so the knee prices the law at the asked
// prompt (whatif.Prefill.VPRequestSeconds).
//
// Precedence: the law fills where V_P is refused for want of a queue
// (NoPrefillCapacity) or is a lower bound at or under the law's at the
// bound's own prompt (rankLaw.at): the true V_P is at or above that bound,
// and the law reads at or above it. A V_P that is not a bound stands (busy
// minutes of single-rank pods), and so does a lower bound above the law's,
// which then reads under the rank's capacity. The law is read beside V_P
// either way (Estimate.VPRankLaw).
//
// Nothing here names a model, an engine flag or a fleet: s0, s1 and the
// plateau are read from the engines' own prefill timing.

// SourceRankLaw is V_P from the per-rank request-time law (ranklaw.go).
const SourceRankLaw Source = "rank-law"

// RankLawMaxOccupancy is the most requests in prefill on a rank, over a
// minute, at which its prefill time is read as one request's own time.
const RankLawMaxOccupancy = 0.5

// RankLawPlateauOccupancy is the least requests in prefill on a rank, over
// a minute, at which the rank is read as busy for the plateau.
const RankLawPlateauOccupancy = 1.5

// MinRankLawPlateauMinutes is the fewest busy rank-minutes the plateau is
// read from.
const MinRankLawPlateauMinutes = 20

// RankLawMinUtilization and RankLawMaxUtilization bound the busy minutes'
// median r*S(x) at which the law is the rank's capacity.
const (
	RankLawMinUtilization = 0.80
	RankLawMaxUtilization = 1.25
)

// maxRankSamples bounds a rank's readings whatever the cycle interval: six
// hours at one a minute, as maxSamples.
const maxRankSamples = maxSamples

// PlateauBelowLaw is a law whose busy rank-minutes serve under
// RankLawMinUtilization of it: it over-reads the ranks' capacity.
const PlateauBelowLaw Refusal = "PlateauBelowLaw"

// LawBelowPlateau is a V_P from the law whose busy rank-minutes serve over
// RankLawMaxUtilization of it: the ranks' capacity is above it.
const LawBelowPlateau BoundReason = "LawBelowPlateau"

// rankSample is one minute of one engine rank.
type rankSample struct {
	at time.Time
	// x is the computed tokens a request, t the mean prefill time, rate the
	// requests a second on the rank, occ the requests in prefill (rate*t).
	x, t, rate, occ float64
	// rowRanks is the ranks of the row the reading came from.
	rowRanks int
}

// rankState is what one key keeps of one engine rank.
type rankState struct {
	samples  []rankSample
	lastSeen time.Time
}

// add folds s into the rank's readings as podState.add does.
func (rs *rankState) add(s rankSample) {
	if n := len(rs.samples); n > 0 && s.at.Sub(rs.samples[n-1].at) < SampleSpacing {
		s.at = rs.samples[n-1].at
		rs.samples[n-1] = s
		return
	}
	rs.samples = append(rs.samples, s)
	if len(rs.samples) > maxRankSamples {
		rs.samples = slices.Delete(rs.samples, 0, len(rs.samples)-maxRankSamples)
	}
}

// rankReading is one engine rank's prefill timing of a minute.
type rankReading struct {
	name             string
	ranks            int
	rate, t, compute float64
}

// rankReadings is the row's engine ranks' readings: one per engine of an
// LWS group whose Pods each run one (domain.ReplicaMetrics.GroupEngines),
// else the row itself, its ranks' mean. A reading needs a request rate, a
// prefill time and a computed-token rate above zero; SGLang has none.
func rankReadings(rm domain.ReplicaMetrics, sglang bool) []rankReading {
	if sglang {
		return nil
	}
	ok := func(rate, t, compute float64, rateKnown, tKnown, computeKnown bool) bool {
		return rateKnown && tKnown && computeKnown && finitePositive(rate) && finitePositive(t) && finitePositive(compute)
	}
	if len(rm.GroupEngines) == 0 {
		if !ok(rm.RequestRate, rm.AvgPrefillTime, rm.PrefillComputedTokenRate,
			rm.RequestRateKnown, rm.AvgPrefillTimeKnown, rm.PrefillComputedTokenRateKnown) {
			return nil
		}
		return []rankReading{{name: rm.PodName, ranks: rm.Ranks(), rate: rm.RequestRate, t: rm.AvgPrefillTime, compute: rm.PrefillComputedTokenRate}}
	}
	out := make([]rankReading, 0, len(rm.GroupEngines))
	for _, e := range rm.GroupEngines {
		if e.PodName == "" || !ok(e.RequestRate, e.AvgPrefillTime, e.PrefillComputedTokenRate,
			e.RequestRateKnown, e.AvgPrefillTimeKnown, e.PrefillComputedTokenRateKnown) {
			continue
		}
		out = append(out, rankReading{name: e.PodName, ranks: max(e.EngineRanks, 1), rate: e.RequestRate,
			t: e.AvgPrefillTime, compute: e.PrefillComputedTokenRate})
	}
	return out
}

// noteRanks keeps the row's rank readings at now (Cycle.VPRankLaw).
func (ks *keyState) noteRanks(rm domain.ReplicaMetrics, sglang bool, now time.Time) {
	for _, r := range rankReadings(rm, sglang) {
		if ks.ranks == nil {
			ks.ranks = map[string]*rankState{}
		}
		rs := ks.ranks[r.name]
		if rs == nil {
			rs = &rankState{}
			ks.ranks[r.name] = rs
		}
		rs.lastSeen = now
		perRank := r.rate / float64(r.ranks)
		rs.add(rankSample{at: now, x: r.compute / r.rate, t: r.t, rate: perRank, occ: perRank * r.t, rowRanks: rm.Ranks()})
	}
}

// pruneRanks forgets the rank readings older than Retention, and the ranks
// with none for as long.
func (ks *keyState) pruneRanks(now time.Time) {
	cutoff := now.Add(-Retention)
	for name, rs := range ks.ranks {
		if rs.lastSeen.Before(cutoff) {
			delete(ks.ranks, name)
			continue
		}
		rs.samples = slices.DeleteFunc(rs.samples, func(s rankSample) bool { return s.at.Before(cutoff) })
	}
}

// rankLaw is the law's reading of a key.
type rankLaw struct {
	// s0 and s1 are the law's intercept, seconds, and slope, seconds a
	// computed token on one rank; prompt the request-weighted mean computed
	// prompt of the rank-minutes kept, vp the row's V_P at it (the rule
	// above) over ranks.
	s0, slope, prompt, vp float64
	ranks                 int
	// minutes is the low-load rank-minutes fitted; busy the busy ones read
	// for the plateau, and util their median r*S(x).
	minutes, busy int
	util          float64
	confirmed     bool
	lowerBound    bool
	// lo and hi are the 10th and 90th percentiles of the computed prompts
	// of the rank-minutes kept.
	lo, hi float64
}

// fitRankLaw fits the key's law by the rule above; the refusal is "" when
// it is read. It returns the law as far as it was read, refused or not.
func fitRankLaw(ks *keyState) (rankLaw, Refusal) {
	n := 0
	for _, rs := range ks.ranks {
		n += len(rs.samples)
	}
	var xs, ts []float64
	all := make([]float64, 0, n)
	var weighted, weight float64
	var busy []rankSample
	ranks := 0
	for _, name := range ks.rankNames() {
		for _, s := range ks.ranks[name].samples {
			all = append(all, s.x)
			weighted += s.rate * s.x
			weight += s.rate
			if ranks == 0 || s.rowRanks < ranks {
				ranks = s.rowRanks
			}
			switch {
			case s.occ < RankLawMaxOccupancy:
				xs = append(xs, s.x)
				ts = append(ts, s.t)
			case s.occ >= RankLawPlateauOccupancy:
				busy = append(busy, s)
			}
		}
	}
	law := rankLaw{minutes: len(xs), busy: len(busy), ranks: max(ranks, 1)}
	if law.minutes < MinTimingMinutes {
		return law, TooFewLowLoadMinutes
	}
	sorted := slices.Sorted(slices.Values(xs))
	if lo, hi := percentileSorted(sorted, timingPercentile), percentileSorted(sorted, 1-timingPercentile); !(hi >= MinPromptSpread*lo) {
		return law, NoPromptSpread
	}
	intercept, slope := ols(xs, ts)
	switch {
	case !(slope > 0) || !isFinite(slope):
		return law, NonPositiveSlope
	case !(intercept >= 0) || !isFinite(intercept):
		return law, NonPositiveIntercept
	case !(olsSlopeSE(xs, ts, intercept, slope) <= MaxVPLineSlopeRelSE*slope):
		return law, SlopeUncertain
	}
	law.s0, law.slope = intercept, slope
	allSorted := slices.Sorted(slices.Values(all))
	law.lo, law.hi = percentileSorted(allSorted, timingPercentile), percentileSorted(allSorted, 1-timingPercentile)
	law.prompt = weighted / weight
	law.vp = float64(law.ranks) * law.prompt / (intercept + slope*law.prompt)
	if law.busy >= MinRankLawPlateauMinutes {
		us := make([]float64, len(busy))
		for i, s := range busy {
			us[i] = s.rate * (intercept + slope*s.x)
		}
		law.util = median(us)
		switch {
		case !(law.util >= RankLawMinUtilization):
			return law, PlateauBelowLaw
		case law.util > RankLawMaxUtilization:
			law.lowerBound = true
		default:
			law.confirmed = true
		}
	}
	if !finitePositive(law.vp) {
		return law, NonPositiveSlope
	}
	return law, ""
}

// rankLawFill reads the law, records it on est, and sets V_P from it where
// V_P is refused for want of a queue or is a lower bound at or under the
// law's (the rule above).
func (est *Estimate) rankLawFill(ks *keyState) {
	law, refused := fitRankLaw(ks)
	est.VPRankLawMinutes, est.VPRankLawBusyMinutes, est.VPRankLawRefused = law.minutes, law.busy, refused
	if refused != "" {
		return
	}
	est.VPRankLaw, est.VPRankLawS0, est.VPRankLawSlope = law.vp, law.s0, law.slope
	est.VPRankLawUtilization, est.VPRankLawConfirmed = law.util, law.confirmed
	switch {
	case est.VPRefused == NoPrefillCapacity:
	case est.VPRefused == "" && est.VPLowerBound && est.VP <= law.at(est.VPPromptTokens):
	default:
		return
	}
	est.VP, est.VPSource, est.VPRefused, est.VPSamples = law.vp, SourceRankLaw, "", law.minutes
	est.VPLowerBound, est.VPLowerBoundReason, est.VPFlooredAtServed = law.lowerBound, "", false
	if law.lowerBound {
		est.VPLowerBoundReason = LawBelowPlateau
	}
	// Read now, not from an earlier peak in the window (capacity.go).
	est.VPLearnedAt = time.Time{}
	est.VPPromptTokens, est.VPPromptLow, est.VPPromptHigh = law.prompt, law.lo, law.hi
	est.VPWholePromptTokens, est.VPPromptHitRate = ks.meanWholeAll()
	// s0 a request on a rank is s0/ranks pod-seconds on the row; the knee
	// prices the law at the asked prompt (whatif.Prefill.VPRequestSeconds).
	est.VPRequestSeconds = law.s0 / float64(law.ranks)
}

// at is the law's V_P of a row at prompt computed tokens a request, ranks *
// prompt / S(prompt); at the law's own prompt where prompt is not read (a
// bound that records none). A lower bound read at one prompt is compared
// with the law at that prompt: in tokens a second the law rises with the
// prompt, so a bound read on long prompts is not above the law for it.
func (law rankLaw) at(prompt float64) float64 {
	if !finitePositive(prompt) {
		return law.vp
	}
	return float64(law.ranks) * prompt / (law.s0 + law.slope*prompt)
}

// meanWholeAll is meanWhole over every row minute kept that read a prompt.
func (ks *keyState) meanWholeAll() (whole, hit float64) {
	var minutes []sample
	for _, name := range ks.podNames() {
		for _, s := range ks.pods[name].samples {
			if s.prompt > 0 {
				minutes = append(minutes, s)
			}
		}
	}
	return meanWhole(minutes)
}

// rankNames is the key's ranks, sorted, so the fit reads them in one order.
func (ks *keyState) rankNames() []string {
	names := make([]string, 0, len(ks.ranks))
	for n := range ks.ranks {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}
