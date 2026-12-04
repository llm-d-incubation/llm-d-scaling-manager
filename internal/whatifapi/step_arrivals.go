package whatifapi

import (
	"math"
	"time"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// StepArrivals is what a backtest step's own arrivals read and what its
// decode was priced at of them (slo.SwitchDecodeArrivalMeasured,
// slo.SwitchDecodeFillSpike; whatif.Decode.PricedArrivals). Index and Spread
// are the readings, CV2 and Sequences what was priced, each absent with
// none.
type StepArrivals struct {
	// Index is the one-minute dispersion index I60 of the step's arrival
	// rates (whatif.ArrivalModulation.Index).
	Index *float64 `json:"index,omitempty"`
	// Spread is the median fill spread of the step's decode rows, over
	// SpreadRows rows (whatif.FillSpreadIndex), before the loop's share is
	// taken out.
	Spread     *float64 `json:"spread,omitempty"`
	SpreadRows int      `json:"spreadRows,omitempty"`
	// CV2 is the Ca^2 the decode's fill was priced at from the rate's
	// modulation, and Basis where it came from (whatif.ArrivalsMeasured).
	CV2   *float64 `json:"cv2,omitempty"`
	Basis string   `json:"basis,omitempty"`
	// Sequences is the spike's requests beside each one on a replica beyond
	// Poisson's that the decode was priced at.
	Sequences *float64 `json:"sequences,omitempty"`
	// Gain is the decode loop gain the reading was resolved at.
	Gain *float64 `json:"gain,omitempty"`
}

// stepArrivalsOf is what a step's cycles read of their arrivals
// (whatif.ArrivalReadingOf), at the step's rate: the modulation of their
// one-minute rates and the median fill spread of their decode rows.
func stepArrivalsOf(samples []SeriesSample, rate float64) whatif.ArrivalReading {
	at := make([]time.Time, len(samples))
	rates := make([]float64, len(samples))
	known := make([]bool, len(samples))
	rows := 0
	for _, x := range samples {
		rows += len(x.DecodeFillSpread)
	}
	spreads := make([]float64, 0, rows)
	for i, x := range samples {
		at[i], rates[i], known[i] = x.At, x.Rate, x.RateKnown
		spreads = append(spreads, x.DecodeFillSpread...)
	}
	r := whatif.ArrivalReadingOf(at, rates, known, spreads)
	r.Rate = rate
	return r
}

// arrivalKey is a step's arrival reading as a predictKey holds it: only
// the parts that can price under the switches on, on a grid, so that steps
// whose arrivals price nothing share their fleets as before.
type arrivalKey struct {
	rate, perSecond, index float64
	readings               int
	spread                 float64
	rows                   int
}

// arrivalGrid is the ratio between neighbouring rates and modulations a
// key rounds to: 2%.
const arrivalGrid = 1.02

// onGrid is x on the arrivalGrid geometric grid; 0 for x not above 0.
func onGrid(x float64) float64 {
	if !(x > 0) || math.IsInf(x, 0) {
		return 0
	}
	l := math.Log(arrivalGrid)
	return math.Exp(math.Round(math.Log(x)/l) * l)
}

// arrivalKeyOf is r's key under the switches: the modulation where it is
// priced (whatif.ArrivalModulation.Priced), the spread where it has its
// rows and could clear whatif.SpreadNullIndex at a loop gain of 0; the zero
// key with neither.
func arrivalKeyOf(r whatif.ArrivalReading, modulation, spike bool) arrivalKey {
	var k arrivalKey
	if modulation && r.Modulation.Priced() {
		k.perSecond, k.index, k.readings = onGrid(r.Modulation.PerSecond), math.Round(r.Modulation.Index*100)/100, r.Modulation.Readings
	}
	if spike && r.SpreadRows >= whatif.MinSpreadRows && r.Spread >= whatif.SpreadNullIndex {
		k.spread, k.rows = math.Round(r.Spread*100)/100, r.SpreadRows
	}
	if k != (arrivalKey{}) {
		k.rate = onGrid(r.Rate)
	}
	return k
}

// reading is the reading k holds, nil for the zero key.
func (k arrivalKey) reading() *whatif.ArrivalReading {
	if k == (arrivalKey{}) {
		return nil
	}
	return &whatif.ArrivalReading{Rate: k.rate, Spread: k.spread, SpreadRows: k.rows,
		Modulation: whatif.ArrivalModulation{PerSecond: k.perSecond, Index: k.index, Readings: k.readings}}
}

// stepArrivalsReport is what a step reports of its arrivals: r's readings,
// and what fl priced of them (ArrivalFleet), nil for a fleet that says
// nothing.
func stepArrivalsReport(r whatif.ArrivalReading, fl Fleet) *StepArrivals {
	out := &StepArrivals{SpreadRows: r.SpreadRows}
	if r.Modulation.Readings > 0 {
		out.Index = ptr(math.Round(r.Modulation.Index*1000) / 1000)
	}
	if r.SpreadRows > 0 {
		out.Spread = ptr(math.Round(r.Spread*1000) / 1000)
	}
	if af, ok := fl.(ArrivalFleet); ok {
		a := af.Arrivals()
		if a.CV2 > 1 {
			out.CV2, out.Basis = ptr(a.CV2), whatif.ArrivalsMeasured
		}
		if a.Sequences > 0 {
			out.Sequences = ptr(a.Sequences)
		}
		if a.Residence > 0 {
			out.Gain = ptr(math.Round(a.Gain*1000) / 1000)
		}
	}
	return out
}
