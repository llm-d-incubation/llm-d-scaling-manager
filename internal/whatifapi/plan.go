package whatifapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// gridPoints is how many rates a curve is priced at below the lower knee. The
// rates are even steps in sqrt(1 - rate/knee), so they crowd toward the knee,
// where TTFT turns up; two more sit at the knee and past it, where every
// point is refused.
const gridPoints = 64

// pastKnee is the last grid rate, as a multiple of the lower knee: past it the
// graph shows only the saturated region.
const pastKnee = 1.05

// grid is the curve's rates for a lower knee.
func grid(knee float64) []float64 {
	rates := make([]float64, 0, gridPoints+1)
	for i := 1; i <= gridPoints; i++ {
		u := 1 - float64(i)/gridPoints
		rates = append(rates, knee*(1-u*u))
	}
	return append(rates, pastKnee*knee)
}

// banner is what every TTFT figure says of itself, from the constant the
// controller publishes, so that it cannot drift from the model.
const banner = "TTFT model UNVALIDATED. " + constants.SLOTTFTPredictionCaveat

// curveSet is what a fleet's graphs draw that no rate or target moves: the
// knees, the onsets and both curves. It is cached by the fleet's knobs.
type curveSet struct {
	// prefillKnee and decodeKnee are the knees at their points, as the
	// markers show them; the cap reads decode's held edge (decode).
	prefillKnee, decodeKnee whatif.Result
	onsets                  whatif.Result
	// lowerKnee is the lower of the knees' points answered at a finite
	// positive rate; ok false with neither. The curves stop past it: a
	// drawing's end, not a limit (the cap is capKnee's).
	lowerKnee float64
	kneeOK    bool
	// capRefused is the knee refusal that leaves no operating-point cap,
	// nil where the cap prices. The cap is headroom times the lower of both
	// knees: with one refused, the other alone would claim a bound no rule
	// gives, as at-replicas refuses the fleet. Decode's refusal is named
	// first. A source with no prefill role at all has no prefill knee to
	// read: its cap is decode's alone. priceCurves sets it, and it is
	// recomputed only by withTTFTKnee (and OperatingCap): a copy that
	// changes a field capRefusal reads must recompute it.
	capRefused whatif.Result
	// decode is decode's knee as the fleet's limit holds it, the reading
	// the limits are priced on (Fleet.DecodeHold): its safe edge, or the
	// edge it is held at as a refused knee. The cap, the rate source and
	// the share all read this one decision.
	decode whatif.KneeReading
	// tpotAsked says the plan asks a TPOT target: with none, decode's knee
	// alone bounds decode, and refused it is the cap's refusal before its
	// hold (capRefusal). prefillRole is false for a source with no prefill
	// variant.
	tpotAsked, prefillRole bool
	// ttftKnee is the TTFT's own knee rate the cap reads on the prefill
	// side (capPrefill), set per plan from its TTFT rate (withTTFTKnee);
	// nil on the cached set, whose cap reads the prefill knee.
	ttftKnee whatif.Result
	ttft     []Point
	tpot     []Point
	// ttftFloor and tpotFloor are each curve's floor, read off its first
	// answered point.
	ttftFloor, tpotFloor Figure
}

// priceCurves prices a fleet's curve set, stopping with ctx's error once ctx
// ends: a client gone is no reason to price the rest of a grid. prefillRole
// is false for a source with no prefill variant: its prefill knee is absent,
// not refused.
func priceCurves(ctx context.Context, fl Fleet, tpotAsked, prefillRole bool) (*curveSet, error) {
	cs := &curveSet{prefillKnee: fl.PrefillKnee(), decodeKnee: fl.DecodeKnee(), onsets: fl.Onsets()}
	for _, k := range []whatif.Result{cs.prefillKnee, cs.decodeKnee} {
		// A knee read at no finite positive rate (NaN, or 0 in place of a
		// refusal) stops no curve.
		if v, ok := valueOf(k); ok && whatif.FinitePositive(v) && (!cs.kneeOK || v < cs.lowerKnee) {
			cs.lowerKnee, cs.kneeOK = v, true
		}
	}
	cs.decode, cs.tpotAsked, cs.prefillRole = fl.DecodeHold(), tpotAsked, prefillRole
	cs.capRefused = cs.capRefusal()
	cs.ttft, cs.tpot = []Point{}, []Point{}
	if !cs.kneeOK {
		cs.ttftFloor = noFloor(cs.prefillKnee)
		cs.tpotFloor = noFloor(cs.decodeKnee)
		return cs, nil
	}
	// The experimental TTFT model may draw past a prefill knee that is only
	// a lower bound, up to the load the fleet served (curveCap).
	span := cs.lowerKnee
	if x, ok := fl.(interface{ curveEnd() float64 }); ok {
		span = max(span, x.curveEnd())
	}
	for _, rate := range grid(span) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		t := fl.TTFTAt(rate)
		cs.ttft = append(cs.ttft, Point{Rate: rate, Figure: markExtrapolated(fl, rate, figureOf(t, unitSeconds, true))})
		if v, ok := t.(whatif.TTFT); ok && cs.ttftFloor.Value == nil {
			cs.ttftFloor = Figure{Value: ptr(v.Floor), Unit: unitSeconds, Flags: FlagNames(v.Flags)}
		}
	}
	// TPOT is decode's: its curve runs to decode's own knee, not to a
	// prefill knee a low hit fraction pulls in, which left the TPOT chart
	// empty over the rates the fleet serves (9q review m6).
	tspan := span
	if v, ok := valueOf(cs.decodeKnee); ok && whatif.FinitePositive(v) {
		tspan = max(tspan, v)
	}
	for _, rate := range grid(tspan) {
		if !tpotAsked {
			break
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		mean, pct := fl.TPOTAt(rate)
		r := mean
		if pct != nil {
			r = pct
		}
		cs.tpot = append(cs.tpot, Point{Rate: rate, Figure: figureOf(r, unitSeconds, true)})
		if a, ok := r.(whatif.Answer); ok && cs.tpotFloor.Value == nil && a.Basis.Floor > 0 {
			cs.tpotFloor = Figure{Value: ptr(a.Basis.Floor), Unit: unitSeconds, Flags: FlagNames(a.Flags)}
		}
	}
	if cs.ttftFloor.Value == nil {
		cs.ttftFloor = noFloor(firstRefusal(cs.ttft, cs.prefillKnee))
	}
	if cs.tpotFloor.Value == nil {
		cs.tpotFloor = noFloor(firstRefusal(cs.tpot, cs.decodeKnee))
	}
	return cs, nil
}

// rateSource is what sets a plan's rate where the scenario gave none, with
// the cap's knee answered (capKnee): decode's knee held as refused where
// that hold sets it, else the operating point, or with the cap refused,
// headroom times the one knee that priced. That is a rate to start from,
// not an operating point: the limits and the cap stay refused.
func (cs *curveSet) rateSource() string {
	_, fromDecode, _ := cs.capKnee()
	switch {
	case !cs.decodeHolds():
		return RateSourcePrefillKnee
	case fromDecode && cs.decode.How == whatif.KneeHeldAsRefused:
		return RateSourceDecodeHeld
	case cs.capRefused == nil:
		return RateSourceOperatingPoint
	default:
		return RateSourceDecodeKnee
	}
}

// decodeHolds says decode's knee holds the fleet under a rate above 0
// (decode.Edge): at its safe edge, or held as refused at the rate served.
func (cs *curveSet) decodeHolds() bool {
	return cs.decode.HoldsRate()
}

// decodeRefusal is the refusal that leaves decode no rate to hold the fleet
// under (decodeHolds false): the knee's own, or the one it stands for
// (whatif.KneeRefusal). With always answer on, a knee held at 0 with
// nothing served says so; the fleet's limit, answered at 0 in its place,
// is written as this same refusal (refusedLimit).
func (cs *curveSet) decodeRefusal() whatif.Unanswerable {
	return holdRefusal(cs.decode)
}

// readingRefusal is the refusal a reading h of decode's knee stands for
// (KneeReading.Refusal), its own copy. A reading that carries none, as a
// zero KneeReading nobody made, holds no fleet under any rate: NoCapacity.
func readingRefusal(h whatif.KneeReading) whatif.Unanswerable {
	if h.Refusal == nil {
		return whatif.Unanswerable{Reason: whatif.NoCapacity, Detail: "decode's knee was not read: it holds no fleet under any rate"}
	}
	u := *h.Refusal
	u.Flags = slices.Clone(u.Flags)
	return u
}

// holdRefusal is the refusal of a reading h of decode's knee that holds no
// fleet under a rate above 0 (readingRefusal); held as refused at 0 r/s
// with nothing served (always answer on), that refusal says so.
func holdRefusal(h whatif.KneeReading) whatif.Unanswerable {
	u := readingRefusal(h)
	if h.How != whatif.KneeHeldAsRefused {
		return u
	}
	const held = "held as a refused knee at 0 r/s, no rate served to hold it at (always answer)"
	if u.Detail == "" {
		u.Detail = held
	} else {
		u.Detail += "; " + held
	}
	return u
}

// noFloor is the floor of a line with no answered point: r's refusal.
func noFloor(r whatif.Result) Figure {
	if u, ok := r.(whatif.Unanswerable); ok {
		return Figure{Refused: refusalOf(u)}
	}
	return Figure{Refused: &Refusal{Reason: "NoAnsweredPoint", Detail: "no point of the curve is answered"}}
}

// firstRefusal is the first refused point's refusal, as a Result, else
// fallback.
func firstRefusal(points []Point, fallback whatif.Result) whatif.Result {
	for _, p := range points {
		if r := p.Figure.Refused; r != nil {
			return whatif.Unanswerable{Reason: whatif.Reason(r.Reason), Detail: r.Detail}
		}
	}
	return fallback
}

// capKnee is the knee the operating-point cap is headroom times, and a plan
// given no rate starts at headroom times: the lower of the prefill knee and
// decode's edge as the planner's fleet limit holds it (decode.Edge).
// fromDecode says decode's edge is the one chosen: only where it is
// strictly the lower, as the planner's hold binds (fleetRate), so a tie is
// prefill's. ok is false where neither prices there.
func (cs *curveSet) capKnee() (k float64, fromDecode, ok bool) {
	k, ok = valueOf(cs.capPrefill())
	// A knee at no finite positive rate (0 in place of a refusal, or NaN)
	// is refused (capPrefillRefusal): no cap, nor a rate, is read off it.
	ok = ok && whatif.FinitePositive(k)
	if cs.decodeHolds() && (!ok || cs.decode.Edge < k) {
		return cs.decode.Edge, true, true
	}
	return k, false, ok
}

// capRefusal is the knee refusal that leaves no operating-point cap
// (curveSet.capRefused), nil where the cap prices. With cs.prefillRole
// false (a source with no prefill variant) its prefill knee is absent, not
// refused, and the cap is decode's alone.
func (cs *curveSet) capRefusal() whatif.Result {
	if !cs.decodeHolds() {
		// No rate to hold the fleet under: the knee's refusal stands, or
		// it is held as refused with nothing served. The fleet's limit
		// never reads decode's point: neither does the cap.
		return cs.decodeRefusal()
	}
	if u, ok := cs.decodeKnee.(whatif.Unanswerable); ok && !cs.tpotAsked {
		// No TPOT asked: decode's knee alone bounds decode, and refused it
		// is the planner's fleet limit's refusal before any hold
		// (kneeRefusal, Fleet.Limits), a rate served or not. Held at that
		// rate, the cap would claim a bound the fleet's limit refuses.
		return u
	}
	if u, ok := cs.capPrefillRefusal(); cs.prefillRole && ok {
		return u
	}
	return nil
}

// operatingCap is the cap at headroom: headroom times the cap's knee
// (capKnee) with decode's flags (capFlags), or the refusal that leaves
// none.
func (cs *curveSet) operatingCap(headroom float64) Figure {
	k, _, ok := cs.capKnee()
	switch {
	case cs.capRefused != nil:
		return noFloor(cs.capRefused)
	case ok:
		return Figure{Value: ptr(headroom * k), Unit: unitRate, Flags: cs.capFlags()}
	}
	return noFloor(cs.capPrefill())
}

// CapInput is what a plan's operating-point cap is read from
// (OperatingCap).
type CapInput struct {
	// Prefill is the prefill knee (Fleet.PrefillKnee).
	Prefill whatif.Result
	// TTFT is the plan's TTFT rate (Limits.Prefill), optional: the cap
	// reads the TTFT's own knee rate off it (TTFTKnee) through
	// withTTFTKnee, as the plan does. nil, or a rate that carries no TTFT
	// basis, leaves the cap on the prefill knee.
	TTFT whatif.Result
	// PrefillRole is false where the source has no prefill variant: its
	// prefill knee is absent, not refused, and the cap is decode's alone.
	PrefillRole bool
	// DecodeKnee is decode's knee as the plan shows it (Fleet.DecodeKnee).
	DecodeKnee whatif.Result
	// Decode is decode's knee as the fleet's limit holds it
	// (Fleet.DecodeHold).
	Decode whatif.KneeReading
	// TPOTAsked says the plan asks a TPOT target.
	TPOTAsked bool
}

// OperatingCap is the plan's operating-point cap at headroom
// (Markers.OperatingCap) on the fleet in describes: the cap a plan writes,
// from those alone. It is the panel's side of the agreement with the
// capacity planner's fleet limit (FleetLimitFigure), which the planner
// checks against its own.
//
// It is exported for that check alone (cmd/capacity-planner
// TestFleetLimitAndPlanCapAgreeOnEveryKnee), which sets it beside the
// planner's unexported fleetRate: an export_test.go shim reaches this
// package's own tests only, and no test of this package can reach
// fleetRate. No production code calls it; FleetLimitFigure and TTFTKnee
// are also read by the plan itself (refusedLimit, withTTFTKnee) and by
// the capacity planner's report (TTFTKnee).
func OperatingCap(in CapInput, headroom float64) Figure {
	cs := &curveSet{prefillKnee: in.Prefill, decodeKnee: in.DecodeKnee, decode: in.Decode, tpotAsked: in.TPOTAsked, prefillRole: in.PrefillRole}
	cs.capRefused = cs.capRefusal()
	if in.TTFT != nil {
		cs = cs.withTTFTKnee(in.TTFT)
	}
	return cs.operatingCap(headroom)
}

// FleetLimitFigure is a fleet's limit r as a plan writes it
// (Limits.Fleet): a limit always answer gave at no finite positive rate is
// written as the refusal it stands in for, and one at no finite rate as
// NoCapacity (refusedLimit): never a NaN or an infinite figure.
func FleetLimitFigure(r whatif.Result) Figure {
	return figureOf(refusedLimit(r), unitRate, false)
}

// prefillRefusal is the prefill knee's refusal where it gives no finite
// positive rate: its own, or for an answer at none (0 in place of a
// refusal with always answer on, or NaN) the refusal it stands for
// (whatif.KneeRefusal), as the decode knee's is read. ok is false for a
// knee at a finite positive rate, or none at all.
func (cs *curveSet) prefillRefusal() (whatif.Unanswerable, bool) {
	return rateKneeRefusal(cs.prefillKnee)
}

// capPrefillRefusal is prefillRefusal of the knee the cap reads on the
// prefill side (capPrefill).
func (cs *curveSet) capPrefillRefusal() (whatif.Unanswerable, bool) {
	return rateKneeRefusal(cs.capPrefill())
}

// capPrefill is the knee the cap reads on the prefill side: the TTFT's own
// knee rate (ttftKnee), which carries decode's part of the TTFT, held to
// the prefill knee, as the planner's fleet limit is headroom times it
// (fleetRate); the prefill knee where the plan's TTFT rate carries none, or
// one at no finite positive rate (HeldPrefillKnee).
func (cs *curveSet) capPrefill() whatif.Result {
	return HeldPrefillKnee(cs.ttftKnee, cs.prefillKnee)
}

// HeldPrefillKnee is the knee the prefill side holds a fleet under, off
// ttft, the TTFT's own knee rate (TTFTKnee), and prefill, the prefill knee:
// the lower of the two where both are answers at a finite positive rate;
// ttft where only it is; else prefill. A TTFT knee at 0 or NaN, or none,
// says nothing of the rate the prefill side holds, and the prefill knee is
// read in its place.
//
// The TTFT's knee is the lower of the prefill knee at the served work and
// decode's part of the TTFT, so priced it is at most the prefill knee. It
// can read above it: on a rate fallback, and where always answer answers
// the TTFT's refusal at its at-least rate (whatif.AnswerRefused,
// TTFTFleet.AtLeastKneeRate), which carries no V_P margin and the raw
// imbalance. There the prefill knee holds the fleet: the min, not an
// argument that the TTFT's knee is never above it.
//
// It is the one rule the plan's cap (capPrefill), the capacity planner's
// fleet limit (fleetRate) and its report (prefillHeld) read the prefill
// side by, so that none refuses a cap another prices, and none holds the
// fleet above the prefill knee.
func HeldPrefillKnee(ttft, prefill whatif.Result) whatif.Result {
	a, ok := ttft.(whatif.Answer)
	if !ok || !whatif.FinitePositive(a.Value) {
		return prefill
	}
	if p, ok := prefill.(whatif.Answer); ok && whatif.FinitePositive(p.Value) && p.Value < a.Value {
		return p
	}
	return a
}

// TTFTKnee is the TTFT's own knee rate off r, a TTFT rate answer
// (Fleet.Limits' Prefill): its TTFTBasis.KneeRate, with r's flags, the knee
// the planner's fleet limit reads (fleetRate). nil where r is no answer or
// carries no TTFT basis. Exported, with OperatingCap, for the agreement
// check alone.
func TTFTKnee(r whatif.Result) whatif.Result {
	a, ok := r.(whatif.Answer)
	if !ok || a.Basis.TTFT == nil {
		return nil
	}
	return whatif.Answer{Value: a.Basis.TTFT.KneeRate, Flags: slices.Clone(a.Flags)}
}

// withTTFTKnee is cs, a copy, whose cap reads the TTFT's own knee rate off
// prefill, the plan's TTFT rate (TTFTKnee), on the prefill side. capRefused is
// recomputed here: it is the one place a curve set's copy changes a field
// the cap reads.
func (cs *curveSet) withTTFTKnee(prefill whatif.Result) *curveSet {
	c := *cs
	c.ttftKnee = TTFTKnee(prefill)
	c.capRefused = c.capRefusal()
	return &c
}

// rateKneeRefusal is a knee k's refusal where it gives no finite positive
// rate (prefillRefusal); ok false for a knee at one, or none at all.
func rateKneeRefusal(k whatif.Result) (whatif.Unanswerable, bool) {
	switch v := k.(type) {
	case whatif.Unanswerable:
		return v, true
	case whatif.Answer:
		if whatif.FinitePositive(v.Value) {
			return whatif.Unanswerable{}, false
		}
		return whatif.KneeRefusal(v)
	}
	return whatif.Unanswerable{}, false
}

// capFlags are the flags of decode's knee the cap carries, as the
// planner's fleet limit carries its hold's (fleetRate: where the hold
// binds, or stands in for a refused knee): the knee's where its edge sets
// the cap; the answer's standing in for its refusal (whatif.AnsweredRefusal
// and the refusal's reason) where it is held as refused, whether or not
// that hold sets the cap.
func (cs *curveSet) capFlags() []string {
	_, fromDecode, _ := cs.capKnee()
	if a := cs.decode.Answer; a != nil && cs.decodeHolds() && (fromDecode || cs.decode.How == whatif.KneeHeldAsRefused) {
		return FlagNames(a.Flags)
	}
	return nil
}

// kneeShare is rate's share of the knee the operating-point cap is headroom
// times (capKnee), the share an estimate reads its trend at; 0 with no such
// knee.
func (cs *curveSet) kneeShare(rate float64) float64 {
	k, _, ok := cs.capKnee()
	if !ok {
		return 0
	}
	return shareOf(rate, k)
}

// markers are a curve set's markers at headroom: the cap is headroom times the
// lower knee at decode's edge as the CLI's fleet row holds it (capKnee),
// flagged where decode's knee is held as refused there, and the refused
// knee's refusal where one is (capRefused), decode's knee with no rate to
// hold at included.
func (cs *curveSet) markers(headroom float64) Markers {
	m := Markers{}
	pk, dk := figureOf(cs.prefillKnee, unitRate, false), figureOf(cs.decodeKnee, unitRate, false)
	if v, ok := valueOf(cs.decodeKnee); ok && !whatif.FinitePositive(v) {
		// A knee read at no finite positive rate, 0 in place of a refusal
		// included, is written as the refusal it stands for, never as 0:
		// such a knee is never read as known, so the reading carries it.
		dk = noFloor(readingRefusal(cs.decode))
	}
	if u, ok := cs.prefillRefusal(); ok {
		pk = noFloor(u)
	}
	m.PrefillKnee, m.DecodeKnee = &pk, &dk
	c := cs.operatingCap(headroom)
	m.OperatingCap = &c
	switch v := cs.onsets.(type) {
	case whatif.Onsets:
		m.Onsets = &Onsets{Prefill: ptr(v.Prefill), Decode: ptr(v.Decode)}
	case whatif.Unanswerable:
		m.Onsets = &Onsets{Refused: refusalOf(v)}
	}
	return m
}

// planner prices one scenario on one inputs entry.
type planner struct {
	s     *Server
	e     *inputsEntry
	sc    Scenario
	flags map[string][]string
	order []string
	// models are the experimental models the plan prices with: e's own,
	// or those at a day plan's bucket (Mix.Bucket), which modelsKey then
	// names in the curves' and the limits' cache keys.
	models    *experimentalModels
	modelsKey string
}

// note records that the flags of f qualify the figure at path.
func (p *planner) note(path string, f Figure) Figure {
	names := slices.Clone(f.Flags)
	if f.Refused != nil {
		names = append(names, f.Refused.Flags...)
	}
	for _, name := range names {
		if _, ok := p.flags[name]; !ok {
			p.order = append(p.order, name)
		}
		if !slices.Contains(p.flags[name], path) {
			p.flags[name] = append(p.flags[name], path)
		}
	}
	return f
}

// curves is the fleet's curve set at k, from the cache or priced, one pricing
// per key at a time; a set whose pricing ctx stopped is not cached.
func (p *planner) curves(ctx context.Context, k Knobs, fl Fleet) (*curveSet, error) {
	key := curveKey(p.cacheID(), k, p.sc.TPOT != nil)
	if cs, ok := p.s.curves.get(key); ok {
		return cs, nil
	}
	return p.s.curveFlight.doFor(ctx, key, func() (*curveSet, error) {
		if cs, ok := p.s.curves.get(key); ok {
			return cs, nil
		}
		if p.s.onCurves != nil {
			p.s.onCurves()
		}
		endCurves := StageOf(ctx, StageCurves)
		cs, err := priceCurves(ctx, fl, p.sc.TPOT != nil, p.e.doc.Fleet.Prefill != nil)
		endCurves()
		if err != nil {
			return nil, err
		}
		return p.s.curves.add(key, cs), nil
	})
}

// limitEntry is what the targets and the headroom set and no rate moves: the
// limits, the marginal steps, and each bucket line's point B. It is cached
// by the fleet's knobs, the targets and the headroom.
type limitEntry struct {
	set LimitSet
	// plusOne is the fleet's plain limits with one more prefill replica, then
	// one more decode replica: decode, prefill and fleet each.
	plusOne [2][3]whatif.Result
	// plusOneExtrapolated says each step's fleet limit is one the
	// experimental TTFT or TPOT model set past the highest load served
	// (experimentalModels.markLimit).
	plusOneExtrapolated [2]bool
	// buckets is each bucket line's rate at its target, with the view asked.
	buckets map[string]whatif.Result
}

// limits is the scenario's limit entry, from the cache or priced, one pricing
// per key at a time.
func (p *planner) limits(ctx context.Context, k Knobs, fl Fleet) (*limitEntry, error) {
	sc := p.sc
	key := contentID("limits", struct {
		Curves   string
		TTFT     ResolvedObjective
		TPOT     *ResolvedObjective
		Headroom float64
		Views    ViewRequest
		Edges    []int `json:",omitempty"`
	}{curveKey(p.cacheID(), k, sc.TPOT != nil), sc.TTFT, sc.TPOT, sc.Headroom, sc.Views, sc.BucketEdges})
	if le, ok := p.s.limits.get(key); ok {
		return le, nil
	}
	return p.s.limitFlight.doFor(ctx, key, func() (*limitEntry, error) {
		if le, ok := p.s.limits.get(key); ok {
			return le, nil
		}
		le, err := p.priceLimits(ctx, k, fl)
		if err != nil {
			return nil, err
		}
		return p.s.limits.add(key, le), nil
	})
}

// priceLimits prices the limit entry, stopping with ctx's error once ctx
// ends.
func (p *planner) priceLimits(ctx context.Context, k Knobs, fl Fleet) (*limitEntry, error) {
	sc := p.sc
	if p.s.onLimits != nil {
		p.s.onLimits()
	}
	defer StageOf(ctx, StageLimits)()
	tpot := p.tpotTarget()
	le := &limitEntry{}
	// The fleet's limits and those of one replica more of each role are
	// three fleets apart, each priced on its own, so they are priced at
	// once: on the live P/D recording the three in turn were 2.3-4.2 s of a
	// 3.4-5.7 s plan, and the panel asks some sixty plans of a window.
	// The two run on a context with no Timing: their stages would
	// interleave on the request's one stack, so their time is charged
	// to the limits stage, whole.
	var wg sync.WaitGroup
	var errs [2]error
	gctx := withTiming(ctx, nil)
	for i, add := range []func(*Knobs){func(k *Knobs) { k.Prefill++ }, func(k *Knobs) { k.Decode++ }} {
		kk := k
		add(&kk)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := gctx.Err(); err != nil {
				errs[i] = err
				return
			}
			more, err := fleetFor(gctx, p.e.pricer, kk)
			if err != nil {
				errs[i] = err
				return
			}
			more = p.models.fleet(more, kk)
			d, pr, f := more.PlainLimits(sc.TTFT.Target, tpot, sc.Headroom)
			f = refusedLimit(f)
			le.plusOne[i] = [3]whatif.Result{d, pr, f}
			le.plusOneExtrapolated[i] = p.models.markLimit(more, kk, figureOf(f, unitRate, false)).Extrapolated
		}()
	}
	le.set = fl.Limits(sc.TTFT.Target, tpot, sc.Headroom)
	le.set.Fleet, le.set.WithoutHeadroom = refusedLimit(le.set.Fleet), refusedLimit(le.set.WithoutHeadroom)
	wg.Wait()
	if err := errors.Join(errs[:]...); err != nil {
		return nil, err
	}
	if sc.Views.AllTrafficPerBucket {
		le.buckets = map[string]whatif.Result{}
		for _, b := range sc.buckets() {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			bf, err := fleetFor(ctx, p.e.pricer, bucketKnobs(k, b))
			if err != nil {
				return nil, err
			}
			_, le.buckets[b.Name], _ = bf.PlainLimits(sc.TTFT.BucketTargets[b.Name], 0, sc.Headroom)
		}
	}
	return le, nil
}

// refusedLimit is r, a fleet's limit, written as the refusal it stands in
// for where always answer answered it at no finite positive rate (0 r/s,
// whatif.NothingKnown or whatif.SLOBelowFloor): a limit of 0 is no rate
// the fleet serves, nor one a headroom or a step is read against. The
// planner answers it so (a sizer reads it as no count that holds); the
// plan writes it as the refusal, with the reason the cap is refused for.
// A limit at no finite rate (NaN or infinite) is never written as a
// figure: it is the refusal it stands in for, else NoCapacity. Any other r
// is itself.
func refusedLimit(r whatif.Result) whatif.Result {
	a, ok := r.(whatif.Answer)
	if !ok || whatif.FinitePositive(a.Value) {
		return r
	}
	if u, ok := whatif.RefusalAnswered(a); ok {
		return u
	}
	if !whatif.Finite(a.Value) {
		return whatif.Unanswerable{Reason: whatif.NoCapacity, Flags: slices.Clone(a.Flags),
			Detail: fmt.Sprintf("the fleet's limit reads %g r/s, no finite rate: it is not known", a.Value)}
	}
	return r
}

// tpotTarget is the TPOT target, 0 with no TPOT asked.
func (p *planner) tpotTarget() float64 {
	if p.sc.TPOT == nil {
		return 0
	}
	return p.sc.TPOT.Target
}

// bucketKnobs is k with every request at bucket b's upper edge. A computed
// prompt estimated for the plan's own prompt (withNearestComputed) is not
// the edge's: kept, it read as a hit at an edge it was not measured at
// (TestServeBucketEdges' 2000-token edge priced at half the command line's
// TTFT), so the line drops it and is priced as the command line prices it.
func bucketKnobs(k Knobs, b Bucket) Knobs {
	k.PromptTokens = float64(b.UpperTokens)
	if k.PrefillComputedFrom != "" {
		k.PrefillComputedTokens, k.PrefillComputedFrom = 0, ""
	}
	return k
}

// plan prices the scenario, stopping with ctx's error once ctx ends.
func (p *planner) plan(ctx context.Context) (*PlanResponse, error) {
	p.flags = map[string][]string{}
	sc := p.sc
	k, err := sc.knobs()
	if err != nil {
		return nil, err
	}
	if sc.Mix.Latest {
		k = p.e.latestShape(k)
	} else if sc.Mix.Bucket == nil {
		// A prompt stated with no hit is netted by the hit measured
		// nearest it, not the window's (withNearestComputed).
		k = p.e.withNearestComputed(k)
	}
	k.TTFTAnchor = p.e.ttftAnchor(k.TTFTPercentile, sc.TTFT.Target, k.Headroom)
	p.models, p.modelsKey = p.e.models(), ""
	if at := sc.Mix.Bucket; at != nil {
		// A day plan's bucket: its shape, its models and what it measured,
		// as the day plan prices it.
		if k, p.models, p.modelsKey, err = p.e.heldAtBucket(sc, k, *at, sc.Mix.bucketStep()); err != nil {
			return nil, err
		}
	}
	fl, err := fleetFor(ctx, p.e.pricer, k)
	if err != nil {
		return nil, err
	}
	// The experimental TTFT model, where the source was resolved with one,
	// prices the TTFT curve and point A; every other figure is the
	// planner's.
	fl = p.models.fleet(fl, k)
	cs, err := p.curves(ctx, k, fl)
	if err != nil {
		return nil, err
	}
	// The fleet priced at the mean TTFT: a concurrency is a rate times a
	// mean time in system.
	mean, err := p.meanFleet(k, fl)
	if err != nil {
		return nil, err
	}
	ol := p.outputTokens(k)
	le, err := p.limits(ctx, k, fl)
	if err != nil {
		return nil, err
	}
	ls := le.set
	// The cap reads the TTFT's own knee rate on the prefill side, as the
	// planner's fleet limit does: it carries decode's part of the TTFT.
	cs = cs.withTTFTKnee(ls.Prefill)
	rate, rateSource := 0.0, RateSourceRequest
	var fromConcurrency *ConcurrencyRate
	switch {
	case sc.Rate != nil:
		rate = *sc.Rate
	case sc.Concurrency != nil:
		cr, err := planRateAtConcurrency(mean, *sc.Concurrency, cs, ol)
		if err != nil {
			return nil, err
		}
		rate, rateSource, fromConcurrency = cr.Rate, RateSourceConcurrency, &cr
	default:
		// The cap's knee, decode's at the edge the fleet's limit holds it
		// at: a rate at headroom times the point knee would sit above its
		// own cap. Decode's knee held as refused at a rate served starts
		// the plan with no knee answered, as the planner answers it.
		knee, _, ok := cs.capKnee()
		if !ok {
			prefill := cs.capPrefill()
			if u, refused := cs.capPrefillRefusal(); refused {
				prefill = u
			}
			return nil, InputErrorf("no knee answered at a known safe edge to set the operating point (prefill: %s; decode: %s): give traffic.classes.critical.rate",
				reasonOf(prefill), reasonOf(cs.decodeRefusal()))
		}
		rate, rateSource = sc.Headroom*knee, cs.rateSource()
	}
	if sc.Rate == nil && sc.Concurrency == nil {
		// Start at the cap, or at the fleet's own limit where that is lower
		// (its TTFT end to end, or decode's TPOT, binding under the cap): a
		// plan never starts at a rate its fleet limit says it cannot serve.
		// A limit of 0 is nothing known in place of a refusal, not a rate
		// to start at.
		if f, ok := ls.Fleet.(whatif.Answer); ok && whatif.FinitePositive(f.Value) && f.Value < rate {
			rate, rateSource = f.Value, RateSourceFleetLimit
		}
	}

	out := &PlanResponse{SchemaVersion: SchemaVersion, WhatifSchema: p.s.whatifSchema, InputsID: p.e.id, Banner: banner, Scenario: sc}
	markers := cs.markers(sc.Headroom)
	out.TTFT = TTFTView{Statistic: sc.TTFT.Statistic, Markers: p.markers("ttft.markers", markers), Model: p.ttftModel().view(fl, k)}
	at, notes := fl.TTFTPoint(rate)
	out.TTFT.Line = p.line("ttft.line", Line{Bucket: SemanticsMix, Semantics: SemanticsMix, Target: sc.TTFT.Target}, cs, at, ls.Prefill, rate)
	out.TTFT.Line.AtRate.Figure = markExtrapolated(fl, rate, out.TTFT.Line.AtRate.Figure)

	if sc.TPOT != nil {
		mean, pct := fl.TPOTAt(rate)
		at := mean
		if pct != nil {
			at = pct
		}
		// The experimental TPOT model, where the source was resolved with
		// one, prices the percentile; a figure it prices past the highest
		// load measured is marked.
		tm := p.tpotModel()
		tv := &TPOTView{Statistic: sc.TPOT.Statistic, Target: sc.TPOT.Target, Floor: p.note("tpot.floor", cs.tpotFloor),
			Curve: p.points("tpot.curve", tm.markPoints(k, cs.tpot)), Markers: Markers{DecodeKnee: markers.DecodeKnee},
			Model: tm.view(fl, k)}
		if r := fl.TPOTRatio(); r.Value != nil || r.Refused != nil {
			tv.Ratio = &r
		}
		tv.AtRate = RatePoint{Rate: rate, Figure: p.note("tpot.atRate", tm.mark(k, rate, figureOf(at, unitSeconds, true)))}
		tv.AtTarget = TargetPoint{Seconds: sc.TPOT.Target, Rate: p.note("tpot.atTarget", tm.mark(k, 0, figureOf(ls.Decode, unitRate, false)))}
		out.TPOT = tv
	}

	out.Limits = p.limitsOf(rate, rateSource, ls)
	tm, _ := mean.TTFTPoint(rate)
	pm, _ := mean.TPOTAt(rate)
	out.Limits.Chosen.Concurrency = ConcurrencyAt(rate, tm, pm, ol, k.Decode, cs.saturatedAt(rate))
	out.Limits.Chosen.FromConcurrency = fromConcurrency
	// A limit the experimental TTFT model set past the highest load the
	// source served is an extrapolation.
	out.Limits.Prefill = markExtrapolatedRate(fl, out.Limits.Prefill)
	out.Limits.Fleet.Figure = markExtrapolatedRate(fl, out.Limits.Fleet.Figure)
	out.Limits.Fleet.WithoutHeadroom = markExtrapolatedRate(fl, out.Limits.Fleet.WithoutHeadroom)
	// So is one the experimental TPOT model set.
	if d := out.Limits.Decode; d != nil {
		*d = p.tpotModel().mark(k, 0, *d)
	}
	out.Limits.Fleet.Figure = p.tpotModel().mark(k, 0, out.Limits.Fleet.Figure)
	out.Limits.Fleet.WithoutHeadroom = p.tpotModel().mark(k, 0, out.Limits.Fleet.WithoutHeadroom)
	validatePlan(out, k, fl.Class(), cs, rate)
	if p.s.estimates {
		p.estimate(out, k, fl, rate, cs.kneeShare(rate))
	}
	out.Marginal = p.marginal(le, ls.Fleet)
	if sc.Views.AllTrafficPerBucket {
		if out.TTFT.PerBucket, err = p.perBucket(ctx, k, le, rate); err != nil {
			return nil, err
		}
	}
	out.Assumed = []string{}
	for _, words := range [][]string{fl.Assumed(), ls.Notes, notes} {
		for _, w := range words {
			if !slices.Contains(out.Assumed, w) {
				out.Assumed = append(out.Assumed, w)
			}
		}
	}
	out.Flags = []FlagUse{}
	for _, name := range p.order {
		out.Flags = append(out.Flags, FlagUse{Flag: name, On: p.flags[name]})
	}
	return out, nil
}

// meanFleet is the fleet at k priced at the mean TTFT: fl itself where k
// asks the mean.
func (p *planner) meanFleet(k Knobs, fl Fleet) (Fleet, error) {
	if k.TTFTPercentile == 0 {
		return fl, nil
	}
	k.TTFTPercentile = 0
	mean, err := p.e.pricer.Fleet(k)
	if err != nil {
		return nil, err
	}
	return p.ttftModel().fleet(mean, k), nil
}

// saturatedAt says rate is at or past the lower knee, where requests queue
// without bound. A prefill knee that is only a lower bound (V_P a lower
// bound) is not known to saturate there: the figures past it are refused for
// their own reason.
func (cs *curveSet) saturatedAt(rate float64) bool {
	if !cs.kneeOK || rate < cs.lowerKnee {
		return false
	}
	if cs.lowerKneeIsLowerBound() {
		d, ok := valueOf(cs.decodeKnee)
		return ok && rate >= d
	}
	return true
}

// lowerKneeIsLowerBound says the lower knee is a prefill knee priced from a
// V_P known only as a lower bound: the true knee is at least it.
func (cs *curveSet) lowerKneeIsLowerBound() bool {
	a, ok := cs.prefillKnee.(whatif.Answer)
	return ok && a.Value == cs.lowerKnee && slices.Contains(a.Flags, whatif.VPLowerBound)
}

// planRateAtConcurrency is the rate at which mean, the fleet at the mean
// TTFT, holds n requests in the system on average, below the lower knee.
func planRateAtConcurrency(mean Fleet, n float64, cs *curveSet, ol float64) (ConcurrencyRate, error) {
	if !cs.kneeOK {
		return ConcurrencyRate{}, InputErrorf("traffic.classes.critical.concurrency: no knee answered to translate a concurrency below (prefill: %s; decode: %s): give a rate",
			reasonOf(cs.prefillKnee), reasonOf(cs.decodeKnee))
	}
	if !(ol > 0) {
		return ConcurrencyRate{}, InputErrorf("traffic.classes.critical.concurrency: no output length to price the time in the system at: give traffic.mix.outputTokens or a rate")
	}
	var refused whatif.Result
	w := func(rate float64) (float64, bool) {
		t, _ := mean.TTFTPoint(rate)
		tm, _ := mean.TPOTAt(rate)
		v, ok := meanTimeInSystem(t, tm, ol)
		if !ok && refused == nil {
			refused = t
			if _, tok := valueOf(t); tok {
				refused = tm
			}
		}
		return v, ok
	}
	cr, err := RateAtConcurrency(n, cs.lowerKnee, w)
	switch {
	case ConcurrencyUnpriced(err):
		return cr, InputErrorf("traffic.classes.critical.concurrency: the mean time in the system is refused (%s): give a rate", reasonOf(refused))
	case err != nil:
		return cr, InputErrorf("traffic.classes.critical.concurrency: %v", err)
	case cr.AtKnee && cr.Rate >= cs.lowerKnee && cs.lowerKneeIsLowerBound():
		// Whether the fleet saturates at a knee that is only a lower bound
		// is not known (#280).
		return cr, InputErrorf("traffic.classes.critical.concurrency: the fleet holds fewer than %g requests below its prefill knee of at least %.4g r/s, "+
			"which rests on a lower bound of V_P: the true knee may be higher, so the rate that holds them is not priced; give a rate or assume.vp", n, cs.lowerKnee)
	}
	return cr, nil
}

// meanTimeInSystem is TTFT mean + (OL - 1) x TPOT mean, the mean time a
// request spends in the system; ok false where either mean is refused.
func meanTimeInSystem(ttft, tpot whatif.Result, ol float64) (float64, bool) {
	t, tok := valueOf(ttft)
	p, pok := valueOf(tpot)
	if !tok || !pok {
		return 0, false
	}
	return t + max(ol-1, 0)*p, true
}

// reasonOf is a refusal's reason, or "answered".
func reasonOf(r whatif.Result) string {
	if u, ok := r.(whatif.Unanswerable); ok {
		return string(u.Reason)
	}
	return "answered"
}

// markers notes the markers' flags under path.
func (p *planner) markers(path string, m Markers) Markers {
	for _, c := range []struct {
		name string
		f    *Figure
	}{{"prefillKnee", m.PrefillKnee}, {"decodeKnee", m.DecodeKnee}, {"operatingCap", m.OperatingCap}} {
		if c.f != nil {
			p.note(path+"."+c.name, *c.f)
		}
	}
	return m
}

// points notes the flags of a curve's points under path.
func (p *planner) points(path string, points []Point) []Point {
	for _, pt := range points {
		p.note(path, pt.Figure)
	}
	return points
}

// line fills a TTFT line from its curve set: the floor, the curve, point A
// (at, the TTFT priced at the rate) and point B (target, the rate at the
// target).
func (p *planner) line(path string, l Line, cs *curveSet, at whatif.Result, target whatif.Result, rate float64) Line {
	l.Floor = p.note(path+".floor", cs.ttftFloor)
	l.Curve = p.points(path+".curve", cs.ttft)
	l.AtRate = RatePoint{Rate: rate, Figure: p.note(path+".atRate", figureOf(at, unitSeconds, true))}
	l.AtTarget = TargetPoint{Seconds: l.Target, Rate: p.note(path+".atTarget", figureOf(target, unitRate, false))}
	return l
}

// limitsOf is the limits at the rate: each role's, the fleet's with the cap
// and without it, and the rate's headroom under the fleet's.
func (p *planner) limitsOf(rate float64, rateSource string, ls LimitSet) Limits {
	l := Limits{Prefill: p.note("limits.prefill", figureOf(ls.Prefill, unitRate, false))}
	if ls.Decode != nil {
		d := p.note("limits.decode", figureOf(ls.Decode, unitRate, false))
		l.Decode = &d
	}
	l.Fleet = FleetLimit{Figure: p.note("limits.fleet", figureOf(ls.Fleet, unitRate, false)),
		WithoutHeadroom: p.note("limits.fleet.withoutHeadroom", figureOf(ls.WithoutHeadroom, unitRate, false)),
		Binding:         binding(ls.Prefill, ls.Decode)}
	l.Fleet.CapApplied = slices.Contains(l.Fleet.BoundBy, string(whatif.BoundOperatingPoint))
	l.Chosen = Chosen{Rate: rate, RateSource: rateSource}
	if v, ok := valueOf(ls.Fleet); ok {
		l.Chosen.Headroom = Figure{Value: ptr(v - rate), Unit: unitRate}
	} else {
		l.Chosen.Headroom = refusedFigure(l.Fleet.Refused)
	}
	return l
}

// binding is the role whose limit is lower, both on a tie; a refused role
// binds, since the fleet's limit is its refusal.
func binding(prefill, decode whatif.Result) []string {
	pv, pok := valueOf(prefill)
	if decode == nil {
		return []string{rolePrefill}
	}
	dv, dok := valueOf(decode)
	switch {
	case !pok && !dok:
		return []string{rolePrefill, roleDecode}
	case !pok:
		return []string{rolePrefill}
	case !dok:
		return []string{roleDecode}
	case pv < dv:
		return []string{rolePrefill}
	case dv < pv:
		return []string{roleDecode}
	}
	return []string{rolePrefill, roleDecode}
}

// marginal is the fleet's limit with one more replica of each role, and its
// change from fleet, the scenario's.
func (p *planner) marginal(le *limitEntry, fleet whatif.Result) Marginal {
	var m Marginal
	sc := p.sc
	for i, step := range []struct {
		path  string
		into  *MarginalStep
		count FleetCounts
	}{
		{"marginal.prefillPlusOne", &m.PrefillPlusOne, FleetCounts{Prefill: sc.Fleet.Prefill + 1, Decode: sc.Fleet.Decode}},
		{"marginal.decodePlusOne", &m.DecodePlusOne, FleetCounts{Prefill: sc.Fleet.Prefill, Decode: sc.Fleet.Decode + 1}},
	} {
		decode, prefill, limit := le.plusOne[i][0], le.plusOne[i][1], le.plusOne[i][2]
		s := MarginalStep{Fleet: step.count, Limit: p.note(step.path, figureOf(limit, unitRate, false)), Binding: binding(prefill, decode)}
		s.Limit.Extrapolated = le.plusOneExtrapolated[i]
		now, nowOK := valueOf(fleet)
		then, thenOK := valueOf(limit)
		switch {
		case nowOK && thenOK:
			s.Delta = Figure{Value: ptr(then - now), Unit: unitRate}
		case !thenOK:
			s.Delta = refusedFigure(s.Limit.Refused)
		default:
			s.Delta = figureOf(fleet, unitRate, false)
		}
		*step.into = s
	}
	return m
}

// perBucket is the "if all traffic were bucket b" view: each bucket's fleet,
// every request at the bucket's upper edge, with its own knees, curve, target
// and points. No limit reads it. A line whose edge and the mix's output
// together pass the context window, where the inputs know it, is flagged
// EdgeBeyondContext on its points: it is priced, as the model would, but
// vLLM refuses a request whose prompt and max_tokens pass --max-model-len.
func (p *planner) perBucket(ctx context.Context, k Knobs, le *limitEntry, rate float64) ([]Line, error) {
	buckets := p.sc.buckets()
	lines := make([]Line, 0, len(buckets))
	window, known := p.contextWindow()
	for _, b := range buckets {
		kb := bucketKnobs(k, b)
		fl, err := fleetFor(ctx, p.e.pricer, kb)
		if err != nil {
			return nil, err
		}
		cs, err := p.curves(ctx, kb, fl)
		if err != nil {
			return nil, err
		}
		// Each bucket's cap reads its own TTFT's knee off the bucket's rate
		// at its target, as the plan's reads the plan's (withTTFTKnee).
		cs = cs.withTTFTKnee(le.buckets[b.Name])
		path := "ttft.perBucket." + b.Name
		knees := p.markers(path+".knees", cs.markers(p.sc.Headroom))
		l := Line{Bucket: b.Name, Semantics: SemanticsAllTraffic, PromptTokens: ptr(kb.PromptTokens),
			Target: p.sc.TTFT.BucketTargets[b.Name], Knees: &knees}
		at, _ := fl.TTFTPoint(rate)
		l = p.line(path, l, cs, at, le.buckets[b.Name], rate)
		if known && float64(b.UpperTokens)+p.outputTokens(k) > window {
			l.AtRate.Figure = p.note(path+".atRate", withFlag(l.AtRate.Figure, FlagEdgeBeyondContext))
			l.AtTarget.Rate = p.note(path+".atTarget", withFlag(l.AtTarget.Rate, FlagEdgeBeyondContext))
		}
		lines = append(lines, l)
	}
	return lines, nil
}

// outputTokens is the output length a request of the scenario asks: the
// stated one, else the observed mean, else 0 where neither is known.
func (p *planner) outputTokens(k Knobs) float64 {
	if k.OutputTokens > 0 {
		return k.OutputTokens
	}
	if v := p.e.doc.Observed.OutputTokens.Value; v != nil && *v > 0 {
		return *v
	}
	return 0
}

// contextWindow is the engines' context window in tokens, from the inputs'
// TermMaxModelLen, and whether they know it.
func (p *planner) contextWindow() (float64, bool) { return contextWindowOf(&p.e.doc) }

// contextWindowOf is the engines' context window in tokens from doc's
// TermMaxModelLen, and whether doc knows it.
func contextWindowOf(doc *InputsResponse) (float64, bool) {
	for _, t := range doc.Terms {
		if t.Name == TermMaxModelLen && t.Refused == nil && t.Value != nil && *t.Value > 0 {
			return *t.Value, true
		}
	}
	return 0, false
}

// withFlag is f with flag added: on the figure, or on its refusal.
func withFlag(f Figure, flag string) Figure {
	if f.Refused != nil {
		r := *f.Refused
		r.Flags = append(slices.Clone(r.Flags), flag)
		f.Refused = &r
		return f
	}
	f.Flags = append(slices.Clone(f.Flags), flag)
	return f
}

// validatePlan sets the envelope's verdict on the figures a plan reads: the
// knees, the TTFT at the rate and the rate at its target, the TPOT's two
// points, and the limits. A marginal step is another fleet's, and carries
// none.
func validatePlan(out *PlanResponse, k Knobs, c whatif.FigureClass, cs *curveSet, rate float64) {
	m := out.TTFT.Markers
	if m.PrefillKnee != nil {
		*m.PrefillKnee = validate(*m.PrefillKnee, whatif.FigurePrefillKnee, 0, c, 0)
	}
	if m.DecodeKnee != nil {
		*m.DecodeKnee = validate(*m.DecodeKnee, whatif.FigureDecodeKnee, 0, c, 0)
	}
	q := k.TTFTPercentile
	knee := 0.0
	if cs.kneeOK {
		knee = cs.lowerKnee
	}
	l := &out.TTFT.Line
	l.AtRate.Figure = validate(l.AtRate.Figure, whatif.FigureTTFT, q, c, shareOf(rate, knee))
	l.AtTarget.Rate = validateRate(l.AtTarget.Rate, q, c, knee)
	if t := out.TPOT; t != nil {
		kind := whatif.FigureMeanTPOT
		if k.TPOTPercentile != 0 {
			kind = whatif.FigurePercentileTPOT
		}
		dk, _ := valueOf(cs.decodeKnee)
		t.AtRate.Figure = validate(t.AtRate.Figure, kind, k.TPOTPercentile, c, shareOf(rate, dk))
		t.AtTarget.Rate = validate(t.AtTarget.Rate, whatif.FigureRateAtTPOT, 0, c, 0)
	}
	lim := &out.Limits
	lim.Prefill = validateRate(lim.Prefill, q, c, knee)
	if lim.Decode != nil {
		*lim.Decode = validate(*lim.Decode, whatif.FigureRateAtTPOT, 0, c, 0)
	}
	lim.Fleet.Figure = validateRate(lim.Fleet.Figure, q, c, knee)
	lim.Fleet.WithoutHeadroom = validateRate(lim.Fleet.WithoutHeadroom, q, c, knee)
}

// cacheID is the inputs id the plan's curves and limits are cached under:
// e's, with the models at a day plan's bucket named beside it.
func (p *planner) cacheID() string {
	if p.modelsKey == "" {
		return p.e.id
	}
	return p.e.id + "|" + p.modelsKey
}

// ttftModel is the experimental TTFT model the plan prices with, nil for
// none.
func (p *planner) ttftModel() *mainMixture {
	if p.models == nil {
		return nil
	}
	return p.models.ttft
}

// tpotModel is the experimental TPOT model the plan prices with, nil for
// none.
func (p *planner) tpotModel() *mainTPOT {
	if p.models == nil {
		return nil
	}
	return p.models.tpot
}
