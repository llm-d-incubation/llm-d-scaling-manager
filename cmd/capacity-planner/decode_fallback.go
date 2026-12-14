package main

import (
	"fmt"
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// applyFallbackLine prices a decode variant whose tracker fitted no line of
// its own, or only one on the default intercept, on the decode fallback
// line (fallback, saturation.SwitchDecodeFallbackLine, itl.FallbackLine):
// through the floor read below the band, with the slope of the window's
// readings about it. A fleet held at a narrow fill (0.16 to 0.27 on a
// production P/D decode) never spans the 0.30 the tracker's fit needs, and
// the planner priced no decode count at any SLO there; the rule is that it
// always answers, so it prices one and says how far off it may be: every
// figure on it is flagged whatif.DecodeFallbackLine and carries the band
// whatif.DecodeFallbackBand calibrates (fallbackEstimate), or, by class
// (byClass, saturation.SwitchDecodeFallbackBandByClass), the band of its
// decode engine's MoE class (whatif.DecodeFallbackBandFor).
//
// Where the fallback refuses for want of readings -- fewer than
// itl.FallbackMinReadings: a cold start -- and classPrior is set
// (saturation.SwitchDecodeClassPrior), the variant is priced on its
// class's prior through its latest readings (whatif.DecodeClassPriorLine),
// flagged whatif.DecodeClassPrior with the prior's rate band: the
// controller's cold start prices on the same prior. A window of enough
// readings whose fallback line refuses, or is off, is priced on the prior
// through those readings as well, with classPrior set: a refusal answered
// at the bound sizes nothing. With markStacked
// (saturation.SwitchDecodeClassPriorStacked) a window whose readings stack
// at one fill (itl.ReadingsSpread under itl.FallbackStackedSpread) is
// marked so (pricedVariant.priorStacked): their spread says nothing of a
// slope. Wherever no reading gives an anchor -- a cold start
// that read none, or readings stacked at one fill -- the prior runs through
// the floor read below the band (whatif.DecodeClassPriorLineOr), so that a
// decode whose window read its floor and nothing else is still priced,
// flagged, within the prior's band: the planner always answers.
//
// A window that read no ITL at a fill at all -- not a reading, not a floor:
// a decode that ran its sequences too short, or too few, for the tracker
// to read one -- still measured its requests' TPOT (tpotFloor,
// measuredTPOTFloor). Where its engine config was read (vs.Params) the
// prior runs through that floor put at fill 0: each reading is at some
// fill, and the line through it at fill 0 lies at or above the variant's
// own at every fill, the safe end. The band is the prior's, widened by the
// line's rise from empty to full (1 + Ratio), the fill the TPOT was
// measured at being unknown. Where every source read fewer cycles than a
// floor needs (itl.BelowBandMinReadings) the line runs through the largest
// of the most it read (measuredTPOT): each is at or above the engine's
// floor, so the largest is the safe end, and the answer says how few it
// was read from (pricedVariant.priorTPOTShort). With no engine config there is no class to
// read a prior for, and the bucket is answered at the bound
// (whatifapi's answerRefusedBucket).
//
// An aggregated variant (RoleBoth) with no line at all -- its engines read
// no ITL at a fill, and publish no TPOT histogram -- takes that last path
// alone: the prior through the floor of the mean ITL its engines measured
// (measuredTPOTFloor, State.EngineITLMeans), which holds the prefill its
// steps interleave, so it is priced on its class's prior where it was
// answered at the bound. The fallback line and a prior through readings
// read decode's own steps, which an aggregated variant does not have.
//
// A line the caller stated B for (--assume-itl-b) is priced as stated, an
// aggregated variant's line carries the prefill it interleaves and is left
// as it is, and a variant whose window reads no line either stays refused.
func (pv *pricedVariant) applyFallbackLine(fallback, byClass, classPrior, markStacked bool, tpot tpotFigure) {
	vs := &pv.state
	role := domain.CanonicalRole(vs.Role)
	agg := role == domain.RoleBoth
	switch {
	case role != domain.RoleDecode && !agg, pv.itlB.Applied:
		return
	case agg && !vs.Line.IsZero():
		return
	case !vs.Line.IsZero() && !whatif.OnDefaultB(vs.Tier, vs.Line):
		return
	}
	moe := whatif.MoEClassName(vs.Params.MoEClass())
	if fallback && !agg {
		floor := itl.Observation{K: vs.BelowBandFill, ITLSec: vs.BelowBandITL}
		fit, ok := itl.FallbackLine(floor, vs.Readings.All)
		var held *learnreplay.FallbackHold
		if h := vs.FallbackHold; !ok && !h.IsZero() {
			// The readings left give none: the last line they gave stands
			// (learnreplay.FallbackHold), on the readings it was fitted on.
			if fit, ok = itl.FallbackLine(h.Floor, h.Readings); ok {
				held = &h
			}
		}
		if ok {
			pv.onLine(fit.Model)
			pv.fallback, pv.fallbackHeld = &fit, held
			if held != nil {
				vs.LineReadings = held.Readings
			}
			if byClass {
				b := whatif.DecodeFallbackBandFor(moe)
				pv.decodeBand, pv.edgeBand = &b, edgeBandFor(moe, b)
			} else {
				// The figures carry the pooled band (decodeBand nil), and the
				// line still stops at the class's edge: without one it was
				// read to the batch cap, 256 sequences a replica on a GLM-5.3
				// P/D decode whose busiest cycle ran 8.8. The edge still reads
				// the class's rows (whatif.MeasuredSequencesBand), and adds the
				// pooled fallback band (whatif.DecodeFallbackBand) as the
				// line's own; the controller does not add it (it passes the
				// prior's band). Being the widest, the pooled band decides the
				// edge only where both class rows are missing, and then the
				// planner reads past the data where the controller does not.
				pv.edgeBand = edgeBandFor(moe, whatif.DecodeFallbackBand)
			}
			return
		}
	}
	stacked := markStacked && itl.ReadingsSpread(vs.Readings.All) < itl.FallbackStackedSpread
	if !classPrior {
		return
	}
	p, ok := whatif.DecodeClassPriorFor(moe)
	if !ok {
		return
	}
	// Its Ratio pooled over the windows a seed carried (C39), as the
	// controller's (saturation.SaturationAnalyzer.PooledClassPrior).
	p, _ = whatif.PooledDecodePrior(p, vs.PriorWindows, vs.Hardware, vs.PriorRun)
	// Where the readings give no anchor (a cold start that read none), the
	// prior runs through the floor read below the band: the planner always
	// answers, and the floor is the variant's own measurement.
	var (
		m      itl.Model
		anchor itl.Observation
	)
	ok = false
	if !agg {
		m, anchor, ok = whatif.DecodeClassPriorLineOr(p, vs.Readings.All, itl.Observation{K: vs.BelowBandFill, ITLSec: vs.BelowBandITL})
	}
	onTPOT := false
	if !ok && vs.Params != nil {
		anchor = itl.Observation{ITLSec: tpot.sec}
		m, ok = itl.PriorLine(p.Ratio, anchor)
		onTPOT = ok
	}
	if !ok {
		return
	}
	pv.onLine(m)
	pv.prior, pv.priorAnchor, pv.priorStacked = &p, anchor, stacked
	// An aggregated variant is never on the fallback line (it reads decode's
	// own steps), and its prior runs through the TPOT's floor, whose words
	// say so (priorOnTPOT): neither "too few" nor "the fallback line is off"
	// is its reason.
	if n := itl.UsableReadings(vs.Readings.All); n >= itl.FallbackMinReadings && !stacked && !agg {
		pv.priorReadings, pv.priorFallbackOff = n, !fallback
	}
	_, _, fromReadings := whatif.DecodeClassPriorLine(p, vs.Readings.All)
	pv.priorOnFloor, pv.priorOnTPOT = !fromReadings && !onTPOT, onTPOT
	if onTPOT {
		pv.priorTPOTShort = tpot.short
	}
	b := p.Rate
	if onTPOT {
		b.Factor *= 1 + p.Ratio
	}
	// The edge reads the prior's own band, never the figures' widened one,
	// and no further than the class's fallback line would (edgeBandFor):
	// the same edge the fallback line carries, and the controller's.
	pv.decodeBand, pv.edgeBand = &b, edgeBandFor(moe, p.Rate)
}

// edgeBandFor is the band the measured-sequences ceiling is read past the
// data by on a line not fitted on the variant's own readings, line being
// the band of the line it is priced on: whatif.MeasuredSequencesBand, the
// narrowest of the class prior's rate band, the class's fallback band and
// line. The controller holds its mu on the prior to the same edge
// (saturation's priorAtMeasuredSequences).
//
// Read at the line's own band, the same fleet's edge moved with the line:
// the fallback line's band is wider than the prior's (1.39 against 1.152
// on class moe-ep), so a fleet priced on it, as a held fallback line
// prices a window whose readings aged out, was read 21% further past the
// busiest cycle it ran than one on the prior. On the evening GLM-5.3 day
// plan that sized the short-prompt buckets at 12 sequences a replica where
// the router measured TPOT rising 0.26 ms a sequence and the 11 ms target
// was met at 10.7, and asked two decode replicas fewer than that line. A
// less certain line is not read further past the data than a more certain
// one.
func edgeBandFor(moe string, line whatif.FallbackBand) *whatif.FallbackBand {
	return whatif.MeasuredSequencesBand(moe, &line)
}

// edgeBandWords says where no band calibrates the decode's measured-
// sequences edge (whatif.EdgeBandUncalibrated): the edge stands at the most
// measured, and a fleet held there never moves it. "" otherwise.
func (pv pricedVariant) edgeBandWords() string {
	if !whatif.EdgeBandUncalibrated(pv.edgeBand) || !(pv.decode.Measured.Most > 0) {
		return ""
	}
	return fmt.Sprintf("decode edge at %.3g sequences a replica, the most measured, at least one: no class band, the prior's, the fallback line's or the line's own, "+
		"is a factor above 1, so no figure is read past the data, and a fleet held there will not run more to move it; check the class tables",
		pv.decode.Measured.Ceiling())
}

// measuredTPOTFloor is the floor of the per-request TPOT st's window
// measured, in seconds: the itl.BelowBandFloor of each cycle's mean, read
// off the router's windows, else the decode engines' (as
// learnreplay.State.TPOTWindows falls back), else the engines' mean ITL of
// each cycle (State.EngineITLMeans: an aggregated fleet's engines publish
// no TPOT histogram). A TPOT is the mean ITL of a request's decode, so its
// low quantile is an upper bound on the engine's floor, as the floor below
// the band is. 0 with fewer than itl.BelowBandMinReadings cycles of any
// one source.
func measuredTPOTFloor(st *learnreplay.State) float64 {
	for _, ws := range [][]whatif.TPOTWindow{st.TPOTWindows, st.EngineTPOTWindows} {
		means := make([]float64, 0, len(ws))
		for _, w := range ws {
			if w.Count > 0 && w.Sum > 0 && whatif.Finite(w.Sum/w.Count) {
				means = append(means, w.Sum/w.Count)
			}
		}
		if f := itl.BelowBandFloor(means); f > 0 {
			return f
		}
	}
	return itl.BelowBandFloor(st.EngineITLMeans)
}

// tpotFigure is the per-request TPOT the class prior's line runs through
// where a window read no ITL at a fill: sec, in seconds, and short, how
// many cycles it was read from where they were fewer than a floor needs.
type tpotFigure struct {
	sec   float64
	short int
}

// measuredTPOT is measuredTPOTFloor where a source read enough cycles for
// one; else the largest of the cycles' means of the source that read the
// most (router windows, then the decode engines', then the engines' mean
// ITL), short being how many. Each mean is at or above the engine's floor,
// so the largest is the safe end of so few. Zero where no source read one.
func measuredTPOT(st *learnreplay.State) tpotFigure {
	if f := measuredTPOTFloor(st); f > 0 {
		return tpotFigure{sec: f}
	}
	var best []float64
	for _, ws := range [][]whatif.TPOTWindow{st.TPOTWindows, st.EngineTPOTWindows} {
		var means []float64
		for _, w := range ws {
			if w.Count > 0 && w.Sum > 0 && whatif.Finite(w.Sum/w.Count) {
				means = append(means, w.Sum/w.Count)
			}
		}
		if len(means) > len(best) {
			best = means
		}
	}
	var itls []float64
	for _, x := range st.EngineITLMeans {
		if x > 0 && whatif.Finite(x) {
			itls = append(itls, x)
		}
	}
	if len(itls) > len(best) {
		best = itls
	}
	if len(best) == 0 {
		return tpotFigure{}
	}
	return tpotFigure{sec: slices.Max(best), short: len(best)}
}

// onLine puts the variant on line m, a line its tracker did not fit
// (TierFallback): the bands resample a line the tracker fitted, and this
// one it did not, so its band is the calibrated one, not a bootstrap.
func (pv *pricedVariant) onLine(m itl.Model) {
	vs := &pv.state
	vs.Line, vs.Tier, vs.BorrowedFrom = m, whatif.TierFallback, ""
	vs.LineReadings, vs.Refitted = vs.Readings.All, false
	vs.BatchFit, vs.LineLift = whatif.BatchFit{}, 0
}

// fallbackWords is the decode fallback line, or the class prior, in words,
// for the answer's assumed list; empty where the variant is priced on its
// own line.
func (pv pricedVariant) fallbackWords() string {
	band := whatif.DecodeFallbackBand
	if pv.decodeBand != nil {
		band = *pv.decodeBand
	}
	if p := pv.prior; p != nil {
		cell := "every class pooled"
		if p.Cell != "" {
			cell = "class M=" + p.Cell
		}
		why := "too few readings for the fallback line"
		switch {
		case pv.priorReadings > 0 && pv.priorFallbackOff:
			why = fmt.Sprintf("no line of its own prices from its %d readings, and the fallback line is off", pv.priorReadings)
		case pv.priorReadings > 0:
			why = fmt.Sprintf("the fallback line gave none from its %d readings", pv.priorReadings)
		}
		if pv.priorStacked {
			why = fmt.Sprintf("the readings stack at one fill (spread under %.2f), so the fallback line reads no slope", itl.FallbackStackedSpread)
		}
		through := "the latest readings"
		switch {
		case pv.priorOnFloor:
			through = "the floor read below the band"
		case pv.priorOnTPOT:
			why = "the window read no ITL at a fill, so the line runs through the floor of the TPOT it measured, put at fill 0, and the band is widened by the line's rise to a full cache"
			through = "the measured TPOT's floor"
			if n := pv.priorTPOTShort; n > 0 {
				why = fmt.Sprintf("the window read no ITL at a fill, and only %d cycles of TPOT, under the %d a floor needs, so the line runs through the largest of them, put at fill 0, and the band is widened by the line's rise to a full cache",
					n, itl.BelowBandMinReadings)
				through = "the largest TPOT measured"
			}
		}
		return fmt.Sprintf("decode line B %s, slope %s per unit of fill, from the class prior (%s, slope over intercept %.3g) through %s (%s at fill %.2f); "+
			"%s; every decode figure on it is provisional, %s",
			ms(pv.state.Line.B), ms(pv.state.Line.A), cell, p.Ratio, through, ms(pv.priorAnchor.ITLSec), pv.priorAnchor.K, why, band.Words())
	}
	f := pv.fallback
	if f == nil {
		return ""
	}
	floor := itl.Observation{K: pv.state.BelowBandFill, ITLSec: pv.state.BelowBandITL}
	held := ""
	if h := pv.fallbackHeld; h != nil {
		floor = h.Floor
		held = fmt.Sprintf("; held from %s UTC: the readings it was fitted on aged out of the window (%s after each was taken), and none taken since gives a line",
			h.At.UTC().Format("15:04:05"), itl.DefaultObservationMaxAge)
	}
	from := fmt.Sprintf("through the floor read below the band (%s at fill %.2f), its slope from %d readings about it",
		ms(floor.ITLSec), floor.K, f.Readings)
	if f.Source == itl.FallbackFromReadings {
		from = fmt.Sprintf("the least-squares line of %d readings, no floor below the band giving one", f.Readings)
	}
	return fmt.Sprintf("decode line B %s, slope %s per unit of fill (standard error %s), %s over a fill spread of %.2f, under the %.2f a full fit needs%s; "+
		"every decode figure on it is provisional, %s",
		ms(f.Model.B), ms(f.Model.A), ms(f.SlopeError), from, f.Spread, itl.DefaultMinKSpread, held, band.Words())
}
