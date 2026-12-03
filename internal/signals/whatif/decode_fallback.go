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
type FallbackBand struct {
	Factor      float64
	Coverage    float64
	Figures     int
	Recordings  int
	Calibration string
}

// Spread is the band's share either side, Factor - 1.
func (b FallbackBand) Spread() float64 { return b.Factor - 1 }

// Wide says the band is too wide to plan on (EstimateWideFactor).
func (b FallbackBand) Wide() bool { return b.Factor > EstimateWideFactor }

// Words is the band in words.
func (b FallbackBand) Words() string {
	return fmt.Sprintf("within a factor of %.2f either way (-%.0f%% to +%.0f%%; it held %.0f%% of %d held-out decode figures on %d recordings)",
		b.Factor, 100*(1-1/b.Factor), 100*b.Spread(), 100*b.Coverage, b.Figures, b.Recordings)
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
