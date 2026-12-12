package whatifapi

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// A day plan asked to keep its sizing (DayPlanRequest.KeepSizing) prices any
// replica count again at one of its buckets, with the group that sized the
// bucket: its sizer, knobs and experimental models at the bucket's shape
// (PriceAt). It is how a test prices a count that the plan, or the
// controller replayed over the same recording, produced, through the same
// forward models the plan sized with.

// Rates a count is priced at by PriceAt.
const (
	// PriceAtSized is the rate the bucket was sized for (DayBucket.SizedRate).
	PriceAtSized = "sized"
	// PriceAtMean is the bucket's mean rate (DayRate.Mean): the rate a fleet
	// that ran is compared with what it measured at.
	PriceAtMean = "mean"
)

// daySizing is a plan's kept sizing: each bucket that reached a group, sized
// or refused, by its index. The groups' caches are not safe for concurrent
// use, so every price holds mu.
type daySizing struct {
	mu   sync.Mutex
	q    *dayQuestion
	kept map[int]sizedBucket
}

// BucketPoint is one fleet priced at one bucket of a day plan, at one rate,
// with the group that sized the bucket.
type BucketPoint struct {
	Fleet FleetCounts
	Rate  float64
	// DecodeOnly says the bucket's group sizes decode alone (prefill not
	// priced): the fleet is priced at one prefill replica, and its limit is
	// decode's own. GroupRefused says the group sizes nothing.
	DecodeOnly, GroupRefused bool
	// Aggregated says the plan sizes a fleet with no prefill role: one
	// count, the pods' (Fleet.Decode), priced on TTFT and TPOT both where
	// each prices (dayplan_agg.go). DecodeOnly is then true too: there is
	// no prefill role to size.
	Aggregated bool
	// MeetsLimit is the plan's own criterion, as an hour's need is held
	// (dayQuestion.holds): decode's own limit, and the fleet's, at the plan's
	// headroom reach Rate; with decode alone, decode's limit.
	MeetsLimit bool
	// Limit is the limit MeetsLimit reads (decode's alone, or the fleet's)
	// at the plan's headroom, and LimitNoHeadroom the same at headroom 1:
	// where Limit falls short of Rate and LimitNoHeadroom reaches it, the
	// operating-point cap on a knee is what binds.
	Limit, LimitNoHeadroom Figure
	// DecodeKnee is decode's knee at its point, as priced: shown, not the
	// rate the plan holds decode under (its safe edge, underHeldKnee).
	DecodeKnee Figure
	// TPOT and TTFT are the latency at Rate at the plan's statistic, nil
	// where the plan targets none. MeetsTPOT is TPOT at or under its target
	// below the decode knee as the plan holds it (underHeldKnee), MeetsTTFT
	// TTFT at or under its; each Band the
	// same at its band's (or span's) low end. Each is true where the plan
	// targets none.
	TPOT, TTFT               *Figure
	MeetsTPOT, MeetsTPOTBand bool
	MeetsTTFT, MeetsTTFTBand bool
	// TPOTRefused, TTFTRefused, KneeRefused and LimitRefused name the
	// refusal (whatif.Reason) of each figure that was refused, "" where it
	// was priced.
	TPOTRefused, TTFTRefused, KneeRefused, LimitRefused string
}

// PriceAt prices n at the bucket that starts at start, at its sized or mean
// rate (PriceAtSized, PriceAtMean), with the group that sized it. ok is
// false where the plan did not keep its sizing, or the bucket reached no
// group (no data, too little, no rate).
func (p *DayPlanResponse) PriceAt(ctx context.Context, start time.Time, n FleetCounts, rate string) (pt BucketPoint, ok bool, err error) {
	s := p.sizing
	if s == nil {
		return BucketPoint{}, false, nil
	}
	i := -1
	for j, b := range p.Buckets {
		if b.Start.Equal(start) {
			i = j
			break
		}
	}
	kb, found := s.kept[i]
	if !found {
		return BucketPoint{}, false, nil
	}
	x := kb.rate
	switch rate {
	case PriceAtSized:
	case PriceAtMean:
		x = p.Buckets[i].Rate.Mean
	default:
		return BucketPoint{}, false, fmt.Errorf("rate %q, want %s or %s", rate, PriceAtSized, PriceAtMean)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	pt, err = s.price(ctx, i, kb, n, x)
	return pt, err == nil, err
}

// price is PriceAt of bucket i, sized by kb, at rate x, under s.mu.
func (s *daySizing) price(ctx context.Context, i int, kb sizedBucket, n FleetCounts, x float64) (BucketPoint, error) {
	q, g := s.q, kb.g
	pt := BucketPoint{Fleet: n, Rate: x, DecodeOnly: g.decodeOnly, GroupRefused: g.refused}
	if g.agg != nil {
		return s.priceAgg(ctx, g.agg, pt, x)
	}
	if g.decodeOnly {
		n.Prefill = 1
	}
	if n.Prefill < 1 || n.Decode < 1 {
		return pt, nil
	}
	// The plan's own criterion, as the plan holds an hour: at this one
	// bucket, at rate x.
	one := map[int]sizedBucket{i: {g: g, rate: x}}
	var err error
	if !g.refused {
		if pt.MeetsLimit, err = q.holds(ctx, n.Prefill, n.Decode, []int{i}, one); err != nil {
			return pt, err
		}
	}
	z := g.z
	k := z.k
	k.Prefill, k.Decode = n.Prefill, n.Decode
	fl, err := fleetFor(ctx, z.e.pricer, k)
	if err != nil {
		return pt, err
	}
	fl = z.models.fleet(fl, k)
	tpot := 0.0
	if z.sc.TPOT != nil {
		tpot = z.sc.TPOT.Target
	}
	limitAt := func(h float64) whatif.Result {
		d, _, f := fl.PlainLimits(z.sc.TTFT.Target, tpot, h)
		if !g.decodeOnly {
			return f
		}
		// Decode alone: its own limit held under its knee's safe edge, as
		// the plan sizes it (dayQuestion.decodeLimit).
		if z.sc.TPOT == nil {
			d = fl.DecodeKnee()
		}
		return heldDecodeLimit(fl, d, z.sc.TPOT != nil, h)
	}
	lim := limitAt(z.sc.Headroom)
	pt.Limit, pt.LimitNoHeadroom = figureOf(lim, unitRate, false), figureOf(limitAt(1), unitRate, false)
	pt.LimitRefused = refusedFor(lim)
	knee := fl.DecodeKnee()
	pt.DecodeKnee, pt.KneeRefused = figureOf(knee, unitRate, false), refusedFor(knee)
	// The latency criterion reads the plan's targets (q.sc), not the
	// group's: a group that dropped a TPOT it could not price still has the
	// plan's target to meet. A rate at or past the decode knee, as the plan
	// holds it (underHeldKnee: its safe edge, not the point shown in
	// DecodeKnee), is no steady state, whatever a latency read there says.
	below := underHeldKnee(fl, x)
	pt.MeetsTPOT, pt.MeetsTPOTBand = below, below
	if t := q.sc.TPOT; t != nil {
		mean, pct := fl.TPOTAt(x)
		r := mean
		if t.Statistic != statisticMean && pct != nil {
			r = pct
		}
		f := figureOf(r, unitSeconds, true)
		pt.TPOT, pt.TPOTRefused = &f, refusedFor(r)
		point, band := latencyMeets(r, t.Target)
		pt.MeetsTPOT, pt.MeetsTPOTBand = point && below, band && below
	}
	pt.MeetsTTFT, pt.MeetsTTFTBand = true, true
	if !q.noTTFT && !g.decodeOnly {
		r := fl.TTFTAt(x)
		f := figureOf(r, unitSeconds, true)
		pt.TTFT, pt.TTFTRefused = &f, refusedFor(r)
		pt.MeetsTTFT, pt.MeetsTTFTBand = latencyMeets(r, q.sc.TTFT.Target)
	}
	return pt, nil
}

// underHeldKnee says rate lies under fl's decode knee as the plan sizes
// decode by it and the planner's fleet limit holds it (Fleet.DecodeHold,
// heldDecodeLimit): under its safe edge, or the edge of the answer standing
// in for its refusal, before headroom; never its point. A knee held at no
// rate above 0 holds no rate under it.
func underHeldKnee(fl Fleet, rate float64) bool {
	h := fl.DecodeHold()
	return h.How != whatif.KneeRefused && h.Answer != nil && h.Edge > 0 && rate < h.Edge
}

// refusedFor is r's refusal reason (reasonOf), "" where r is answered.
func refusedFor(r whatif.Result) string {
	if !isRefusal(r) {
		return ""
	}
	return reasonOf(r)
}

// latencyMeets reports whether latency r is at or under target at its
// value (point), and at its band's or span's low end (band).
func latencyMeets(r whatif.Result, target float64) (point, band bool) {
	le := func(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) && x <= target }
	switch v := r.(type) {
	case whatif.Answer:
		lo := v.Value
		if v.Band != nil {
			lo = min(lo, v.Band.Lo)
		}
		if v.Sensitivity != nil && v.Sensitivity.Refused == "" {
			lo = min(lo, v.Sensitivity.Lo)
		}
		return le(v.Value), le(lo)
	case whatif.TTFT:
		lo := v.Seconds
		if v.Sensitivity != nil && v.Sensitivity.Refused == "" {
			lo = min(lo, v.Sensitivity.Lo)
		}
		return le(v.Seconds), le(lo)
	}
	return false, false
}
