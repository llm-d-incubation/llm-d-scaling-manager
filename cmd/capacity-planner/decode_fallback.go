package main

import (
	"fmt"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// applyFallbackLine prices a decode variant whose tracker fitted no line of
// its own, or only one on the default intercept, on the decode fallback
// line (saturation.SwitchDecodeFallbackLine, itl.FallbackLine): through
// the floor read below the band, with the slope of the window's readings
// about it. A fleet held at a narrow fill (0.16 to 0.27 on a production P/D
// decode) never spans the 0.30 the tracker's fit needs, and the planner
// priced no decode count at any SLO there; the rule is that it always
// answers, so it prices one and says how far off it may be: every figure
// on it is flagged whatif.DecodeFallbackLine and carries the band
// whatif.DecodeFallbackBand calibrates (fallbackEstimate).
//
// A line the caller stated B for (--assume-itl-b) is priced as stated, an
// aggregated variant's line carries the prefill it interleaves and is left
// as it is, and a variant whose window reads no line either stays refused.
func (pv *pricedVariant) applyFallbackLine() {
	vs := &pv.state
	switch {
	case domain.CanonicalRole(vs.Role) != domain.RoleDecode, pv.itlB.Applied:
		return
	case !vs.Line.IsZero() && !whatif.OnDefaultB(vs.Tier, vs.Line):
		return
	}
	floor := itl.Observation{K: vs.BelowBandFill, ITLSec: vs.BelowBandITL}
	fit, ok := itl.FallbackLine(floor, vs.Readings.All)
	if !ok {
		return
	}
	vs.Line, vs.Tier, vs.BorrowedFrom = fit.Model, whatif.TierFallback, ""
	// The bands resample a line the tracker fitted: this one it did not,
	// so its band is the calibrated one, not a bootstrap.
	vs.LineReadings, vs.Refitted = vs.Readings.All, false
	vs.BatchFit, vs.LineLift = whatif.BatchFit{}, 0
	pv.fallback = &fit
}

// fallbackWords is the decode fallback line in words, for the answer's
// assumed list; empty where the variant is priced on its own line.
func (pv pricedVariant) fallbackWords() string {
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
		ms(f.Model.B), ms(f.Model.A), ms(f.SlopeError), from, f.Spread, itl.DefaultMinKSpread, whatif.DecodeFallbackBand.Words())
}
