package slo

import (
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/prefill"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// SwitchDecodeArrivalMeasured is the replay switch for a decode TPOT priced
// at the arrivals' own clustering where no Ca^2 is stated (issue
// llm-d-incubation/llm-d-scaling-manager#295, its dispersion index): the
// one-minute rates' modulation, sigma_mod^2 = max(0, Var(r) - rbar/60) over
// the window's mean, read at the decode residence R as Ca^2 = 1 +
// R sigma_mod^2/rbar (whatif.ArrivalModulation, whatif.Decode.PricedArrivals),
// where it clears what steady Poisson arrivals read. A request then runs
// beside the (Ca^2 - 1)/N_d more sequences a replica holds where requests
// cluster (whatif.Decode.ArrivalCV2). The prefill queue never reads it.
//
// Planner and controller read it alike: the planner from a backtest step's
// cycles (whatifapi), the controller from its own last cycles
// (noteArrivalsLocked, over whatif.ArrivalWindowSpan), in the TPOT mean it
// publishes (tpotMeansLocked). Off from the constructor.
const SwitchDecodeArrivalMeasured = "slo-decode-arrival-measured"

// SwitchDecodeFillSpike is the replay switch for a decode TPOT priced at a
// spike shorter than a minute (issue
// llm-d-incubation/llm-d-scaling-manager#521): the fill's spread over each
// decode pod's last four scrapes, the median over the window's rows, read
// times (1 - g) for the replica's own loop at gain g
// (whatif.FillSpreadIndex), priced where it clears what steady Poisson
// arrivals read (whatif.SpreadNullIndex) as the requests beside each one on
// a replica beyond Poisson's (whatif.Decode.BurstSequences). Read as
// SwitchDecodeArrivalMeasured is, on both sides; off from the constructor.
const SwitchDecodeFillSpike = "slo-decode-fill-spike"

// arrivalsReadLocked says the analyzer reads the arrivals: either switch
// on. Callers hold a.mu.
func (a *Analyzer) arrivalsReadLocked() bool {
	return a.decodeArrivalMeasured || a.decodeFillSpike
}

// noteArrivalsLocked keeps the cycle's arrival rate and its decode rows'
// fill spreads in w (SwitchDecodeArrivalMeasured, SwitchDecodeFillSpike): the
// rate as the planner's replay reads it (whatif.ArrivalOf), and each serving
// pod of a decode or unsplit variant, by its last scrapes (whatif.FillTraces),
// the rows the planner's replay reads a spread from. Nothing with both
// switches off. Callers hold a.mu.
func (a *Analyzer) noteArrivalsLocked(w *modelWindow, in domain.AnalyzerInput, now time.Time) {
	if !a.arrivalsReadLocked() {
		return
	}
	if w.fills == nil {
		w.fills = whatif.FillTraces{}
		w.arrivals = whatif.ArrivalWindow{Span: whatif.ArrivalWindowSpan}
	}
	// A pod not scraped within a spread's window starts its trace again.
	w.fills.ForgetBefore(now.Add(-whatif.FillSpreadWindow))
	roles := map[string]string{}
	for _, vs := range in.VariantStates {
		roles[vs.VariantName] = vs.Role
	}
	var spreads []float64
	for _, rm := range in.ReplicaMetrics {
		role := domain.CanonicalRole(roles[rm.VariantName])
		if !prefill.Serving(rm) || (role != domain.RoleDecode && role != domain.RoleBoth) {
			continue
		}
		key := [2]string{rm.VariantName, rm.PodName}
		s, ok := whatif.FillScrapeOf(rm, now)
		if !ok {
			w.fills.Forget(key)
			continue
		}
		if d, ok := w.fills.Observe(key, s); ok {
			spreads = append(spreads, d)
		}
	}
	rate, known, _ := whatif.ArrivalOf(in)
	w.arrivals.Note(now, rate, known, spreads)
}

// pricedArrivalsLocked is d priced at the arrivals w kept
// (whatif.Decode.PricedArrivals), under the switches that are on; d as it is
// with both off. Callers hold a.mu.
func (a *Analyzer) pricedArrivalsLocked(w *modelWindow, d whatif.Decode) whatif.Decode {
	if !a.arrivalsReadLocked() {
		return d
	}
	d, _ = d.PricedArrivals(w.arrivals.Reading(), a.decodeArrivalMeasured, a.decodeFillSpike)
	return d
}
