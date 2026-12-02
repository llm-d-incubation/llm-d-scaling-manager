package whatifapi

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// LowerBoundVPFleet is a Fleet that says whether the V_P it prices from is
// only a lower bound: a served peak on a fleet that never queued for
// capacity (whatif.Prefill.VPServedOnly), or a peak read under a queue too
// short to show the pods' capacity (whatif.Prefill.VPLowerBound). A V_P the
// caller assumed is not one.
type LowerBoundVPFleet interface {
	// LowerBoundVP is that V_P, prompt tokens a second, and ok true where it
	// is a lower bound.
	LowerBoundVP() (vp float64, ok bool)
}

// The labels and sources of a prefill count bracket (PrefillBracket).
const (
	// BracketLabel is what every bracket is labelled: two ends, never one
	// count.
	BracketLabel = "bracket"
	// BracketPointModel is a point the plan sized with its experimental TTFT
	// model (the class table's v2).
	BracketPointModel = "model"
	// BracketPointTrend is a point read off the source's own measured TTFT
	// trend against load per prefill pod, inverted at the target.
	BracketPointTrend = "trend"
	// BracketPointServedPeak is a point with no other source: the upper end.
	BracketPointServedPeak = "served-peak"
)

// PrefillBracket is a prefill count bracket (slo.SwitchPrefillCountBracket):
// where V_P is only a lower bound, the prefill count is given as two ends,
// Lo and Hi, rather than one figure. Upper is the count the planner's own
// TTFT model sizes with V_P pinned at that lower bound (VP), as --assume-vp
// pins it: V_P at or under the true one prices a count at or over the true
// one, so it asks at least the true count where the served peak is at
// most the true V_P and the model is right there.
// UpperAtLeast says no count within the bound serves the rate at that V_P:
// Upper is the bound, and the need at least that. Point is the count the
// plan's experimental TTFT model sized (PointSource "model"), else the one
// at which the source's own measured TTFT trend meets the target ("trend",
// with PointBand its 80% band and PointBound the side a bound holds), else
// Upper ("served-peak"). Lo and Hi are the lower and the higher of Point and
// Upper; 1 <= Lo <= Hi. Upper is 0 where the model refused at every count:
// the bracket is then the point alone, and Reason says why.
type PrefillBracket struct {
	Label        string     `json:"label"`
	Lo           int        `json:"lo"`
	Hi           int        `json:"hi"`
	Point        int        `json:"point"`
	PointSource  string     `json:"pointSource"`
	PointBound   string     `json:"pointBound,omitempty"`
	PointBand    *CountBand `json:"pointBand,omitempty"`
	Upper        int        `json:"upper,omitempty"`
	UpperAtLeast bool       `json:"upperAtLeast,omitempty"`
	VP           float64    `json:"vp"`
	Reason       string     `json:"reason"`
}

// CountBand is a count's band: Lo to Hi replicas, at Coverage, calibrated
// as the latency band it was carried from (EstimateBand.Calibration). Wide
// says that latency band is too wide to plan on.
type CountBand struct {
	Lo          int     `json:"lo"`
	Hi          int     `json:"hi"`
	Coverage    float64 `json:"coverage"`
	Calibration string  `json:"calibration"`
	Wide        bool    `json:"wide,omitempty"`
}

// bracketer prices one sizer's brackets: the lower-bound V_P its fleets
// read (vp, ok false where V_P is learned or assumed: no bracket), and the
// sizer that searches the upper end at it.
type bracketer struct {
	vp    float64
	ok    bool
	upper *sizer
}

// newBracketer is z's bracketer: V_P read off the fleet of one replica of
// each role at z's knobs (the pricer's own fleet, no experimental model on
// it), and, where it is a lower bound, a sizer at z's targets, headroom and
// bound with V_P assumed at it, priced by the planner's own TTFT model (the
// TPOT model z prices with kept).
func newBracketer(z *sizer) (*bracketer, error) {
	k := z.k
	k.Prefill, k.Decode = 1, 1
	fl, err := z.e.pricer.Fleet(k)
	if err != nil {
		return nil, err
	}
	b := &bracketer{}
	lb, ok := fl.(LowerBoundVPFleet)
	if !ok {
		return b, nil
	}
	vp, isLB := lb.LowerBoundVP()
	if !isLB || !(vp > 0) || math.IsInf(vp, 0) {
		return b, nil
	}
	ku := z.k
	ku.Assume.VP = ptr(vp)
	var models *experimentalModels
	if z.models != nil && z.models.tpot != nil {
		models = &experimentalModels{tpot: z.models.tpot}
	}
	b.vp, b.ok = vp, true
	b.upper = &sizer{e: z.e, sc: z.sc, k: ku, bound: z.bound, models: models,
		seen: map[FleetCounts]sizeEval{}, plain: map[FleetCounts]sizeEval{}}
	return b, nil
}

// bracketInputs is what one bracket is read at: the rate, the count the
// plan sized (nil where it sized none) and whether its experimental TTFT
// model sized it, the TTFT target and its statistic, the source's trends and
// the fleet the source ran.
type bracketInputs struct {
	rate     float64
	priced   *int
	byModel  bool
	target   float64
	q        float64
	trends   *trendSet
	src      FleetCounts
	maxCount int
}

// bracket is the bracket at in, nil where V_P is not a lower bound or no end
// is read.
func (b *bracketer) bracket(ctx context.Context, in bracketInputs) (*PrefillBracket, error) {
	if b == nil || !b.ok {
		return nil, nil
	}
	out := &PrefillBracket{Label: BracketLabel, VP: b.vp}
	var reasons []string
	upper, err := b.upperAt(ctx, in.rate)
	if err != nil {
		return nil, err
	}
	switch {
	case upper.why != "":
		reasons = append(reasons, "no upper end: "+upper.why)
	case upper.atLeast:
		out.Upper, out.UpperAtLeast = upper.n, true
		reasons = append(reasons, fmt.Sprintf("upper end: at least %d, the bound: no count within it serves the rate with V_P at its lower bound, %.0f tokens/s", upper.n, b.vp))
	default:
		out.Upper = upper.n
		reasons = append(reasons, fmt.Sprintf("upper end %d: the planner's own TTFT model with V_P at its lower bound, %.0f tokens/s (the served peak): at least the true count where the served peak is at most the true V_P and the model is right there", upper.n, b.vp))
	}
	switch {
	case in.priced != nil && in.byModel:
		out.Point, out.PointSource = *in.priced, BracketPointModel
		reasons = append(reasons, fmt.Sprintf("point %d: the count the plan's TTFT model sized", *in.priced))
	default:
		if p, ok, why := trendPoint(in); ok {
			out.Point, out.PointSource, out.PointBound, out.PointBand = p.n, BracketPointTrend, p.bound, p.band
			reasons = append(reasons, p.why)
		} else {
			reasons = append(reasons, "no trend point: "+why)
			if out.Upper == 0 {
				return nil, nil
			}
			out.Point, out.PointSource = out.Upper, BracketPointServedPeak
			reasons = append(reasons, "the point is the upper end")
		}
	}
	if out.Upper == 0 {
		out.Lo, out.Hi = out.Point, out.Point
	} else {
		out.Lo, out.Hi = min(out.Point, out.Upper), max(out.Point, out.Upper)
	}
	if out.Point > out.Upper && out.Upper > 0 {
		reasons = append(reasons, "the point is above the upper end: the bracket reaches up to it")
	}
	out.Reason = strings.Join(reasons, "; ")
	return out, nil
}

// upperEnd is the upper end's search: n its count, atLeast where no count
// within the bound serves the rate (n the bound), why where the model
// refused at every count.
type upperEnd struct {
	n       int
	atLeast bool
	why     string
}

// upperAt is the upper end at rate: the size's search with V_P at its
// lower bound.
func (b *bracketer) upperAt(ctx context.Context, rate float64) (upperEnd, error) {
	z := b.upper
	z.rate = rate
	res, err := z.search(ctx)
	if err != nil {
		return upperEnd{}, err
	}
	if u := res.Unmet; u != nil {
		if u.Refused.Reason == ReasonReplicaBound && u.Role != roleDecode {
			return upperEnd{n: z.bound.Prefill, atLeast: true}, nil
		}
		if u.Refused.Reason == ReasonReplicaBound {
			// Decode is short at the bound: the prefill count at the bound
			// of decode is still the upper end prefill needs.
			return upperEnd{n: u.AtBound.Fleet.Prefill}, nil
		}
		return upperEnd{why: u.Refused.Reason + ": " + u.Refused.Detail}, nil
	}
	return upperEnd{n: res.Answer.Fleet.Prefill}, nil
}

// pointRead is a trend point: its count, the side its bound holds, its band
// and why, in words.
type pointRead struct {
	n     int
	bound string
	band  *CountBand
	why   string
}

// trendPoint is the count at which the source's own measured TTFT trend
// meets the target at in.rate: the trend's limit on the source's prefill
// pods (trendSet.limitEstimate) taken to a load per pod x, and ceil(rate /
// x) in [1, in.maxCount]. Its band is the limit's, the trend's latency band
// carried through the line to the load, as counts; a load known as at
// least x is a count of at most the point, and at most x one of at least.
func trendPoint(in bracketInputs) (pointRead, bool, string) {
	if in.trends == nil {
		return pointRead{}, false, "the source carries no measured TTFT trend"
	}
	if in.src.Prefill < 1 {
		return pointRead{}, false, "the source ran no prefill pod"
	}
	refused := Figure{Refused: &Refusal{Reason: string(whatif.NoPrefillCapacity), Flags: []string{string(whatif.VPLowerBound)}}}
	e := in.trends.limitEstimate(refused, whatif.EstimateTTFT, in.q, in.target, in.src.Prefill, in.src.Decode)
	if e == nil || e.Value == nil || !(*e.Value > 0) {
		why := "no trend"
		if e != nil {
			why = e.Reason
		}
		return pointRead{}, false, why
	}
	perPod := *e.Value / float64(in.src.Prefill)
	count := func(x float64) int {
		if !(x > 0) || math.IsInf(x, 0) {
			return in.maxCount
		}
		return min(max(int(math.Ceil(in.rate/x*(1-reachTolerance))), 1), in.maxCount)
	}
	p := pointRead{n: count(perPod)}
	switch whatif.BoundSide(e.Bound) {
	case whatif.AtLeast:
		p.bound = string(whatif.AtMost)
	case whatif.AtMost:
		p.bound = string(whatif.AtLeast)
	}
	if bd := e.Band; bd != nil {
		cb := &CountBand{Lo: 1, Hi: in.maxCount, Coverage: bd.Coverage, Calibration: bd.Calibration, Wide: bd.Wide}
		if bd.Hi != nil {
			cb.Lo = count(*bd.Hi / float64(in.src.Prefill))
		}
		if bd.Lo > 0 {
			cb.Hi = count(bd.Lo / float64(in.src.Prefill))
		}
		cb.Lo, cb.Hi = min(cb.Lo, p.n), max(cb.Hi, p.n)
		p.band = cb
	}
	side := ""
	switch p.bound {
	case string(whatif.AtMost):
		side = "at most "
	case string(whatif.AtLeast):
		side = "at least "
	}
	p.why = fmt.Sprintf("point %s%d: the count at which the source's own TTFT trend meets the target %s (%d measured steps; %s)",
		side, p.n, secondsWords(in.target), in.trends.trends[trendKey{whatif.EstimateTTFT, in.q}].Points, e.Reason)
	return p, true, ""
}

// byExperimentalTTFT says a limit was set by the experimental TTFT model.
func byExperimentalTTFT(f *Figure) bool {
	return f != nil && slices.Contains(f.Flags, string(whatif.RankMixtureTTFT))
}

// bracketBucket gives db its prefill count bracket at rate, where the plan
// asks for one, prices TTFT, sized something on g and its source runs a
// prefill role whose V_P is a lower bound. The group's bracketer is made
// on the first bucket that asks.
func (q *dayQuestion) bracketBucket(ctx context.Context, g *dayGroup, db *DayBucket, rate float64) error {
	if !q.bracket || q.noTTFT || g.refused || q.e.doc.Fleet.Prefill == nil {
		return nil
	}
	if g.br == nil {
		br, err := newBracketer(g.z)
		if err != nil {
			return err
		}
		g.br = br
	}
	if !g.br.ok {
		return nil
	}
	if q.trends == nil {
		q.trends = q.e.measuredTrends()
	}
	in := bracketInputs{rate: rate, target: g.z.sc.TTFT.Target, q: g.z.k.TTFTPercentile, trends: q.trends,
		src: FleetCounts{Prefill: q.e.doc.Fleet.Prefill.Replicas, Decode: q.e.doc.Fleet.Decode.Replicas}, maxCount: q.bound.Prefill}
	if n := db.Needed; n != nil && n.Prefill != nil {
		in.priced, in.byModel = n.Prefill, byExperimentalTTFT(db.Limit)
	}
	b, err := g.br.bracket(ctx, in)
	if err != nil {
		return err
	}
	db.PrefillBracket = b
	return nil
}

// bracketNotes says how the plan's brackets were read, nil where no bucket
// carries one.
func bracketNotes(buckets []DayBucket) []string {
	by := map[string]int{}
	n := 0
	for _, b := range buckets {
		if b.PrefillBracket != nil {
			n++
			by[b.PrefillBracket.PointSource]++
		}
	}
	if n == 0 {
		return nil
	}
	return []string{fmt.Sprintf("Prefill bracket (not validated): V_P is only a lower bound, so %d bucket(s) give the prefill count as two ends. "+
		"The upper end is the count the planner's own TTFT model sizes with V_P at that lower bound (the served peak): at least the true count where the "+
		"served peak is at most the true V_P and the model is right there. The point is the plan's TTFT model's count where it sized prefill (%d), else the count at which the "+
		"source's own measured TTFT trend meets the target, with its 80%% band (%d), else the upper end (%d).",
		n, by[BracketPointModel], by[BracketPointTrend], by[BracketPointServedPeak])}
}

// sizeBracket is a size's prefill count bracket at rate on e, at the
// scenario sc and knobs k the size searched with, within bound; a the
// size's answer, nil where it is unmet. Nil where no TTFT target is
// priced or V_P is not a lower bound.
func sizeBracket(ctx context.Context, e *inputsEntry, sc Scenario, k Knobs, bound FleetCounts, rate float64, a *SizeAnswer) (*PrefillBracket, error) {
	if e.doc.Fleet.Prefill == nil || !(sc.TTFT.Target > 0) {
		return nil, nil
	}
	z := &sizer{e: e, sc: sc, k: k, bound: bound, models: e.models(), seen: map[FleetCounts]sizeEval{}, plain: map[FleetCounts]sizeEval{}}
	br, err := newBracketer(z)
	if err != nil {
		return nil, err
	}
	in := bracketInputs{rate: rate, target: sc.TTFT.Target, q: k.TTFTPercentile, trends: e.measuredTrends(),
		src: FleetCounts{Prefill: e.doc.Fleet.Prefill.Replicas, Decode: e.doc.Fleet.Decode.Replicas}, maxCount: bound.Prefill}
	if a != nil {
		p := a.Fleet.Prefill
		in.priced, in.byModel = &p, byExperimentalTTFT(&a.Limit)
	}
	return br.bracket(ctx, in)
}
