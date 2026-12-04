package main

import (
	"math"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// carriedStructure is the slow structure of a windowFitter's fits, carried
// from fit to fit with exponential forgetting: each decode variant's line
// (A and B, as the window prices it: its own line, or the decode fallback
// line), and each prefill variant's V_P and share. A fit reads a short
// trailing window, so its structure moves with what that window happened to
// hold; the carried structure is every fit's, each weighted by the readings
// it was read from and by its age, halved every halfLife. A fit is then
// priced on the carried structure, at its own window's level (rate, shape
// and the rest are the window's, and the count each cycle's).
//
// A figure is carried only where the window read one: a window with no line,
// or a refused V_P, stays as the window says, and a held or borrowed line
// (read from no readings of the window's own) teaches nothing. It is updated
// by the fitter's jobs, one at a time, and read by none other.
type carriedStructure struct {
	halfLife time.Duration
	at       time.Time
	lines    map[string]*carriedLine
	prefill  map[string]*carriedPrefill
}

// carriedLine is one decode variant's carried line.
type carriedLine struct{ a, b forgetting }

// carriedPrefill is one prefill variant's carried V_P and share.
type carriedPrefill struct{ vp, share forgetting }

// forgetting is a weighted mean that forgets: value is sum over weight, and
// both are scaled by the same decay as time passes.
type forgetting struct{ sum, weight float64 }

// add decays the mean by decay, then adds x at weight w.
func (f *forgetting) add(decay, w, x float64) {
	f.sum, f.weight = f.sum*decay+w*x, f.weight*decay+w
}

// decay scales the mean's weight by decay without adding anything.
func (f *forgetting) decay(decay float64) {
	f.sum, f.weight = f.sum*decay, f.weight*decay
}

// value is the mean; false with no weight.
func (f forgetting) value() (float64, bool) {
	if !(f.weight > 0) {
		return 0, false
	}
	return f.sum / f.weight, true
}

// newCarriedStructure carries a fitter's structure at halfLife; nil (no
// carry: each fit priced on its own window) where halfLife is not above 0.
func newCarriedStructure(halfLife time.Duration) *carriedStructure {
	if halfLife <= 0 {
		return nil
	}
	return &carriedStructure{halfLife: halfLife, lines: map[string]*carriedLine{}, prefill: map[string]*carriedPrefill{}}
}

// decayTo is the factor the carried weights are scaled by from the last
// update to at: 2^(-elapsed/halfLife), 1 at the first update or for a time
// at or before the last.
func (c *carriedStructure) decayTo(at time.Time) float64 {
	if c.at.IsZero() || !at.After(c.at) {
		return 1
	}
	return math.Exp2(-float64(at.Sub(c.at)) / float64(c.halfLife))
}

// update adds the structure the fit read at at, from st, the state its
// window was replayed to.
func (c *carriedStructure) update(at time.Time, st *learnreplay.State) {
	d := c.decayTo(at)
	if at.After(c.at) {
		c.at = at
	}
	for _, cl := range c.lines {
		cl.a.decay(d)
		cl.b.decay(d)
	}
	for _, cp := range c.prefill {
		cp.vp.decay(d)
		cp.share.decay(d)
	}
	for _, vs := range st.Variants {
		line, w, ok := windowLine(st, vs)
		if !ok {
			continue
		}
		cl := c.lines[vs.Variant]
		if cl == nil {
			cl = &carriedLine{}
			c.lines[vs.Variant] = cl
		}
		cl.a.add(1, w, line.A)
		cl.b.add(1, w, line.B)
	}
	for _, ps := range st.Prefill {
		cp := c.prefill[ps.Variant]
		if cp == nil {
			cp = &carriedPrefill{}
			c.prefill[ps.Variant] = cp
		}
		if vpRead(ps) {
			cp.vp.add(1, float64(max(ps.Estimate.VPSamples, 1)), ps.Estimate.VP)
		}
		if ps.RawShare > 0 && !math.IsInf(ps.RawShare, 0) {
			cp.share.add(1, 1, ps.RawShare)
		}
	}
}

// windowLine is the line decode variant vs is priced on in st, as
// answerFlags.decodeVariants reads it (its own, or the decode fallback
// line), and the readings it was read from as its weight; false for a
// prefill variant, a window with no valid line, or a line read from none of
// the window's readings.
func windowLine(st *learnreplay.State, vs learnreplay.VariantState) (itl.Model, float64, bool) {
	if domain.CanonicalRole(vs.Role) == domain.RolePrefill {
		return itl.Model{}, 0, false
	}
	pv := pricedVariant{state: vs}
	if st.DecodeFallbackLine {
		pv.applyFallbackLine()
	}
	line, n := pv.state.Line, len(pv.state.Readings.All)
	if line.IsZero() || !itl.ValidModel(line.A, line.B) || n == 0 {
		return itl.Model{}, 0, false
	}
	return line, float64(n), true
}

// vpRead is whether ps holds a V_P read from its window: above 0, finite,
// not refused and not only a lower bound.
func vpRead(ps learnreplay.PrefillState) bool {
	e := ps.Estimate
	return ps.EstimateRead && e.VP > 0 && !math.IsInf(e.VP, 0) && e.VPRefused == "" && !e.VPLowerBound
}

// fit adds the structure res was resolved to at at, and prices res on the
// carried structure (apply). A res not priced by a servedState is left as it
// is.
func (c *carriedStructure) fit(at time.Time, res *whatifapi.Resolved) {
	ss, ok := res.Pricer.(*servedState)
	if !ok || ss.st == nil {
		return
	}
	c.update(at, ss.st)
	c.apply(res)
}

// apply prices res on the carried structure: a copy of its pricer whose
// decode variants are priced on their carried lines (where the window
// prices a line of its own) and whose prefill variants read their carried
// V_P and share (where the window read one). res is left as it is where it
// was not priced by a servedState.
func (c *carriedStructure) apply(res *whatifapi.Resolved) {
	ss, ok := res.Pricer.(*servedState)
	if !ok || ss.st == nil {
		return
	}
	out := *ss
	st := *ss.st
	out.carriedLines = map[string]itl.Model{}
	for v, cl := range c.lines {
		a, okA := cl.a.value()
		b, okB := cl.b.value()
		if okA && okB && itl.ValidModel(a, b) {
			out.carriedLines[v] = itl.Model{A: a, B: b}
		}
	}
	st.Prefill = slices.Clone(st.Prefill)
	for i := range st.Prefill {
		ps := &st.Prefill[i]
		cp := c.prefill[ps.Variant]
		if cp == nil {
			continue
		}
		if vp, ok := cp.vp.value(); ok && vpRead(*ps) {
			ps.Estimate.VP = vp
		}
		if sh, ok := cp.share.value(); ok && ps.RawShare > 0 {
			ps.RawShare = sh
		}
	}
	out.st = &st
	res.Pricer = &out
}
