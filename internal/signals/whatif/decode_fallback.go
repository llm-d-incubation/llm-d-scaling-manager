package whatif

import "fmt"

// EstimateDecodeFallback is the source of a decode figure priced on the
// decode fallback line (TierFallback, DecodeFallbackLine): the planner's own
// model, on a line read from the floor below the band and a narrow fill
// range, with DecodeFallbackBand's band.
const EstimateDecodeFallback EstimateSource = "decode-fallback-line"

// FallbackBand is the band of a figure priced on the decode fallback line:
// a factor, [v/Factor, v*Factor], that held Coverage of the held-out figures
// it was calibrated on, Figures of them over Recordings recordings, and
// Calibration what it was calibrated on (EstimateCalibratedPooled).
//
// A band calibrated per model class (DecodeFallbackBandFor) also names its
// Cell, the class it holds (the decode engine's MoE class, the class
// table's M; "" pools every class), Clusters, the recording clusters it was
// calibrated on, HeldOutCoverage, what it held with each cluster left out
// in turn, and Bias, the median log ratio of the figures it bands to the
// reference's, reported and never re-centred on. Source is the estimate
// source its figures carry, "" for EstimateDecodeFallback.
type FallbackBand struct {
	Factor          float64
	Coverage        float64
	Figures         int
	Recordings      int
	Calibration     string
	Cell            string
	Clusters        int
	HeldOutCoverage float64
	Bias            float64
	Source          EstimateSource
	// Of is what the figures were, in words: "" is decode figures.
	Of string
}

// Spread is the band's share either side, Factor - 1.
func (b FallbackBand) Spread() float64 { return b.Factor - 1 }

// Wide says the band is too wide to plan on (EstimateWideFactor), or, for
// a band calibrated per class, that its class held fewer than
// MinCalibrationClusters recording clusters: whatever its factor, too few
// to say it holds.
func (b FallbackBand) Wide() bool {
	return b.Factor > EstimateWideFactor || b.Clusters > 0 && b.Clusters < MinCalibrationClusters
}

// EstimateSourceOf is the estimate source a figure banded by b carries.
func (b FallbackBand) EstimateSourceOf() EstimateSource {
	if b.Source == "" {
		return EstimateDecodeFallback
	}
	return b.Source
}

// Words is the band in words.
func (b FallbackBand) Words() string {
	of := b.Of
	if of == "" {
		of = "decode"
	}
	if b.Calibration == EstimateCalibratedUntested {
		return fmt.Sprintf("within a factor of %.2f either way (-%.0f%% to +%.0f%%; not yet calibrated on held-out %s figures)",
			b.Factor, 100*(1-1/b.Factor), 100*b.Spread(), of)
	}
	if b.Clusters > 0 {
		class := "every class pooled"
		if b.Cell != "" {
			class = "class M=" + b.Cell
		}
		w := fmt.Sprintf("within a factor of %.2f either way (-%.0f%% to +%.0f%%; calibrated on %s, %d held-out %s figures on %d recordings in %d recording clusters, of which it held %.0f%%",
			b.Factor, 100*(1-1/b.Factor), 100*b.Spread(), class, b.Figures, of, b.Recordings, b.Clusters, 100*b.Coverage)
		if b.HeldOutCoverage > 0 {
			w += fmt.Sprintf(", %.0f%% with each cluster left out in turn", 100*b.HeldOutCoverage)
		}
		if b.Clusters < MinCalibrationClusters {
			w += fmt.Sprintf("; wide: fewer than %d clusters", MinCalibrationClusters)
		}
		return w + ")"
	}
	return fmt.Sprintf("within a factor of %.2f either way (-%.0f%% to +%.0f%%; it held %.0f%% of %d held-out %s figures on %d recordings)",
		b.Factor, 100*(1-1/b.Factor), 100*b.Spread(), 100*b.Coverage, b.Figures, of, b.Recordings)
}

// DecodeFallbackBand is the band of a decode figure priced on the fallback
// line, calibrated under a pre-registration before it was scored: on the
// development recordings where the tracker fitted a full line, the readings
// of the line's window more than 0.12 above its least fill were hidden, the
// fallback line read from the floor and the rest, and the per-replica rate
// it priced at mean TPOT targets of 15, 20 and 30 ms set against the full
// line's own. The factor is e to the 90th percentile of the absolute log
// ratio, pooled over the two recordings that scored 20 cycles or more: 562
// figures. Left out in turn, each recording's factor from the other held
// 66% and 99% of it. The fallback reads low, a median of 0.6 of the full
// line's rate (it sizes more replicas, not fewer), and the band is not
// re-centred on that. On the hidden readings its ITL was off what was
// measured by 14-16% in the median, against 4-7% for the full line.
var DecodeFallbackBand = FallbackBand{Factor: 2.57, Coverage: 0.9, Figures: 562, Recordings: 2, Calibration: EstimateCalibratedPooled}

// DecodeFallbackBands is the decode fallback line's band per model class
// (DecodeFallbackBandFor), and the pooled one (Cell ""), calibrated under a
// pre-registration on every development recording where the tracker fitted
// a full decode line, as DecodeFallbackBand was: the factor from the class's
// own figures, each recording cluster left out in turn for its held-out
// coverage. A class of fewer than MinCalibrationClusters clusters ships its
// own factor, marked wide (FallbackBand.Wide).
//
// Scored once, 2026-12-04, on the line the planner prices decode on: the
// ITL mean-fill line with its slope-error gate
// (saturation.SwitchITLLineMeanFillSEGate). 62 recordings in 31 clusters
// were run: P/D MoE decode with expert parallelism (moe-ep), lab engines
// whose config was not read (unknown), and an aggregated day, which the
// fallback never prices. A recording counted with at least 10 sampled
// cycles of figures: 5 recordings in 5 clusters of moe-ep, 27 in 19 of
// unknown. The factor is e to the cluster-weighted 90th percentile of
// |ln(fallback / full)|; each cluster left out in turn held 0.79-0.96 on
// moe-ep (mean 0.89), 0.42-1.00 on unknown (mean 0.89). On that line the
// fallback is all but unbiased (0.97 and 1.00 of the full line's rate).
//
// On the line before the gate the same rules gave a factor of 2.50 on two
// moe-ep clusters, held out 0.66 and 0.99, the fallback reading 0.62 of
// the full line's rate: those are the figures for that line.
var DecodeFallbackBands = []FallbackBand{
	{Cell: "moe-ep", Factor: 1.39, Coverage: 0.9, Figures: 4009, Recordings: 5, Clusters: 5, HeldOutCoverage: 0.894,
		Bias: -0.029, Calibration: EstimateCalibratedClass},
	{Cell: ClassUnknown, Factor: 1.437, Coverage: 0.901, Figures: 1307, Recordings: 27, Clusters: 19, HeldOutCoverage: 0.888,
		Bias: -0.004, Calibration: EstimateCalibratedClass},
	{Cell: "", Factor: 1.418, Coverage: 0.901, Figures: 5316, Recordings: 32, Clusters: 24, HeldOutCoverage: 0.891,
		Bias: -0.008, Calibration: EstimateCalibratedPooled},
}

// DecodeFallbackBandFor is the fallback band of a decode engine of MoE
// class moe (MoEClassName, the class table's M), calibrated
// per class (saturation.SwitchDecodeFallbackBandByClass, issue
// llm-d-incubation/llm-d-scaling-manager#638): its class's row of
// DecodeFallbackBands, else the pooled row, else DecodeFallbackBand.
func DecodeFallbackBandFor(moe string) FallbackBand {
	return bandFor(DecodeFallbackBands, moe, DecodeFallbackBand)
}

// bandFor is the row of rows whose Cell is cell, else the pooled one
// (Cell ""), else def.
func bandFor(rows []FallbackBand, cell string, def FallbackBand) FallbackBand {
	pooled, havePooled := FallbackBand{}, false
	for _, r := range rows {
		switch {
		case cell != "" && r.Cell == cell:
			return r
		case r.Cell == "" && !havePooled:
			pooled, havePooled = r, true
		}
	}
	if havePooled {
		return pooled
	}
	return def
}
