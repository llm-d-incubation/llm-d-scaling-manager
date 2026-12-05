package whatif

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// The decode class prior (saturation.SwitchDecodeClassPrior): the line a
// decode variant is priced on from its first cycle, with no learned state,
// no line of its own, none to borrow and none its readings fit. The always
// answer rule: a cold start prices decode, with a band, and errs safe.
//
// The prior is one shape number per model class, the slope over the
// intercept of the class's full lines (DecodePrior.Ratio), read off
// the development recordings by a pre-registered calibration; the level is
// the variant's own, the live measurement the line is anchored at
// (itl.PriorAnchor, itl.PriorLine). So no model's line is a constant here:
// only how steeply a class's ITL rises with its fill, over its own floor.
//
// Its two bands are calibrated on the same recordings, each cluster left
// out in turn: Rate, the planner's per-replica rate at a TPOT target on the
// prior line against the full line's (as DecodeFallbackBand), and Mu, the
// ITL at the controller's pricing fill against the full line's, which the
// derived mu is divided by. The controller prices a cold start at the band's
// safe end, mu over Mu.Factor, so its count under-asks only where the full
// line lies outside the band.

// EstimateDecodeClassPrior is the source of a decode figure priced on the
// decode class prior (DecodeClassPriorLine).
const EstimateDecodeClassPrior EstimateSource = "decode-class-prior"

// DecodePrior is one model class's prior: Cell, the decode engine's
// MoE class (the class table's M; "" pools every class), Ratio the median
// over its recording clusters of each cluster's median slope over
// intercept, per unit of fill, and the bands of the figures it prices
// (Rate) and of the controller's derived mu (Mu).
type DecodePrior struct {
	Cell  string
	Ratio float64
	Rate  FallbackBand
	Mu    FallbackBand
}

// DecodeClassPriors is the prior per model class and the pooled one
// (Cell ""), calibrated under a pre-registration on every development
// recording with a full decode line (issue
// llm-d-incubation/llm-d-scaling-manager#638's set). A class of fewer than
// MinCalibrationClusters clusters ships its own figures, its bands marked
// wide (FallbackBand.Wide).
//
// Scored once, 2026-12-04, on the line the planner prices decode on, the
// ITL mean-fill line with its slope-error gate
// (saturation.SwitchITLLineMeanFillSEGate): 38 recordings in 25 clusters
// with at least 10 sampled cycles of a full decode line (of 62 recordings
// in 31 clusters run). Each band is e to the cluster-weighted 90th
// percentile of the absolute log error; held out, each cluster's figures
// scored against the ratio and factor of the others. The bias, the median
// log ratio of the prior's figure to the full line's, is reported and not
// re-centred on.
//
//   - moe-ep, 5 clusters (P/D MoE decode with expert parallelism): the
//     clusters' ratios 3.0 to 3.6. Held out, the rate band held 0.90 and
//     the mu band 0.90.
//   - unknown, 20 clusters (lab engines whose config was not read, small
//     and 32B dense): ratios 1.1 to 22.3; held out 0.88 either band.
//   - pooled, 25 clusters: the row a class with none of its own reads
//     (dense and moe-tp: no development recording read its config as
//     either).
//
// On the line before the gate the same rules gave moe-ep 0.65 on three
// clusters (rate 1.95, mu 1.41, held out 0.72 and 0.59), unknown 3.09
// (rate 5.39, mu 1.84) and pooled 1.69 (rate 4.55, mu 1.56): those are the
// figures for that line.
var DecodeClassPriors = []DecodePrior{
	{Cell: "moe-ep", Ratio: 3.295,
		Rate: FallbackBand{Cell: "moe-ep", Factor: 1.152, Coverage: 0.9, Figures: 7537, Recordings: 5, Clusters: 5,
			HeldOutCoverage: 0.895, Bias: 0.008, Calibration: EstimateCalibratedClass, Source: EstimateDecodeClassPrior},
		Mu: FallbackBand{Cell: "moe-ep", Factor: 1.129, Coverage: 0.9, Figures: 2537, Recordings: 5, Clusters: 5,
			HeldOutCoverage: 0.897, Bias: 0.006, Calibration: EstimateCalibratedClass, Source: EstimateDecodeClassPrior}},
	{Cell: ClassUnknown, Ratio: 2.8006,
		Rate: FallbackBand{Cell: ClassUnknown, Factor: 1.917, Coverage: 0.9, Figures: 2460, Recordings: 33, Clusters: 20,
			HeldOutCoverage: 0.879, Bias: -0.031, Calibration: EstimateCalibratedClass, Source: EstimateDecodeClassPrior},
		Mu: FallbackBand{Cell: ClassUnknown, Factor: 1.711, Coverage: 0.9, Figures: 838, Recordings: 33, Clusters: 20,
			HeldOutCoverage: 0.883, Bias: -0.013, Calibration: EstimateCalibratedClass, Source: EstimateDecodeClassPrior}},
	{Cell: "", Ratio: 3.0829,
		Rate: FallbackBand{Factor: 1.91, Coverage: 0.9, Figures: 9997, Recordings: 38, Clusters: 25,
			HeldOutCoverage: 0.891, Bias: -0.015, Calibration: EstimateCalibratedPooled, Source: EstimateDecodeClassPrior},
		Mu: FallbackBand{Factor: 1.623, Coverage: 0.901, Figures: 3375, Recordings: 38, Clusters: 25,
			HeldOutCoverage: 0.883, Bias: -0.013, Calibration: EstimateCalibratedPooled, Source: EstimateDecodeClassPrior}},
}

// MoEClassName is an engine's MoE class as the class table names it (M:
// "dense", "moe-tp", "moe-ep", "unknown"), the cell the fallback bands and
// the class priors are keyed by.
func MoEClassName(c capacity.MoEClass) string { return valueOr(moeClassNames[c]) }

// DecodeClassPriorFor is the prior of a decode engine of MoE class moe
// (MoEClassName): its class's row, else the pooled row. ok
// is false where neither is calibrated.
func DecodeClassPriorFor(moe string) (DecodePrior, bool) {
	var pooled DecodePrior
	havePooled := false
	for _, p := range DecodeClassPriors {
		switch {
		case moe != "" && p.Cell == moe:
			return p, true
		case p.Cell == "" && !havePooled:
			pooled, havePooled = p, true
		}
	}
	return pooled, havePooled
}

// DecodeClassPriorLine is the prior's line for a decode variant whose
// readings are readings: through their latest anchor (itl.PriorAnchor) at
// the prior's Ratio. ok is false with no anchor or no line.
func DecodeClassPriorLine(p DecodePrior, readings []itl.Observation) (itl.Model, itl.Observation, bool) {
	anchor, ok := itl.PriorAnchor(readings)
	if !ok {
		return itl.Model{}, itl.Observation{}, false
	}
	m, ok := itl.PriorLine(p.Ratio, anchor)
	return m, anchor, ok
}

// DecodeClassPriorLineOr is DecodeClassPriorLine, anchored on floor, the
// floor read below the band (its ITL at its fill), where readings give no
// anchor. ok is false with neither.
func DecodeClassPriorLineOr(p DecodePrior, readings []itl.Observation, floor itl.Observation) (itl.Model, itl.Observation, bool) {
	if m, anchor, ok := DecodeClassPriorLine(p, readings); ok {
		return m, anchor, true
	}
	m, ok := itl.PriorLine(p.Ratio, floor)
	return m, floor, ok
}
