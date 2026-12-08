package main

import (
	"fmt"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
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
// readings that gives no line with a positive slope is evidence against
// any line, and stays refused: the prior does not overrule it. With
// stacked (saturation.SwitchDecodeClassPriorStacked) a window whose readings
// stack at one fill (itl.ReadingsSpread under itl.FallbackStackedSpread)
// is not such evidence: their spread says nothing of a slope, so the prior
// stands in there too, anchored on the floor below the band where no
// reading gives an anchor (whatif.DecodeClassPriorLineOr).
//
// A line the caller stated B for (--assume-itl-b) is priced as stated, an
// aggregated variant's line carries the prefill it interleaves and is left
// as it is, and a variant whose window reads no line either stays refused.
func (pv *pricedVariant) applyFallbackLine(fallback, byClass, classPrior, stacked bool) {
	vs := &pv.state
	switch {
	case domain.CanonicalRole(vs.Role) != domain.RoleDecode, pv.itlB.Applied:
		return
	case !vs.Line.IsZero() && !whatif.OnDefaultB(vs.Tier, vs.Line):
		return
	}
	moe := whatif.MoEClassName(vs.Params.MoEClass())
	if fallback {
		floor := itl.Observation{K: vs.BelowBandFill, ITLSec: vs.BelowBandITL}
		if fit, ok := itl.FallbackLine(floor, vs.Readings.All); ok {
			pv.onLine(fit.Model)
			pv.fallback = &fit
			if byClass {
				b := whatif.DecodeFallbackBandFor(moe)
				pv.decodeBand = &b
			}
			return
		}
	}
	stacked = stacked && itl.ReadingsSpread(vs.Readings.All) < itl.FallbackStackedSpread
	if !classPrior || itl.UsableReadings(vs.Readings.All) >= itl.FallbackMinReadings && !stacked {
		return
	}
	p, ok := whatif.DecodeClassPriorFor(moe)
	if !ok {
		return
	}
	// Its Ratio pooled over the windows a seed carried (C39), as the
	// controller's (saturation.SaturationAnalyzer.PooledClassPrior).
	p, _ = whatif.PooledDecodePrior(p, vs.PriorWindows, vs.Hardware, vs.PriorRun)
	m, anchor, ok := whatif.DecodeClassPriorLine(p, vs.Readings.All)
	if !ok && stacked {
		m, anchor, ok = whatif.DecodeClassPriorLineOr(p, vs.Readings.All, itl.Observation{K: vs.BelowBandFill, ITLSec: vs.BelowBandITL})
	}
	if !ok {
		return
	}
	pv.onLine(m)
	pv.prior, pv.priorAnchor, pv.priorStacked = &p, anchor, stacked
	b := p.Rate
	pv.decodeBand = &b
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
		if pv.priorStacked {
			why = fmt.Sprintf("the readings stack at one fill (spread under %.2f), so the fallback line reads no slope", itl.FallbackStackedSpread)
		}
		return fmt.Sprintf("decode line B %s, slope %s per unit of fill, from the class prior (%s, slope over intercept %.3g) through the latest readings (%s at fill %.2f); "+
			"%s; every decode figure on it is provisional, within %s",
			ms(pv.state.Line.B), ms(pv.state.Line.A), cell, p.Ratio, ms(pv.priorAnchor.ITLSec), pv.priorAnchor.K, why, band.Words())
	}
	f := pv.fallback
	if f == nil {
		return ""
	}
	from := fmt.Sprintf("through the floor read below the band (%s at fill %.2f), its slope from %d readings about it",
		ms(pv.state.BelowBandITL), pv.state.BelowBandFill, f.Readings)
	if f.Source == itl.FallbackFromReadings {
		from = fmt.Sprintf("the least-squares line of %d readings, no floor below the band giving one", f.Readings)
	}
	return fmt.Sprintf("decode line B %s, slope %s per unit of fill (standard error %s), %s over a fill spread of %.2f, under the %.2f a full fit needs; "+
		"every decode figure on it is provisional, within %s",
		ms(f.Model.B), ms(f.Model.A), ms(f.SlopeError), from, f.Spread, itl.DefaultMinKSpread, band.Words())
}
