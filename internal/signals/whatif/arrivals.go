package whatif

import (
	"math"
	"slices"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// The decode's arrival burst, measured (issues
// llm-d-incubation/llm-d-scaling-manager#521 and #295).
//
// A request on a decode replica runs beside the requests that arrived
// while it was resident. Averaged over its residence R, the requests beside
// it beyond the rate's share number the Palm intensity's excess over
// (-R, R), weighted by the overlap 1 - |u|/R: exactly I(R) - 1, the index of
// dispersion of arrival counts over R less one. Two parts of it can be read
// from what the controller and the planner already collect:
//
//   - The rate's modulation, minute by minute (ArrivalModulation). Where the
//     rate moves slowly against R, a request arrives in proportion to the
//     rate, so it sees the request-weighted rate E[lam^2]/E[lam], and
//     I(R) - 1 = R * sigma_mod^2 / rbar. sigma_mod^2 is the one-minute rates'
//     variance less their counting noise (#295), about the mean of the
//     window priced: the rate a figure is priced at holds the movement
//     between windows, so only the movement inside one is the burst's.
//   - The fill's spread over a decode pod's last scrapes (FillSpreadIndex),
//     which sees what a one-minute count averages away: a spike shorter than
//     a minute. A replica's own loop spreads its fill too: at loop gain g a
//     Poisson load reads Var(n)/E[n] = 1/(1-g), the residence growing with
//     the batch, so the index is read times (1 - g) (#521's review).
//
// Each part is priced only where it clears what steady Poisson arrivals read
// at its 99th percentile (ArrivalNullIndex, SpreadNullIndex: the design
// simulation of the evaluation that introduced them, synthetic streams
// only), so a steady Poisson load prices nothing. Both are resolved at the
// measured operating point (PricedArrivals) into the constants the closed
// form reads, Decode.ArrivalCV2 and Decode.BurstSequences. Neither reaches
// the prefill queue: at its own time scale, a fraction of a second, the
// arrivals are Poisson (the prefill root cause's I(5 s) of about 1 a rank),
// and a minute's dispersion there would price the wait about twice.

// MinArrivalReadings is the fewest one-minute rates a window's modulation
// is read from (ArrivalModulationOf): 10, two and a half minutes of 15 s
// cycles, five of 30 s ones.
const MinArrivalReadings = 10

// ArrivalNullIndex is the one-minute dispersion index I60 a window of n
// readings must reach for its modulation to be priced: the largest 99th
// percentile steady Poisson arrivals read, over counters scraped every 5 to
// 15 s and rates read every 15 or 30 s (Prometheus' rate(...[1m]),
// extrapolated from the samples inside its window, at 0.2 to 25 r/s), at
// the fewest readings of n's band: 10, 20 or 40. Fewer than
// MinArrivalReadings read +Inf: never priced.
func ArrivalNullIndex(n int) float64 {
	switch {
	case n < MinArrivalReadings:
		return math.Inf(1)
	case n < 20:
		return 5.28
	case n < 40:
		return 3.48
	default:
		return 2.72
	}
}

// ArrivalModulation is the movement of a window's arrival rate beyond its
// counting noise (#295), read from its one-minute rates.
type ArrivalModulation struct {
	// PerSecond is sigma_mod^2 / rbar, per second: the rates' variance about
	// the window's mean less the counting noise their sample variance holds
	// (CountingShareOver times rbar/60), over the mean. The requests a
	// request finds beside it over a residence of R seconds, beyond the
	// rate's share, are R times it, while the rate moves slowly against R.
	// 0 with none.
	PerSecond float64
	// Index is I60, the one-minute counts' index of dispersion: the rates'
	// variance times 60, over the counting share times the mean. About 1 for
	// steady Poisson arrivals, more where the rate moves.
	Index float64
	// Readings is how many rates it was read from.
	Readings int
}

// Priced says the modulation clears steady Poisson arrivals' 99th
// percentile (ArrivalNullIndex) and moves the rate: it is the one priced.
func (m ArrivalModulation) Priced() bool {
	return m.PerSecond > 0 && m.Index >= ArrivalNullIndex(m.Readings)
}

// ArrivalModulationOf is the modulation of rates, one-minute arrival rates
// in requests a second read every step seconds (the collector's
// rate(...[1m])): ok is false for fewer than MinArrivalReadings, a rate
// that is not a finite figure of at least 0, a mean not above 0, or a step
// that is not a figure above 0.
func ArrivalModulationOf(rates []float64, step float64) (ArrivalModulation, bool) {
	n := len(rates)
	if n < MinArrivalReadings || !(step > 0) || math.IsInf(step, 0) {
		return ArrivalModulation{}, false
	}
	var sum float64
	for _, r := range rates {
		if !Finite(r) || r < 0 {
			return ArrivalModulation{}, false
		}
		sum += r
	}
	mean := sum / float64(n)
	if !(mean > 0) {
		return ArrivalModulation{}, false
	}
	var ss float64
	for _, r := range rates {
		ss += (r - mean) * (r - mean)
	}
	v := ss / float64(n-1)
	counting := CountingShareOver(n, step, RateWindow) * mean / RateWindow
	m := ArrivalModulation{Index: v / counting, PerSecond: max(0, v-counting) / mean, Readings: n}
	if !Finite(m.Index) || !Finite(m.PerSecond) {
		return ArrivalModulation{}, false
	}
	return m, true
}

// RateWindow is the window of the one-minute arrival rate, seconds: the
// collector reads rate(...[1m]), and a steady Poisson stream of rate r read
// over it has variance r/60 by counting alone.
const RateWindow = 60.0

// CountingShareOver is the share of a window-second rate's counting
// variance that the sample variance of n such rates, read every step
// seconds, holds on average. Two counts of a Poisson stream over windows lag
// seconds apart share the overlap, a correlation of max(0, 1 - lag/window),
// and the sample variance of correlated readings is short of their variance
// by the mean correlation over pairs:
//
//	share = 1 - 2/(n(n-1)) x sum over lags k of (n - k) x max(0, 1 - k step/window)
//
// 1 for readings a window or more apart, or a step or window that is not a
// figure above 0; about 0.86 for 20 one-minute rates 15 s apart.
func CountingShareOver(n int, step, window float64) float64 {
	if n < 2 || !(step > 0) || !(window > 0) || step >= window || math.IsInf(step, 0) || math.IsInf(window, 0) {
		return 1
	}
	var sum float64
	for k := 1; k < n; k++ {
		rho := 1 - float64(k)*step/window
		if rho <= 0 {
			break
		}
		sum += float64(n-k) * rho
	}
	return 1 - 2*sum/(float64(n)*float64(n-1))
}

// FillSpreadScrapes is how many of a decode pod's latest scrapes its fill
// spread is read over (FillSpreadIndex): four, the minute a row's ITL and
// mean fill cover at 15 s cycles.
const FillSpreadScrapes = 4

// FillSpreadWindow is the most the scrapes a spread is read over may span:
// the one-minute window the row's own rates are read over. Scrapes further
// apart read no spread.
const FillSpreadWindow = time.Minute

// MinSpreadFill and MaxSpreadFill bound the mean fill, over a pod's
// scrapes, its spread is read at: under 0.05 a pod holds a sequence or two
// and the index is noise; past 0.85 (itl.DefaultKSat) the slots or the
// cache cap the count, and it spreads less than its arrivals.
const (
	MinSpreadFill = 0.05
	MaxSpreadFill = 0.85
)

// FillScrape is one scrape of a decode pod: when, its fill, and its running
// sequences.
type FillScrape struct {
	At      time.Time
	Fill    float64
	Running int
}

// FillSpreadIndex is a decode pod's fill spread over its scrapes, oldest
// first: the fill its running sequences saw, weighted by them, less the
// scrapes' mean fill, in units of one running sequence's fill:
//
//	index = (sum k_i run_i / sum run_i - mean k_i) * sum run_i / sum k_i.
//
// That is the fill a token-weighted latency sees over the fill a
// time-weighted line reads, counted in sequences: the running count's
// variance over its mean when each sequence holds one fill. The mean is the
// scrapes' own, not a time average over the minute: against that, the gap
// between four scrapes and the average grows with the batch and swamps the
// spread. ok is false for other than FillSpreadScrapes scrapes, ones
// spanning more than FillSpreadWindow, none running, or a mean fill outside
// [MinSpreadFill, MaxSpreadFill].
func FillSpreadIndex(scrapes []FillScrape) (index float64, ok bool) {
	if len(scrapes) != FillSpreadScrapes || scrapes[len(scrapes)-1].At.Sub(scrapes[0].At) > FillSpreadWindow {
		return 0, false
	}
	var kr, k, run float64
	for _, s := range scrapes {
		if !Finite(s.Fill) || s.Fill < 0 || s.Running < 0 {
			return 0, false
		}
		kr += s.Fill * float64(s.Running)
		k += s.Fill
		run += float64(s.Running)
	}
	mk := k / float64(len(scrapes))
	if !(run > 0) || !(k > 0) || mk < MinSpreadFill || mk > MaxSpreadFill {
		return 0, false
	}
	d := (kr/run - mk) * run / k
	return d, Finite(d)
}

// FillScrapeOf is rm's scrape, read at the time at, as a fill spread reads it: its instant
// KV fill and its running sequences. ok is false where either is unread or
// is not a finite figure of at least 0.
func FillScrapeOf(rm domain.ReplicaMetrics, at time.Time) (FillScrape, bool) {
	if !rm.KvUsageInstantKnown || !rm.RunningRequestsKnown || !(rm.KvUsageInstant >= 0) ||
		math.IsInf(rm.KvUsageInstant, 0) || rm.RunningRequests < 0 {
		return FillScrape{}, false
	}
	return FillScrape{At: at, Fill: rm.KvUsageInstant, Running: rm.RunningRequests}, true
}

// FillTraces is each decode pod's latest scrapes, by key (a variant and a
// pod), as a caller reads them cycle after cycle.
type FillTraces map[[2]string][]FillScrape

// Observe notes scrape s of the pod key and returns the pod's spread over
// its latest FillSpreadScrapes scrapes, ok false where they read none
// (FillSpreadIndex). A scrape with no fill or running count read starts
// the pod's trace again (Forget).
func (f FillTraces) Observe(key [2]string, s FillScrape) (float64, bool) {
	f[key] = append(f[key], s)
	if n := len(f[key]); n > FillSpreadScrapes {
		f[key] = slices.Clone(f[key][n-FillSpreadScrapes:])
	}
	return FillSpreadIndex(f[key])
}

// Forget drops the pod key's scrapes.
func (f FillTraces) Forget(key [2]string) {
	delete(f, key)
}

// ForgetBefore drops every pod whose latest scrape is before t.
func (f FillTraces) ForgetBefore(t time.Time) {
	for k, tr := range f {
		if len(tr) == 0 || tr[len(tr)-1].At.Before(t) {
			delete(f, k)
		}
	}
}

// MinSpreadRows is the fewest spreads, rows of decode pods, a window's
// spread is the median of (ArrivalReading.Spread): fewer read none.
const MinSpreadRows = 10

// SpreadNullIndex is the loop-corrected spread, a window's median spread
// times (1 - g), that a spike must reach to be priced: the largest 99th
// percentile steady Poisson arrivals read, over one pod's 20 rows (its most
// correlated case), into a lockstep decode of 3 to 100 sequences at loop
// gains 0 to 0.95 and residences of 0.5 to 40 s.
const SpreadNullIndex = 1.43

// SpreadOf is the median of indexes, and how many there are; 0 with none.
// indexes is not changed.
func SpreadOf(indexes []float64) (median float64, rows int) {
	xs := make([]float64, 0, len(indexes))
	for _, x := range indexes {
		if Finite(x) {
			xs = append(xs, x)
		}
	}
	if len(xs) == 0 {
		return 0, 0
	}
	slices.Sort(xs)
	n := len(xs)
	if n%2 == 1 {
		return xs[n/2], n
	}
	return (xs[n/2-1] + xs[n/2]) / 2, n
}

// ArrivalReading is what a window's arrivals read, for a decode priced at
// them (Decode.PricedArrivals).
type ArrivalReading struct {
	// Rate is the window's mean arrival rate over the fleet, requests a
	// second: the operating point the reading is resolved at.
	Rate float64
	// Modulation is the rate's movement inside the window; the zero value
	// with none read.
	Modulation ArrivalModulation
	// Spread is the median fill spread of the window's decode rows
	// (FillSpreadIndex), over SpreadRows rows; 0 rows with none read.
	Spread     float64
	SpreadRows int
}

// Basis names where a decode's arrival Ca^2 came from.
const (
	// ArrivalsMeasured is a Ca^2 read from the arrivals themselves
	// (PricedArrivals).
	ArrivalsMeasured = "measured"
	// ArrivalsStated is a Ca^2 the caller stated (the planner's
	// --arrival-cv2).
	ArrivalsStated = "stated"
)

// ArrivalPricing is what PricedArrivals resolved a reading into.
type ArrivalPricing struct {
	// CV2 is the Ca^2 priced on the decode's fill from the rate's
	// modulation, 1 + Residence * Modulation.PerSecond; 0 where none is
	// priced (the modulation not read, under its null, or the switch off).
	CV2 float64
	// Sequences is the spike's requests beside each one on a replica,
	// beyond Poisson's: the loop-corrected spread times
	// FillSpreadScrapes/(FillSpreadScrapes - 1), its population variance
	// made a variance, less 1; 0 where none is priced.
	Sequences float64
	// Residence is a request's seconds on a replica at the reading's rate,
	// and Gain the decode loop gain there, on the decode's own line with no
	// burst: what the reading is resolved at. 0 where the rate carries no
	// fill.
	Residence, Gain float64
	// Spread is the loop-corrected spread, the reading's times (1 - Gain);
	// 0 with none read.
	Spread float64
}

// PricedArrivals is d priced at the arrivals r read: with modulation, its
// ArrivalCV2 the Ca^2 at its own residence, 1 + R * sigma_mod^2/rbar, where
// the modulation clears its null (ArrivalModulation.Priced); with spike, its
// BurstSequences the spike's requests beside each one, where the
// loop-corrected spread clears SpreadNullIndex. Both are resolved at r's
// rate on d with no burst: the residence and the loop gain the fill that
// rate holds reads. A rate d does not carry (refused, saturated) prices
// neither. d's own ArrivalCV2 and BurstSequences are replaced only where a
// term is priced; a caller with a stated Ca^2 does not call it.
func (d Decode) PricedArrivals(r ArrivalReading, modulation, spike bool) (Decode, ArrivalPricing) {
	var out ArrivalPricing
	if !modulation && !spike {
		return d, out
	}
	base := d
	base.ArrivalCV2, base.BurstSequences = 0, 0
	if !(r.Rate > 0) || !Finite(r.Rate) || base.check() != nil {
		return d, out
	}
	a, ok := FillAtRate(base, r.Rate).(Answer)
	if !ok {
		return d, out
	}
	out.Residence = base.residence(base.itlAt(a.Value))
	out.Gain = base.gainAt(r.Rate)
	if !(out.Residence > 0) || !Finite(out.Residence) {
		return d, ArrivalPricing{}
	}
	if modulation && r.Modulation.Priced() {
		if c := 1 + out.Residence*r.Modulation.PerSecond; Finite(c) && c > 1 {
			out.CV2 = c
			d.ArrivalCV2 = c
		}
	}
	if r.SpreadRows >= MinSpreadRows && Finite(r.Spread) && out.Gain >= 0 && out.Gain < 1 {
		out.Spread = r.Spread * (1 - out.Gain)
		if spike && out.Spread >= SpreadNullIndex {
			m := float64(FillSpreadScrapes)
			if e := out.Spread*m/(m-1) - 1; e > 0 {
				out.Sequences = e
				d.BurstSequences = e
			}
		}
	}
	return d, out
}

// ArrivalWindowSpan is the window an online reader keeps its cycles for
// (ArrivalWindow): five minutes, the window the router's latency, and so a
// backtest step's measurement, is read over.
const ArrivalWindowSpan = 5 * time.Minute

// ArrivalWindow is a window of one model's cycles, for a caller that reads
// its arrivals online (the controller): each cycle's one-minute rate and
// its decode rows' fill spreads, kept for Span.
type ArrivalWindow struct {
	// Span is how far back the window keeps cycles.
	Span   time.Duration
	cycles []arrivalCycle
}

type arrivalCycle struct {
	at      time.Time
	rate    float64
	known   bool
	spreads []float64
}

// Note keeps the cycle at at: its rate (known says it was read) and its
// decode rows' spreads, and drops the cycles older than Span before it.
func (w *ArrivalWindow) Note(at time.Time, rate float64, known bool, spreads []float64) {
	w.cycles = append(w.cycles, arrivalCycle{at: at, rate: rate, known: known, spreads: slices.Clone(spreads)})
	from := at.Add(-w.Span)
	i := 0
	for i < len(w.cycles) && !w.cycles[i].at.After(from) {
		i++
	}
	w.cycles = slices.Delete(w.cycles, 0, i)
}

// Reading is what the kept cycles read (ArrivalReadingOf).
func (w *ArrivalWindow) Reading() ArrivalReading {
	at := make([]time.Time, len(w.cycles))
	rates := make([]float64, len(w.cycles))
	known := make([]bool, len(w.cycles))
	rows := 0
	for _, c := range w.cycles {
		rows += len(c.spreads)
	}
	spreads := make([]float64, 0, rows)
	for i, c := range w.cycles {
		at[i], rates[i], known[i] = c.at, c.rate, c.known
		spreads = append(spreads, c.spreads...)
	}
	return ArrivalReadingOf(at, rates, known, spreads)
}

// ArrivalReadingOf is the reading of a window's cycles: at their times,
// rates their one-minute rates (known says each was the router's, not the
// engines' stand-in, ArrivalOf), and spreads its decode rows' fill spreads.
// The rate is the mean of the finite rates; the modulation is read from
// them, every step their median spacing, where every cycle's rate is the
// router's; the spread is the spreads' median.
func ArrivalReadingOf(at []time.Time, rates []float64, known []bool, spreads []float64) ArrivalReading {
	var r ArrivalReading
	var read []float64
	all := true
	for i, x := range rates {
		if !Finite(x) {
			all = false
			continue
		}
		all = all && known[i]
		read = append(read, x)
	}
	if len(read) > 0 {
		var s float64
		for _, x := range read {
			s += x
		}
		r.Rate = s / float64(len(read))
	}
	if all {
		if m, ok := ArrivalModulationOf(read, medianSpacing(at)); ok {
			r.Modulation = m
		}
	}
	r.Spread, r.SpreadRows = SpreadOf(spreads)
	return r
}

// medianSpacing is the median of the gaps between times, seconds, in the
// order given; 0 with fewer than two.
func medianSpacing(at []time.Time) float64 {
	if len(at) < 2 {
		return 0
	}
	gaps := make([]float64, 0, len(at)-1)
	for i := 1; i < len(at); i++ {
		gaps = append(gaps, at[i].Sub(at[i-1]).Seconds())
	}
	return median(gaps)
}
