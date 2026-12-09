package main

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// plannerTPOTAnalyticTail is --tpot-analytic-tail's default: off. The
// replay's analyzers run slo.SwitchTPOTAnalyticTail on
// (learnreplay.PlannerSwitches), but the CLI's percentile figures move the
// frozen staircase scores and the backtest goldens, and the API's figures
// (whatifapi) are not wired yet, so the CLI's own default waits for a scored
// check and the API port (docs/plans/engine/model-port-1208.md, section 5).
const plannerTPOTAnalyticTail = false

// tpotAnalyticTailFlag is the flag's name.
const tpotAnalyticTailFlag = "tpot-analytic-tail"

// tpotAnalyticTailUsage is the flag's help.
const tpotAnalyticTailUsage = "price a TPOT percentile on the decode's analytic tail (R_q from the line, the fill and, on a speculating " +
	"engine, k and the measured acceptance, with a calibrated margin; flag AnalyticTPOTTail) in place of an R_q read off the TPOT " +
	"histograms; --assume-tpot-ratio still wins. Off by default"

// analyticTail is pv's analytic decode tail for percentile q: its line and
// KV capacity, the KV its decode holds a running sequence at
// (whatif.Decode.KVPerRequest, so R_q is read at the sequences the
// Decode's own fill holds: C36's one mean), the shape's output, and, on a
// speculating engine, k and the accepted drafts a step its rows measured.
// forward prices the tail at m = 0 (whatif.AnalyticTail.Centre): the TPOT
// predicted at a load; the inverse keeps the margin. ok is false with the
// switch off, for the mean (q outside (0, 1)), where the ratio was assumed
// (--assume-tpot-ratio, which the caller's word sets), or where the tail
// cannot price (no line, no capacity).
func (pv pricedVariant) analyticTail(q float64, r resolvedRatio, forward bool) (whatif.TPOTRatio, bool) {
	if !pv.analytic || !(q > 0 && q < 1) || r.ratio.Assumed {
		return whatif.TPOTRatio{}, false
	}
	spec := whatif.SpecDecode{Tokens: pv.state.Params.SpeculativeTokens(), Accepted: pv.state.SpecAccepted}
	t := whatif.NewAnalyticTail(pv.decode, q, pv.decode.KVPerRequest, pv.shape.AvgOutputTokens, spec)
	if !t.Valid() {
		return whatif.TPOTRatio{}, false
	}
	if forward {
		t = t.Centre()
	}
	return whatif.TPOTRatio{Analytic: &t}, true
}

// withAnalyticTail is query and r with the percentile target priced on pv's
// analytic tail where analyticTail gives one, unchanged otherwise: at m = 0
// for a forward question (forward), with the margin for an inverse one. The
// tail replaces the histograms' R_q and its refusal: it needs no TPOT
// histogram.
func (pv pricedVariant) withAnalyticTail(target *whatif.TPOTTarget, r resolvedRatio, forward bool) (*whatif.TPOTTarget, resolvedRatio) {
	if target == nil {
		return nil, r
	}
	ratio, ok := pv.analyticTail(target.Percentile, r, forward)
	if !ok {
		return target, r
	}
	t := *target
	t.Ratio = ratio
	return &t, resolvedRatio{ratio: ratio}
}
